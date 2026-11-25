package realtime_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type sseFrame struct {
	ID    string
	Event string
	Data  string
	Raw   string
}

func readNextFrame(t *testing.T, reader *bufio.Reader, timeout time.Duration) (sseFrame, error) {
	t.Helper()
	type result struct {
		frame sseFrame
		err   error
	}
	ch := make(chan result, 1)
	go func() {
		var frame sseFrame
		var lines []string
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				ch <- result{frame: frame, err: err}
				return
			}
			trimmed := strings.TrimRight(line, "\r\n")
			if trimmed == "" {
				if len(lines) == 0 {
					continue
				}
				frame.Raw = strings.Join(lines, "\n")
				ch <- result{frame: frame}
				return
			}
			lines = append(lines, trimmed)
			switch {
			case strings.HasPrefix(trimmed, "id:"):
				frame.ID = strings.TrimSpace(strings.TrimPrefix(trimmed, "id:"))
			case strings.HasPrefix(trimmed, "event:"):
				frame.Event = strings.TrimSpace(strings.TrimPrefix(trimmed, "event:"))
			case strings.HasPrefix(trimmed, "data:"):
				part := strings.TrimSpace(strings.TrimPrefix(trimmed, "data:"))
				if frame.Data == "" {
					frame.Data = part
				} else {
					frame.Data += "\n" + part
				}
			}
		}
	}()

	select {
	case res := <-ch:
		return res.frame, res.err
	case <-time.After(timeout):
		return sseFrame{}, context.DeadlineExceeded
	}
}

func TestHub_AuthZeroTrustTenantUserScopingReplayHeartbeatAndDrain(t *testing.T) {
	ctx := context.Background()
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	jwtSecret := []byte("yggdrasil-realtime-sse-secret-01234567890")

	hub := realtime.New(realtime.HubConfig{
		AuthConfig: &iam.AuthConfig{
			JWTSecret: jwtSecret,
			Logger:    logger,
		},
		HeartbeatInterval: 60 * time.Millisecond,
		ReplayBufferSize:  16,
		MaxConnsPerUser:   2,
		MaxConnsPerTenant: 10,
		Logger:            logger,
	})

	mux := http.NewServeMux()
	if err := hub.RegisterRoutes(mux, nil); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}
	if err := hub.Start(ctx); err != nil {
		t.Fatalf("hub.Start: %v", err)
	}
	t.Cleanup(func() { _ = hub.Stop(context.Background()) })

	ts := httptest.NewServer(obs.TraceMiddleware(mux, logger, nil))
	t.Cleanup(ts.Close)

	tenantA := uuid.New()
	tenantB := uuid.New()
	branchA := uuid.New()
	userA1 := uuid.New()
	memA1 := uuid.New()
	userA2 := uuid.New()
	memA2 := uuid.New()

	pA1 := iam.Principal{
		UserID:        userA1,
		TenantID:      tenantA,
		OrgUnitID:     branchA,
		MembershipID:  memA1,
		PrincipalType: txmanager.PrincipalUser,
		Roles:         []string{"agent"},
		Authenticated: true,
		AuthMethod:    iam.AuthMethodJWT,
	}
	tokA1 := testkit.SignTestJWT(t, pA1, jwtSecret)

	// 1. Reject unauthenticated request even when spoofed X-Tenant-Id / X-User-Id / query params exist.
	unauthReq, _ := http.NewRequest(http.MethodGet, ts.URL+realtime.DefaultSSEPath+"?tenant_id="+tenantA.String(), nil)
	unauthReq.Header.Set("X-Tenant-Id", tenantA.String())
	unauthReq.Header.Set("X-User-Id", userA1.String())
	unauthResp, err := ts.Client().Do(unauthReq)
	if err != nil {
		t.Fatalf("unauth request: %v", err)
	}
	_ = unauthResp.Body.Close()
	if unauthResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth SSE status = %d, want 401", unauthResp.StatusCode)
	}

	// 2. Open verified SSE connection as A1 (ignoring spoofed headers trying to impersonate Tenant B).
	sseReq1, _ := http.NewRequest(http.MethodGet, ts.URL+realtime.DefaultSSEPath, nil)
	sseReq1.Header.Set("Authorization", "Bearer "+tokA1)
	sseReq1.Header.Set("X-Tenant-Id", tenantB.String())
	resp1, err := (&http.Client{}).Do(sseReq1)
	if err != nil {
		t.Fatalf("open SSE 1: %v", err)
	}
	if resp1.StatusCode != http.StatusOK {
		_ = resp1.Body.Close()
		t.Fatalf("SSE 1 status = %d, want 200", resp1.StatusCode)
	}
	r1 := bufio.NewReader(resp1.Body)

	// Consume initial retry frame + at least one heartbeat.
	first, err := readNextFrame(t, r1, 2*time.Second)
	if err != nil || !strings.Contains(first.Raw, "retry:") {
		t.Fatalf("expected retry frame, got (%+v, %v)", first, err)
	}
	hb, err := readNextFrame(t, r1, 2*time.Second)
	if err != nil || !strings.Contains(hb.Raw, ": heartbeat") {
		t.Fatalf("expected heartbeat frame, got (%+v, %v)", hb, err)
	}

	// Publish: cross-tenant event, wrong-user event, and matching tenant+user event.
	_ = hub.Publish(ctx, realtime.Event{
		Type:     "ticket.updated",
		TenantID: tenantB,
		Payload:  json.RawMessage(`{"secret":"tenant-b"}`),
	})
	_ = hub.Publish(ctx, realtime.Event{
		Type:         "notification.created",
		TenantID:     tenantA,
		MembershipID: uuid.NullUUID{UUID: memA2, Valid: true},
		UserID:       uuid.NullUUID{UUID: userA2, Valid: true},
		Payload:      json.RawMessage(`{"secret":"other-user"}`),
	})
	_ = hub.Publish(ctx, realtime.Event{
		ID:        "01950000-0000-7000-8000-000000000001",
		Type:      "ticket.updated",
		TenantID:  tenantA,
		OrgUnitID: uuid.NullUUID{UUID: branchA, Valid: true},
		Payload:   json.RawMessage(`{"ticket":"T-1"}`),
	})

	for {
		f, fErr := readNextFrame(t, r1, 2*time.Second)
		if fErr != nil {
			t.Fatalf("waiting for matching event: %v", fErr)
		}
		if strings.HasPrefix(f.Raw, ": heartbeat") {
			continue
		}
		if f.Event != "ticket.updated" || !strings.Contains(f.Data, `"T-1"`) {
			t.Fatalf("unexpected or leaked event delivered to A1: %+v", f)
		}
		break
	}

	// Publish 2nd matching event while A1 disconnects, then reconnect with Last-Event-ID.
	_ = resp1.Body.Close()
	disconnectDeadline := time.Now().Add(2 * time.Second)
	for hub.ActiveConnections(tenantA) > 0 {
		if time.Now().After(disconnectDeadline) {
			t.Fatalf("SSE 1 subscriber did not unregister within 2s (remaining=%d)", hub.ActiveConnections(tenantA))
		}
		time.Sleep(10 * time.Millisecond)
	}

	_ = hub.Publish(ctx, realtime.Event{
		ID:        "01950000-0000-7000-8000-000000000002",
		Type:      "approval.requested",
		TenantID:  tenantA,
		OrgUnitID: uuid.NullUUID{UUID: branchA, Valid: true},
		Payload:   json.RawMessage(`{"step":1}`),
	})

	replayReq, _ := http.NewRequest(http.MethodGet, ts.URL+realtime.DefaultSSEPath, nil)
	replayReq.Header.Set("Authorization", "Bearer "+tokA1)
	replayReq.Header.Set("Last-Event-ID", "01950000-0000-7000-8000-000000000001")
	replayResp, err := (&http.Client{}).Do(replayReq)
	if err != nil {
		t.Fatalf("reconnect SSE: %v", err)
	}
	defer replayResp.Body.Close()

	rReplay := bufio.NewReader(replayResp.Body)
	_, _ = readNextFrame(t, rReplay, 2*time.Second) // retry hint
	replayed, err := readNextFrame(t, rReplay, 2*time.Second)
	if err != nil {
		t.Fatalf("read replayed frame: %v", err)
	}
	if replayed.ID != "01950000-0000-7000-8000-000000000002" || replayed.Event != "approval.requested" {
		t.Fatalf("unexpected replayed frame: %+v", replayed)
	}

	// 3. Enforce per-user connection cap (MaxConnsPerUser=2; 1 open now, open 2nd, 3rd returns 429).
	req2, _ := http.NewRequest(http.MethodGet, ts.URL+realtime.DefaultSSEPath, nil)
	req2.Header.Set("Authorization", "Bearer "+tokA1)
	resp2, err := (&http.Client{}).Do(req2)
	if err != nil {
		t.Fatalf("open SSE 2: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("SSE 2 status = %d, want 200", resp2.StatusCode)
	}

	req3, _ := http.NewRequest(http.MethodGet, ts.URL+realtime.DefaultSSEPath, nil)
	req3.Header.Set("Authorization", "Bearer "+tokA1)
	resp3, err := (&http.Client{}).Do(req3)
	if err != nil {
		t.Fatalf("open SSE 3: %v", err)
	}
	_ = resp3.Body.Close()
	if resp3.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("3rd concurrent user SSE status = %d, want 429", resp3.StatusCode)
	}

	// 4. Graceful drain: hub.Stop emits event: system.reconnect and closes stream cleanly.
	stopDone := make(chan error, 1)
	go func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		stopDone <- hub.Stop(stopCtx)
	}()

	var sawReconnect bool
	for range 10 {
		f, fErr := readNextFrame(t, rReplay, 2*time.Second)
		if fErr != nil {
			break
		}
		if f.Event == "system.reconnect" && strings.Contains(f.Data, "server_draining") {
			sawReconnect = true
			break
		}
	}
	if !sawReconnect {
		t.Fatal("expected event: system.reconnect on hub.Stop()")
	}
	if err := <-stopDone; err != nil {
		t.Fatalf("hub.Stop: %v", err)
	}
}

func TestHub_TwoInstanceRelayAndTransactionalPublishTx(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	jwtSecret := []byte("yggdrasil-realtime-ha-relay-secret-012345")

	channel := cleanSSEChannel("ygg_sse_relay_" + testkit.MustUUIDv7(t).String()[:8])

	busA, err := ha.NewBus(ha.BusConfig{
		TxManager:  env.TxManager,
		ListenDSN:  env.DSN,
		Channel:    channel,
		InstanceID: "sse-node-a",
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("NewBus(A): %v", err)
	}
	busB, err := ha.NewBus(ha.BusConfig{
		TxManager:  env.TxManager,
		ListenDSN:  env.DSN,
		Channel:    channel,
		InstanceID: "sse-node-b",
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

	hubA := realtime.New(realtime.HubConfig{Bus: busA, Logger: logger})
	hubB := realtime.New(realtime.HubConfig{
		Bus:        busB,
		AuthConfig: &iam.AuthConfig{JWTSecret: jwtSecret, Logger: logger},
		Logger:     logger,
	})

	if err := hubA.Start(ctx); err != nil {
		t.Fatalf("hubA.Start: %v", err)
	}
	t.Cleanup(func() { _ = hubA.Stop(context.Background()) })

	if err := hubB.Start(ctx); err != nil {
		t.Fatalf("hubB.Start: %v", err)
	}
	t.Cleanup(func() { _ = hubB.Stop(context.Background()) })

	muxB := http.NewServeMux()
	if err := hubB.RegisterRoutes(muxB, nil); err != nil {
		t.Fatalf("hubB.RegisterRoutes: %v", err)
	}
	srvB := httptest.NewServer(muxB)
	t.Cleanup(srvB.Close)

	bundle := testkit.SeedTenantBundle(t, ctx, env, "sseha", "admin")
	tok := testkit.SignTestJWT(t, bundle.Principal, jwtSecret)

	reqB, _ := http.NewRequest(http.MethodGet, srvB.URL+realtime.DefaultSSEPath, nil)
	reqB.Header.Set("Authorization", "Bearer "+tok)
	respB, err := (&http.Client{}).Do(reqB)
	if err != nil {
		t.Fatalf("connect SSE on Instance B: %v", err)
	}
	defer respB.Body.Close()

	readerB := bufio.NewReader(respB.Body)
	if f, err := readNextFrame(t, readerB, 2*time.Second); err != nil || !strings.Contains(f.Raw, "retry:") {
		t.Fatalf("expected retry frame from B, got (%+v, %v)", f, err)
	}

	// Rolled-back transaction on Instance A must NOT reach Instance B.
	rollbackSentinel := errors.New("abort tx")
	_ = env.TxManager.WithinTx(ctx, bundle.TxContext, func(tx pgx.Tx) error {
		if err := hubA.PublishTx(ctx, tx, realtime.Event{
			Type:     "ticket.rolled_back",
			TenantID: bundle.Tenant.ID,
			Payload:  json.RawMessage(`{"aborted":true}`),
		}); err != nil {
			t.Fatalf("PublishTx(rollback): %v", err)
		}
		return rollbackSentinel
	})

	// Committed PublishTx on Instance A MUST arrive on Instance B's SSE stream.
	if err := env.TxManager.WithinTx(ctx, bundle.TxContext, func(tx pgx.Tx) error {
		return hubA.PublishTx(ctx, tx, realtime.Event{
			Type:     "ticket.committed",
			TenantID: bundle.Tenant.ID,
			Payload:  json.RawMessage(`{"ticket":"T-HA-99"}`),
		})
	}); err != nil {
		t.Fatalf("WithinTx(commit): %v", err)
	}

	frame, err := readNextFrame(t, readerB, 3*time.Second)
	if err != nil {
		t.Fatalf("Instance B did not receive relayed SSE event from Instance A: %v", err)
	}
	if frame.Event != "ticket.committed" || !strings.Contains(frame.Data, `"T-HA-99"`) {
		t.Fatalf("unexpected relayed SSE frame on B: %+v", frame)
	}
}

func cleanSSEChannel(raw string) string {
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}
