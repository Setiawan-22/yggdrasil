package ha_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestLeaseManager_MultiInstanceExclusivityFencingAndFailover(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)

	leaseName := "ha-test-lease-" + testkit.MustUUIDv7(t).String()
	nodeA, err := ha.NewLeaseManager(env.TxManager, "node-alpha-"+testkit.MustUUIDv7(t).String()[:8], logger)
	if err != nil {
		t.Fatalf("NewLeaseManager(A): %v", err)
	}
	nodeB, err := ha.NewLeaseManager(env.TxManager, "node-beta-"+testkit.MustUUIDv7(t).String()[:8], logger)
	if err != nil {
		t.Fatalf("NewLeaseManager(B): %v", err)
	}

	// Node A acquires first with fencing token >= 1.
	// Use a generous initial TTL so -race CI load cannot expire the lease before nodeB competes.
	leaseA1, wonA, err := nodeA.TryAcquire(ctx, leaseName, 2*time.Second)
	if err != nil || !wonA {
		t.Fatalf("nodeA TryAcquire = (%+v, %v, %v), want won=true", leaseA1, wonA, err)
	}
	t.Cleanup(func() {
		_, _ = nodeA.Release(context.Background(), leaseA1)
	})
	if leaseA1.FencingToken != 1 || leaseA1.HolderID != nodeA.HolderID() {
		t.Fatalf("unexpected leaseA1: %+v", leaseA1)
	}

	// While A's lease is active, Node B must be rejected.
	_, wonB, err := nodeB.TryAcquire(ctx, leaseName, 2*time.Second)
	if err != nil {
		t.Fatalf("nodeB competing TryAcquire error: %v", err)
	}
	if wonB {
		t.Fatal("expected nodeB to fail TryAcquire while nodeA holds an active lease")
	}

	// Node A renews with a short TTL while active; fencing token stays 1.
	leaseA1Renewed, renewedOK, err := nodeA.Renew(ctx, leaseA1, 140*time.Millisecond)
	if err != nil || !renewedOK {
		t.Fatalf("nodeA Renew = (%+v, %v, %v), want ok=true", leaseA1Renewed, renewedOK, err)
	}
	if leaseA1Renewed.FencingToken != 1 {
		t.Fatalf("renew changed fencing token: %d, want 1", leaseA1Renewed.FencingToken)
	}

	// Wait past TTL expiry, then Node B takes over and gets monotonic fencing token = 2.
	time.Sleep(250 * time.Millisecond)

	leaseB, wonB, err := nodeB.TryAcquire(ctx, leaseName, 2*time.Second)
	if err != nil || !wonB {
		t.Fatalf("nodeB failover TryAcquire = (%+v, %v, %v), want won=true", leaseB, wonB, err)
	}
	t.Cleanup(func() {
		_, _ = nodeB.Release(context.Background(), leaseB)
	})
	if leaseB.FencingToken != 2 || leaseB.HolderID != nodeB.HolderID() {
		t.Fatalf("expected fencing_token=2 and holder=%s, got %+v", nodeB.HolderID(), leaseB)
	}

	// Stale Node A must not be able to renew or release Node B's lease.
	_, staleRenewOK, err := nodeA.Renew(ctx, leaseA1Renewed, 2*time.Second)
	if err != nil || staleRenewOK {
		t.Fatalf("stale nodeA Renew = (%v, %v), want false", staleRenewOK, err)
	}
	staleReleased, err := nodeA.Release(ctx, leaseA1Renewed)
	if err != nil || staleReleased {
		t.Fatalf("stale nodeA Release = (%v, %v), want false", staleReleased, err)
	}

	// Valid Release by Node B allows Node A to re-acquire with monotonically incremented token = 3.
	releasedB, err := nodeB.Release(ctx, leaseB)
	if err != nil || !releasedB {
		t.Fatalf("nodeB Release = (%v, %v), want true", releasedB, err)
	}
	leaseA3, wonA3, err := nodeA.TryAcquire(ctx, leaseName, 2*time.Second)
	if err != nil || !wonA3 {
		t.Fatalf("nodeA re-acquire = (%+v, %v, %v), want won=true", leaseA3, wonA3, err)
	}
	if leaseA3.FencingToken != 3 {
		t.Fatalf("re-acquired fencing token = %d, want 3", leaseA3.FencingToken)
	}
	_, _ = nodeA.Release(ctx, leaseA3)
}

func TestLeaseManager_RunLeaderLoopTwoInstancesFailover(t *testing.T) {
	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	leaseName := "ha-loop-" + testkit.MustUUIDv7(t).String()

	node1, _ := ha.NewLeaseManager(env.TxManager, "loop-1-"+testkit.MustUUIDv7(t).String()[:8], logger)
	node2, _ := ha.NewLeaseManager(env.TxManager, "loop-2-"+testkit.MustUUIDv7(t).String()[:8], logger)

	var activeCount atomic.Int32
	var overlaps atomic.Int32
	var tokensMu sync.Mutex
	var observed []ha.Lease

	loopFn := func(mgr *ha.LeaseManager, ctx context.Context, acquiredCh chan<- ha.Lease) {
		_ = mgr.RunLeaderLoop(ctx, leaseName, 120*time.Millisecond, func(leaderCtx context.Context, lease ha.Lease) {
			if cur := activeCount.Add(1); cur > 1 {
				overlaps.Add(1)
			}
			defer activeCount.Add(-1)

			tokensMu.Lock()
			observed = append(observed, lease)
			tokensMu.Unlock()

			select {
			case acquiredCh <- lease:
			default:
			}
			<-leaderCtx.Done()
		})
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	ctx2, cancel2 := context.WithCancel(context.Background())
	defer cancel1()
	defer cancel2()

	acq1 := make(chan ha.Lease, 1)
	acq2 := make(chan ha.Lease, 1)

	done1 := make(chan struct{})
	done2 := make(chan struct{})
	go func() { defer close(done1); loopFn(node1, ctx1, acq1) }()

	// Wait until node1 acquires first, then start node2 so node1 strictly leads first.
	var first ha.Lease
	select {
	case first = <-acq1:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for node1 to acquire initial leadership")
	}

	go func() { defer close(done2); loopFn(node2, ctx2, acq2) }()

	// Wait briefly to confirm node2 does not overlap with node1.
	time.Sleep(180 * time.Millisecond)
	if overlaps.Load() > 0 {
		t.Fatalf("detected overlapping leaders (%d)", overlaps.Load())
	}

	// Cancel node1 -> node2 must automatically take over leadership with higher fencing token.
	cancel1()
	<-done1

	var second ha.Lease
	select {
	case second = <-acq2:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for node2 failover leadership")
	}
	if second.FencingToken <= first.FencingToken {
		t.Fatalf("failover fencing token %d <= initial %d", second.FencingToken, first.FencingToken)
	}
	cancel2()
	<-done2

	if overlaps.Load() > 0 {
		t.Fatalf("detected overlapping leaders (%d)", overlaps.Load())
	}
}

func TestBus_TwoInstanceBroadcastAndTxAtomicity(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	channel := "ygg_ha_test_" + testkit.MustUUIDv7(t).String()[:8]
	channelClean := cleanIdent(channel)

	busA, err := ha.NewBus(ha.BusConfig{
		TxManager:  env.TxManager,
		ListenDSN:  env.DSN,
		Channel:    channelClean,
		InstanceID: "bus-a",
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("NewBus(A): %v", err)
	}
	busB, err := ha.NewBus(ha.BusConfig{
		TxManager:  env.TxManager,
		ListenDSN:  env.DSN,
		Channel:    channelClean,
		InstanceID: "bus-b",
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("NewBus(B): %v", err)
	}

	if err := busA.Start(ctx); err != nil {
		t.Fatalf("busA.Start: %v", err)
	}
	t.Cleanup(func() { _ = busA.Stop(context.Background()) })

	if err := busB.Start(ctx); err != nil {
		t.Fatalf("busB.Start: %v", err)
	}
	t.Cleanup(func() { _ = busB.Stop(context.Background()) })

	receivedB := make(chan ha.Message, 8)
	unsub := busB.Subscribe(ha.TopicConfigInvalidate, func(_ context.Context, msg ha.Message) {
		receivedB <- msg
	})
	defer unsub()

	tenantID := uuid.New()
	// Rolled-back transaction must NEVER emit a notification.
	rbErr := errors.New("intentional rollback")
	_ = env.TxManager.WithinSystemTx(ctx, testkit.NewTraceID("ha-rb"), uuid.Nil, func(tx pgx.Tx) error {
		if err := busA.PublishTx(ctx, tx, ha.Message{
			Topic:    ha.TopicConfigInvalidate,
			TenantID: tenantID.String(),
			Key:      "rolled.back.flag",
		}); err != nil {
			return err
		}
		return rbErr
	})

	// Committed transaction must reach busB via Postgres LISTEN/NOTIFY.
	wantTrace := testkit.NewTraceID("ha-pub")
	if err := env.TxManager.WithinSystemTx(ctx, wantTrace, uuid.Nil, func(tx pgx.Tx) error {
		return busA.PublishTx(ctx, tx, ha.Message{
			Topic:    ha.TopicConfigInvalidate,
			TenantID: tenantID.String(),
			Key:      "helpdesk.urgent_limit",
			TraceID:  wantTrace,
			Payload:  json.RawMessage(`{"scope":"tenant"}`),
		})
	}); err != nil {
		t.Fatalf("committed PublishTx: %v", err)
	}

	select {
	case got := <-receivedB:
		if got.Key != "helpdesk.urgent_limit" || got.SenderID != "bus-a" || got.TraceID != wantTrace {
			t.Fatalf("unexpected message received on busB: %+v", got)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for LISTEN/NOTIFY delivery on busB")
	}

	select {
	case extra := <-receivedB:
		t.Fatalf("unexpected extra/rolled-back message received: %+v", extra)
	case <-time.After(100 * time.Millisecond):
	}
}

func cleanIdent(raw string) string {
	b := make([]byte, 0, len(raw))
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			b = append(b, c)
		}
	}
	return string(b)
}
