package outbox_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultTestAppDSN = "postgres://ygg_app:ygg_app_dev_password@127.0.0.1:5432/yggdrasil?sslmode=disable"

func testAppDSN() string {
	if dsn := os.Getenv("YGG_TEST_APP_DSN"); dsn != "" {
		return dsn
	}
	return defaultTestAppDSN
}

func mustPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testAppDSN())
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.MaxConns = maxConns
	cfg.MinConns = 1

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping postgres: %v", err)
	}
	t.Cleanup(pool.Close)
	return pool
}

func mustTxManager(t *testing.T, pool *pgxpool.Pool, logger *slog.Logger) *txmanager.TxManager {
	t.Helper()
	tm, err := txmanager.New(pool, logger)
	if err != nil {
		t.Fatalf("txmanager.New: %v", err)
	}
	return tm
}

func mustUUIDv7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func shortTok(id uuid.UUID) string {
	s := strings.ReplaceAll(id.String(), "-", "")
	return s[len(s)-12:]
}

func TestOutboxUnitValidationAndModuleContract(t *testing.T) {
	t.Parallel()

	if _, err := outbox.NewDispatcher(outbox.DispatcherConfig{}); err == nil {
		t.Fatal("expected error when TxManager is nil")
	}

	poolCfg, err := pgxpool.ParseConfig(defaultTestAppDSN)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	// Construct a non-connecting pool solely for NewDispatcher config validation.
	poolCfg.MinConns = 0
	lazyPool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		t.Fatalf("lazy pool: %v", err)
	}
	defer lazyPool.Close()
	tm := mustTxManager(t, lazyPool, obs.NewLogger(io.Discard, slog.LevelInfo))

	for _, badChan := range []string{"bad-channel", "1bad", "bad;DROP TABLE core.users", "with space", strings.Repeat("a", 64)} {
		if _, err := outbox.NewDispatcher(outbox.DispatcherConfig{
			TxManager: tm,
			Channel:   badChan,
		}); err == nil {
			t.Errorf("expected error for invalid channel %q", badChan)
		}
	}

	if _, err := outbox.NewDispatcher(outbox.DispatcherConfig{
		TxManager: tm,
		ListenDSN: "://invalid-dsn",
	}); err == nil {
		t.Fatal("expected error for invalid ListenDSN")
	}

	d, err := outbox.NewDispatcher(outbox.DispatcherConfig{
		TxManager: tm,
		Logger:    obs.NewLogger(io.Discard, slog.LevelInfo),
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	if d.Name() != "kernel.outbox" {
		t.Fatalf("Name() = %q, want kernel.outbox", d.Name())
	}
	if err := d.RegisterRoutes(http.NewServeMux(), connect.NewServer()); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}

	// PublishTx input validation before touching tx
	if _, err := outbox.PublishTx(nil, nil, outbox.Event{}); err == nil {
		t.Fatal("expected error for nil context")
	}
	if _, err := outbox.PublishTx(context.Background(), nil, outbox.Event{}); err == nil {
		t.Fatal("expected error for nil tx")
	}
}

func TestOutboxCommitRollbackAtomicityAndIdempotency(t *testing.T) {
	pool := mustPool(t, 4)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	tm := mustTxManager(t, pool, logger)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Dedicated LISTEN connection to prove NOTIFY fires on commit and NEVER on rollback.
	listenConn, err := pgx.Connect(ctx, testAppDSN())
	if err != nil {
		t.Fatalf("pgx.Connect listen: %v", err)
	}
	defer func() { _ = listenConn.Close(context.Background()) }()
	if _, err := listenConn.Exec(ctx, "LISTEN "+outbox.DefaultChannel); err != nil {
		t.Fatalf("LISTEN: %v", err)
	}

	tenantA := mustUUIDv7(t)
	tenantB := mustUUIDv7(t)
	userID := mustUUIDv7(t)
	tcA := txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userID,
		TraceID:       "obx-atom-" + shortTok(tenantA),
		PrincipalType: txmanager.PrincipalUser,
	}

	// Validation rejections inside real tx
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		if _, err := outbox.PublishTx(ctx, tx, outbox.Event{Topic: "t", IdempotencyKey: "k"}); err == nil {
			return errors.New("expected tenant_id validation error")
		}
		if _, err := outbox.PublishTx(ctx, tx, outbox.Event{TenantID: tenantA, IdempotencyKey: "k"}); err == nil {
			return errors.New("expected topic validation error")
		}
		if _, err := outbox.PublishTx(ctx, tx, outbox.Event{TenantID: tenantA, Topic: "t"}); err == nil {
			return errors.New("expected idempotency_key validation error")
		}
		if _, err := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantA,
			Topic:          "t",
			IdempotencyKey: "k",
			TraceID:        "bad\ntrace",
		}); err == nil {
			return errors.New("expected trace_id validation error")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("validation checks: %v", err)
	}

	// 1. Rollback path: neither DB row nor pg_notify may escape.
	ticketTopic := "ticket.created." + shortTok(tenantA)

	var rolledBackID uuid.UUID
	boom := errors.New("force rollback")
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		evt, err := outbox.PublishTx(obs.WithTraceID(ctx, "trace-rb-"+shortTok(tenantA)), tx, outbox.Event{
			TenantID:       tenantA,
			Topic:          ticketTopic,
			IdempotencyKey: "idem-rb-" + shortTok(tenantA),
			Payload:        []byte(`{"ok":false}`),
		})
		if err != nil {
			return err
		}
		rolledBackID = evt.ID
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom rollback error, got %v", err)
	}

	err = tm.WithinSystemTx(ctx, "obx-chk-rb", uuid.Nil, func(tx pgx.Tx) error {
		_, err := db.New(tx).GetOutboxEventByID(ctx, rolledBackID)
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("expected ErrNoRows for rolled-back event, got %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("verify rollback persistence: %v", err)
	}

	waitNoNotifyCtx, waitNoNotifyCancel := context.WithTimeout(ctx, 150*time.Millisecond)
	for {
		n, notifyErr := listenConn.WaitForNotification(waitNoNotifyCtx)
		if errors.Is(notifyErr, context.DeadlineExceeded) {
			break
		}
		if notifyErr != nil {
			waitNoNotifyCancel()
			t.Fatalf("unexpected notification wait error on rolled-back tx: %v", notifyErr)
		}
		if n != nil && n.Payload == rolledBackID.String() {
			waitNoNotifyCancel()
			t.Fatalf("unexpected notification delivered for rolled-back event %s", rolledBackID)
		}
	}
	waitNoNotifyCancel()

	// 2. Commit path + TraceID inheritance from obs context + notification delivery.
	ctxTrace := "trace-ctx-" + shortTok(tenantA)
	idemKey := "idem-ok-" + shortTok(tenantA)
	var committed db.CoreOutboxEvent
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		var err error
		committed, err = outbox.PublishTx(obs.WithTraceID(ctx, ctxTrace), tx, outbox.Event{
			TenantID:       tenantA,
			Topic:          ticketTopic,
			IdempotencyKey: idemKey,
			Payload:        []byte(`{"ticket":"TKT-1"}`),
		})
		return err
	})
	if err != nil {
		t.Fatalf("commit PublishTx: %v", err)
	}
	if committed.ID.Version() != 7 {
		t.Fatalf("expected UUIDv7 id, got v%d", committed.ID.Version())
	}
	if !committed.TraceID.Valid || committed.TraceID.String != ctxTrace {
		t.Fatalf("trace_id = %+v, want %q", committed.TraceID, ctxTrace)
	}
	if committed.Status != "pending" {
		t.Fatalf("status = %q, want pending", committed.Status)
	}

	// Drain notifications until we see committed.ID (in case parallel tests also notify).
	deadlineCtx, deadlineCancel := context.WithTimeout(ctx, 2*time.Second)
	defer deadlineCancel()
	seenNotify := false
	for !seenNotify {
		n, err := listenConn.WaitForNotification(deadlineCtx)
		if err != nil {
			t.Fatalf("WaitForNotification for committed event: %v", err)
		}
		if n.Payload == committed.ID.String() {
			seenNotify = true
		}
	}

	// 3. Idempotency conflict (23505) within same tenant, mapped cleanly by errcontract.
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, err := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantA,
			Topic:          ticketTopic,
			IdempotencyKey: idemKey,
			Payload:        []byte(`{"dup":true}`),
		})
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23505" {
		t.Fatalf("expected SQLSTATE 23505 on duplicate idempotency_key, got %v", err)
	}
	cErr := errcontract.ToConnectError(obs.WithTraceID(ctx, ctxTrace), err, logger)
	if cErr.Code() != connect.CodeAlreadyExists {
		t.Fatalf("errcontract code = %v, want CodeAlreadyExists", cErr.Code())
	}

	// Same idempotency key in Tenant B must succeed (tenant-scoped uniqueness).
	var tenantBEvent db.CoreOutboxEvent
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantB,
		UserID:        userID,
		TraceID:       "obx-tenb-" + shortTok(tenantB),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		var err error
		tenantBEvent, err = outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantB,
			Topic:          ticketTopic,
			IdempotencyKey: idemKey,
			Payload:        []byte(`{"tenant":"B"}`),
		})
		return err
	})
	if err != nil {
		t.Fatalf("same idempotency key in Tenant B failed: %v", err)
	}

	// Clean up test events via dispatcher so they don't linger pending in shared DB.
	d, err := outbox.NewDispatcher(outbox.DispatcherConfig{
		TxManager:   tm,
		TopicPrefix: ticketTopic,
		Logger:      logger,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	d.Subscribe(ticketTopic, func(_ context.Context, _ db.CoreOutboxEvent) error { return nil })
	for {
		n, err := d.DispatchOnce(ctx)
		if err != nil {
			t.Fatalf("cleanup DispatchOnce: %v", err)
		}
		if n == 0 {
			break
		}
	}

	// Confirm both events are now published and Tenant B cannot read Tenant A's event via RLS.
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantB,
		UserID:        userID,
		TraceID:       "obx-rls-" + shortTok(tenantB),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		if _, err := db.New(tx).GetOutboxEventByID(ctx, committed.ID); !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("RLS leak: Tenant B read Tenant A outbox event, err=%v", err)
		}
		gotB, err := db.New(tx).GetOutboxEventByID(ctx, tenantBEvent.ID)
		if err != nil || gotB.Status != "published" {
			return fmt.Errorf("expected Tenant B event published, got %+v err=%v", gotB, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("RLS check on core.outbox_events: %v", err)
	}
}

func TestOutboxRetryExponentialBackoffAndDeadLetter(t *testing.T) {
	pool := mustPool(t, 4)
	var logBuf bytes.Buffer
	logger := obs.NewLogger(&logBuf, slog.LevelInfo)
	tm := mustTxManager(t, pool, logger)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	tenantID := mustUUIDv7(t)
	userID := mustUUIDv7(t)
	traceID := "obx-dlq-" + shortTok(tenantID)
	topic := "dlq.test." + shortTok(tenantID)
	secretPayload := `{"secret_api_token":"super-secret-value-do-not-log"}`

	var evt db.CoreOutboxEvent
	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		var err error
		evt, err = outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantID,
			Topic:          topic,
			IdempotencyKey: "dlq-" + shortTok(tenantID),
			Payload:        []byte(secretPayload),
			TraceID:        traceID,
		})
		return err
	})
	if err != nil {
		t.Fatalf("PublishTx: %v", err)
	}

	d, err := outbox.NewDispatcher(outbox.DispatcherConfig{
		TxManager:   tm,
		TopicPrefix: topic,
		MaxAttempts: 3,
		BaseBackoff: 80 * time.Millisecond,
		MaxBackoff:  500 * time.Millisecond,
		Logger:      logger,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}

	var calls atomic.Int32
	var seenTrace, seenTenant string
	d.Subscribe(topic, func(hCtx context.Context, e db.CoreOutboxEvent) error {
		seenTrace = obs.TraceIDFromContext(hCtx)
		seenTenant = obs.TenantIDFromContext(hCtx)
		if e.ID != evt.ID {
			return nil
		}
		calls.Add(1)
		return errors.New("downstream webhook timeout")
	})

	// Attempt 1 (fails -> attempts=1, status=pending, backoff=80ms)
	n, err := d.DispatchOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("attempt 1 DispatchOnce = (%d, %v), want (1, nil)", n, err)
	}
	if seenTrace != traceID || seenTenant != tenantID.String() {
		t.Fatalf("handler context got trace=%q tenant=%q, want (%q, %q)", seenTrace, seenTenant, traceID, tenantID)
	}

	got1 := mustGetOutboxEvent(t, ctx, tm, evt.ID)
	if got1.Attempts != 1 || got1.Status != "pending" || !got1.LastError.Valid {
		t.Fatalf("after attempt 1: %+v", got1)
	}
	if !got1.NextAttemptAt.Time.After(got1.CreatedAt.Time) {
		t.Fatalf("expected next_attempt_at (%v) > created_at (%v)", got1.NextAttemptAt.Time, got1.CreatedAt.Time)
	}

	// Immediate DispatchOnce must NOT re-claim before next_attempt_at elapses.
	nImmediate, err := d.DispatchOnce(ctx)
	if err != nil || nImmediate != 0 {
		t.Fatalf("immediate DispatchOnce = (%d, %v), want (0, nil)", nImmediate, err)
	}

	// Wait past attempt 1 backoff (80ms) -> Attempt 2 (fails -> attempts=2, backoff=160ms)
	time.Sleep(120 * time.Millisecond)
	n, err = d.DispatchOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("attempt 2 DispatchOnce = (%d, %v), want (1, nil)", n, err)
	}
	got2 := mustGetOutboxEvent(t, ctx, tm, evt.ID)
	if got2.Attempts != 2 || got2.Status != "pending" {
		t.Fatalf("after attempt 2: %+v", got2)
	}
	backoff1 := got1.NextAttemptAt.Time.Sub(got1.CreatedAt.Time)
	backoff2 := got2.NextAttemptAt.Time.Sub(got1.NextAttemptAt.Time)
	if backoff2 <= backoff1 {
		t.Fatalf("expected exponential backoff growth: delta2=%v <= delta1=%v", backoff2, backoff1)
	}

	// Wait past attempt 2 backoff (160ms) -> Attempt 3 (fails -> attempts=3 -> dead_letter)
	time.Sleep(210 * time.Millisecond)
	n, err = d.DispatchOnce(ctx)
	if err != nil || n != 1 {
		t.Fatalf("attempt 3 DispatchOnce = (%d, %v), want (1, nil)", n, err)
	}
	got3 := mustGetOutboxEvent(t, ctx, tm, evt.ID)
	if got3.Attempts != 3 || got3.Status != "dead_letter" || got3.LastError.String != "downstream webhook timeout" {
		t.Fatalf("after attempt 3: %+v", got3)
	}
	if calls.Load() != 3 {
		t.Fatalf("handler call count = %d, want 3", calls.Load())
	}

	// Dead-letter events must never be claimed again.
	time.Sleep(50 * time.Millisecond)
	nAfterDLQ, err := d.DispatchOnce(ctx)
	if err != nil || nAfterDLQ != 0 {
		t.Fatalf("post-DLQ DispatchOnce = (%d, %v), want (0, nil)", nAfterDLQ, err)
	}

	// Ensure payload secrets never leaked into slog JSON logs.
	logText := logBuf.String()
	if strings.Contains(logText, "super-secret-value-do-not-log") {
		t.Fatalf("outbox payload leaked into logs: %s", logText)
	}
	if !strings.Contains(logText, traceID) {
		t.Fatalf("expected trace_id %q in structured logs: %s", traceID, logText)
	}
}

func TestOutboxListenNotifyImmediateWakeupAndConcurrentDispatch(t *testing.T) {
	pool := mustPool(t, 6)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	tm := mustTxManager(t, pool, logger)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	tenantID := mustUUIDv7(t)
	userID := mustUUIDv7(t)
	topic := "notify.fast." + shortTok(tenantID)

	// Huge PollInterval proves wake-up comes from PostgreSQL LISTEN/NOTIFY, not polling.
	d, err := outbox.NewDispatcher(outbox.DispatcherConfig{
		TxManager:    tm,
		ListenDSN:    testAppDSN(),
		Channel:      outbox.DefaultChannel,
		TopicPrefix:  topic,
		PollInterval: 30 * time.Second,
		BatchSize:    10,
		Logger:       logger,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}

	delivered := make(chan db.CoreOutboxEvent, 4)

	d.Subscribe(topic, func(_ context.Context, e db.CoreOutboxEvent) error {
		delivered <- e
		return nil
	})

	if err := d.Start(ctx); err != nil {
		t.Fatalf("Dispatcher.Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = d.Stop(stopCtx)
	})

	start := time.Now()
	var published db.CoreOutboxEvent
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "obx-ntf-" + shortTok(tenantID),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		var err error
		published, err = outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantID,
			Topic:          topic,
			IdempotencyKey: "ntf-" + shortTok(tenantID),
			Payload:        []byte(`{"fast":true}`),
		})
		return err
	})
	if err != nil {
		t.Fatalf("PublishTx: %v", err)
	}

	select {
	case got := <-delivered:
		if got.ID != published.ID {
			t.Fatalf("delivered id = %s, want %s", got.ID, published.ID)
		}
		if elapsed := time.Since(start); elapsed > 3*time.Second {
			t.Fatalf("LISTEN/NOTIFY delivery too slow (%v), expected < 3s", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for LISTEN/NOTIFY immediate outbox delivery")
	}

	// Verify FOR UPDATE SKIP LOCKED prevents duplicate delivery across two concurrent DispatchOnce calls.
	stopCtx, stopCancel := context.WithTimeout(ctx, 5*time.Second)
	if err := d.Stop(stopCtx); err != nil {
		stopCancel()
		t.Fatalf("Dispatcher.Stop: %v", err)
	}
	stopCancel()

	lockTopic := "lock.test." + shortTok(tenantID)
	var concCount atomic.Int32
	inHandler := make(chan struct{})
	releaseHandler := make(chan struct{})

	d1, err := outbox.NewDispatcher(outbox.DispatcherConfig{TxManager: tm, TopicPrefix: lockTopic, Logger: logger})
	if err != nil {
		t.Fatalf("NewDispatcher d1: %v", err)
	}
	d2, err := outbox.NewDispatcher(outbox.DispatcherConfig{TxManager: tm, TopicPrefix: lockTopic, Logger: logger})
	if err != nil {
		t.Fatalf("NewDispatcher d2: %v", err)
	}

	var once sync.Once
	d1.Subscribe(lockTopic, func(context.Context, db.CoreOutboxEvent) error {
		concCount.Add(1)
		once.Do(func() { close(inHandler) })
		<-releaseHandler
		return nil
	})
	d2.Subscribe(lockTopic, func(context.Context, db.CoreOutboxEvent) error {
		concCount.Add(1)
		return nil
	})

	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "obx-lock-" + shortTok(tenantID),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		_, err := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantID,
			Topic:          lockTopic,
			IdempotencyKey: "lock-" + shortTok(tenantID),
			Payload:        []byte(`{}`),
		})
		return err
	})
	if err != nil {
		t.Fatalf("PublishTx lock test: %v", err)
	}

	var wg sync.WaitGroup
	var n1, n2 int
	var err1, err2 error
	wg.Add(1)
	go func() {
		defer wg.Done()
		n1, err1 = d1.DispatchOnce(ctx)
	}()

	<-inHandler
	n2, err2 = d2.DispatchOnce(ctx)
	close(releaseHandler)
	wg.Wait()

	if err1 != nil || err2 != nil {
		t.Fatalf("concurrent DispatchOnce errs: err1=%v err2=%v", err1, err2)
	}
	if n1 != 1 || n2 != 0 || concCount.Load() != 1 {
		t.Fatalf("FOR UPDATE SKIP LOCKED failed: n1=%d n2=%d deliveries=%d", n1, n2, concCount.Load())
	}
}

func TestOutboxPollingFallbackAndAppModuleIntegration(t *testing.T) {
	pool := mustPool(t, 4)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	tm := mustTxManager(t, pool, logger)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	tenantID := mustUUIDv7(t)
	userID := mustUUIDv7(t)
	topic := "poll.fallback." + shortTok(tenantID)

	// Empty ListenDSN forces polling-only mode.
	d, err := outbox.NewDispatcher(outbox.DispatcherConfig{
		TxManager:    tm,
		TopicPrefix:  topic,
		PollInterval: 40 * time.Millisecond,
		Logger:       logger,
	})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}

	doneCh := make(chan uuid.UUID, 1)

	d.Subscribe(topic, func(_ context.Context, evt db.CoreOutboxEvent) error {
		if evt.Topic == topic {
			doneCh <- evt.ID
		}
		return nil
	})

	application, err := app.New(app.Config{
		AppName:       "ygg-outbox-test",
		ServerVersion: "v0.1.0",
		TxManager:     tm,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := application.Register(d); err != nil {
		t.Fatalf("app.Register: %v", err)
	}
	if err := application.Start(ctx); err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = application.Stop(stopCtx)
	})

	var published db.CoreOutboxEvent
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "obx-poll-" + shortTok(tenantID),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		var err error
		published, err = outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantID,
			Topic:          topic,
			IdempotencyKey: "poll-" + shortTok(tenantID),
			Payload:        []byte(`{"mode":"poll"}`),
		})
		return err
	})
	if err != nil {
		t.Fatalf("PublishTx: %v", err)
	}

	select {
	case gotID := <-doneCh:
		if gotID != published.ID {
			t.Fatalf("polled id = %s, want %s", gotID, published.ID)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for polling fallback delivery")
	}

	// Verify panic recovery marks event failed cleanly rather than crashing.
	panicTopic := "panic.test." + shortTok(tenantID)
	dPanic, err := outbox.NewDispatcher(outbox.DispatcherConfig{
		TxManager:   tm,
		TopicPrefix: panicTopic,
		MaxAttempts: 1,
		Logger:      logger,
	})
	if err != nil {
		t.Fatalf("NewDispatcher panic: %v", err)
	}
	dPanic.Subscribe(panicTopic, func(context.Context, db.CoreOutboxEvent) error {
		panic("boom handler")
	})

	var panicEvt db.CoreOutboxEvent
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "obx-pan-" + shortTok(tenantID),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		var err error
		panicEvt, err = outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantID,
			Topic:          panicTopic,
			IdempotencyKey: "pan-" + shortTok(tenantID),
			Payload:        []byte(`{}`),
		})
		return err
	})
	if err != nil {
		t.Fatalf("PublishTx panic event: %v", err)
	}

	if _, err := dPanic.DispatchOnce(ctx); err != nil {
		t.Fatalf("DispatchOnce with panic: %v", err)
	}
	gotPanic := mustGetOutboxEvent(t, ctx, tm, panicEvt.ID)
	if gotPanic.Status != "dead_letter" || gotPanic.Attempts != 1 || !strings.Contains(gotPanic.LastError.String, "boom handler") {
		t.Fatalf("expected dead_letter after panic with MaxAttempts=1, got %+v", gotPanic)
	}
}

func mustGetOutboxEvent(t *testing.T, ctx context.Context, tm *txmanager.TxManager, id uuid.UUID) db.CoreOutboxEvent {
	t.Helper()
	var evt db.CoreOutboxEvent
	err := tm.WithinSystemTx(ctx, "obx-read-"+shortTok(id), uuid.Nil, func(tx pgx.Tx) error {
		var err error
		evt, err = db.New(tx).GetOutboxEventByID(ctx, id)
		return err
	})
	if err != nil {
		t.Fatalf("GetOutboxEventByID(%s): %v", id, err)
	}
	return evt
}

func TestOutboxPayloadValidJSONPreserved(t *testing.T) {
	pool := mustPool(t, 2)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	tm := mustTxManager(t, pool, logger)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	tenantID := mustUUIDv7(t)
	userID := mustUUIDv7(t)
	topic := "json.roundtrip." + shortTok(tenantID)
	want := map[string]any{"ticket_no": "TKT-2026-0001", "count": float64(3)}
	raw, _ := json.Marshal(want)

	var evt db.CoreOutboxEvent
	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "obx-json-" + shortTok(tenantID),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		var err error
		evt, err = outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantID,
			Topic:          topic,
			IdempotencyKey: "json-" + shortTok(tenantID),
			Payload:        raw,
		})
		return err
	})
	if err != nil {
		t.Fatalf("PublishTx: %v", err)
	}

	d, err := outbox.NewDispatcher(outbox.DispatcherConfig{TxManager: tm, TopicPrefix: topic, Logger: logger})
	if err != nil {
		t.Fatalf("NewDispatcher: %v", err)
	}
	var gotPayload []byte
	d.Subscribe(topic, func(_ context.Context, e db.CoreOutboxEvent) error {
		if e.ID == evt.ID {
			gotPayload = e.Payload
		}
		return nil
	})
	if _, err := d.DispatchOnce(ctx); err != nil {
		t.Fatalf("DispatchOnce: %v", err)
	}
	if !bytes.Equal(gotPayload, raw) {
		t.Fatalf("payload mismatch: got %s, want %s", gotPayload, raw)
	}
}
