package webhook_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/vault"
	"github.com/Setiawan-22/yggdrasil/kernel/webhook"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

func shortID(id uuid.UUID) string {
	s := strings.ReplaceAll(id.String(), "-", "")
	return s[len(s)-10:]
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newTestVault(t *testing.T, env *testkit.Env, logOut io.Writer) *vault.Service {
	t.Helper()
	kek := []byte("01234567890123456789012345678901")
	kp, err := vault.NewEnvKeyProvider(1, map[int32][]byte{1: kek})
	if err != nil {
		t.Fatalf("vault.NewEnvKeyProvider: %v", err)
	}
	v, err := vault.New(env.TxManager, kp, obs.NewLogger(logOut, 0))
	if err != nil {
		t.Fatalf("vault.New: %v", err)
	}
	return v
}

func TestSigningTopicsAndTargetValidation(t *testing.T) {
	secret := []byte("whsec_unit_test_secret_material_32b")
	payload := []byte(`{"ticket_id":"TKT-1","status":"open"}`)
	now := time.Unix(1735689600, 0).UTC()

	sig := webhook.SignPayload(secret, now.Unix(), payload)
	if err := webhook.VerifySignature(secret, sig, payload, now.Add(30*time.Second), 5*time.Minute); err != nil {
		t.Fatalf("VerifySignature valid payload: %v", err)
	}
	if err := webhook.VerifySignature(secret, sig, []byte(`{"tampered":true}`), now, 5*time.Minute); err == nil {
		t.Fatal("expected VerifySignature to reject tampered payload")
	}
	if err := webhook.VerifySignature(secret, sig, payload, now.Add(10*time.Minute), 5*time.Minute); err == nil {
		t.Fatal("expected VerifySignature to reject stale timestamp")
	}

	if !webhook.MatchTopic([]string{"ticket.*"}, "ticket.created") {
		t.Fatal("expected ticket.* to match ticket.created")
	}
	if !webhook.MatchTopic([]string{"*"}, "anything.goes") {
		t.Fatal("expected * to match anything.goes")
	}
	if webhook.MatchTopic([]string{"invoice.paid"}, "ticket.created") {
		t.Fatal("did not expect invoice.paid to match ticket.created")
	}

	if err := webhook.ValidateTargetURL("https://hooks.example.com/events", false); err != nil {
		t.Fatalf("expected public HTTPS URL to pass: %v", err)
	}
	for _, blocked := range []string{
		"http://127.0.0.1:8080/hook",
		"http://localhost/hook",
		"http://169.254.169.254/latest",
		"http://10.0.0.15/internal",
		"ftp://hooks.example.com/file",
	} {
		if err := webhook.ValidateTargetURL(blocked, false); err == nil {
			t.Fatalf("expected SSRF/private URL %q to be blocked", blocked)
		}
	}
	if err := webhook.ValidateTargetURL("http://127.0.0.1:8080/hook", true); err != nil {
		t.Fatalf("expected private URL with allowPrivate=true to pass: %v", err)
	}
}

func TestWebhookRLSSecretRedactionAndDeliveryPipeline(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	var logBuf syncBuffer
	logger := obs.NewLogger(&logBuf, 0)
	vaultSvc := newTestVault(t, env, &logBuf)

	type capturedWebhook struct {
		signature string
		event     string
		delivery  string
		body      []byte
	}
	recvCh := make(chan capturedWebhook, 4)
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		recvCh <- capturedWebhook{
			signature: r.Header.Get(webhook.HeaderSignature),
			event:     r.Header.Get(webhook.HeaderEventTopic),
			delivery:  r.Header.Get(webhook.HeaderDeliveryID),
			body:      body,
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	queueName := "webhook_ok_" + shortID(testkit.MustUUIDv7(t))
	jobSvc, err := jobs.New(jobs.Config{
		Pool:              env.Pool,
		Schema:            "core",
		Queues:            map[string]river.QueueConfig{queueName: {MaxWorkers: 2}},
		Logger:            logger,
		MaxAttempts:       2,
		FetchCooldown:     10 * time.Millisecond,
		FetchPollInterval: 30 * time.Millisecond,
		TestOnly:          true,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	whSvc, err := webhook.NewService(webhook.ServiceConfig{
		TxManager:           env.TxManager,
		Vault:               vaultSvc,
		Jobs:                jobSvc,
		AllowPrivateTargets: true,
		JobQueue:            queueName,
		Logger:              logger,
	})
	if err != nil {
		t.Fatalf("webhook.NewService: %v", err)
	}
	if err := whSvc.RegisterWorkers(jobSvc); err != nil {
		t.Fatalf("RegisterWorkers: %v", err)
	}

	topicPrefix := "whtest." + shortID(testkit.MustUUIDv7(t)) + "."
	eventTopic := topicPrefix + "ticket.created"

	outboxDisp, err := outbox.NewDispatcher(outbox.DispatcherConfig{
		TxManager:    env.TxManager,
		ListenDSN:    env.DSN,
		TopicPrefix:  topicPrefix,
		PollInterval: 50 * time.Millisecond,
		Logger:       logger,
	})
	if err != nil {
		t.Fatalf("outbox.NewDispatcher: %v", err)
	}
	whSvc.RegisterOutboxHandler(outboxDisp, eventTopic)

	application, err := app.New(app.Config{
		AppName:       "ygg-webhook-ok-test",
		ServerVersion: "v0.3.0",
		TxManager:     env.TxManager,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := application.Register(jobSvc, outboxDisp); err != nil {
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

	tenA := testkit.CreateTenant(t, ctx, env)
	tenB := testkit.CreateTenant(t, ctx, env)
	userA := testkit.MustUUIDv7(t)

	epTrace := testkit.NewTraceID("wh-ep")
	tcA := txmanager.TxContext{
		TenantID:      tenA.ID,
		UserID:        userA,
		TraceID:       epTrace,
		PrincipalType: txmanager.PrincipalUser,
	}
	tcB := txmanager.TxContext{
		TenantID:      tenB.ID,
		UserID:        testkit.MustUUIDv7(t),
		TraceID:       testkit.NewTraceID("wh-b"),
		PrincipalType: txmanager.PrincipalUser,
	}

	ep, plainSecret, err := whSvc.UpsertEndpoint(ctx, tcA, webhook.UpsertEndpointInput{
		Name:        "Helpdesk Receiver",
		TargetURL:   receiver.URL + "/webhook",
		EventTopics: []string{topicPrefix + "*"},
		IsActive:    true,
		TimeoutMs:   3000,
		MaxRetries:  3,
	})
	if err != nil {
		t.Fatalf("UpsertEndpoint: %v", err)
	}
	if !strings.HasPrefix(plainSecret, webhook.SigningSecretPrefix) {
		t.Fatalf("expected signing secret prefix %q, got %q", webhook.SigningSecretPrefix, plainSecret)
	}
	if strings.Contains(logBuf.String(), plainSecret) {
		t.Fatal("SECURITY VIOLATION: signing secret appeared in slog output")
	}
	_ = testkit.AssertAuditLogged(t, ctx, env, epTrace, "core", "webhook_endpoints", "INSERT", ep.ID)

	// Emit domain outbox event for Tenant A.
	evPayload, _ := json.Marshal(map[string]string{"ticket_no": "TKT-9001"})
	if err := env.TxManager.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, oErr := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenA.ID,
			Topic:          eventTopic,
			IdempotencyKey: "wh-ok-" + shortID(ep.ID),
			Payload:        evPayload,
			TraceID:        tcA.TraceID,
		})
		return oErr
	}); err != nil {
		t.Fatalf("outbox.PublishTx: %v", err)
	}

	var got capturedWebhook
	select {
	case got = <-recvCh:
	case <-time.After(12 * time.Second):
		t.Fatal("timed out waiting for signed webhook HTTP delivery")
	}

	if got.event != eventTopic {
		t.Fatalf("X-Ygg-Event = %q, want %s", got.event, eventTopic)
	}
	if err := webhook.VerifySignature([]byte(plainSecret), got.signature, got.body, time.Now().UTC(), 5*time.Minute); err != nil {
		t.Fatalf("VerifySignature on delivered webhook failed: %v", err)
	}

	// Verify DB delivery transitioned to delivered and RLS isolates Tenant A vs Tenant B.
	var deliveries []db.CoreWebhookDelivery
	for range 20 {
		deliveries, err = whSvc.ListDeliveries(ctx, tcA, ep.ID, "", 10)
		if err == nil && len(deliveries) == 1 && deliveries[0].Status == webhook.StatusDelivered {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(deliveries) != 1 || deliveries[0].Status != webhook.StatusDelivered || deliveries[0].LastHttpStatus.Int32 != 200 {
		t.Fatalf("expected 1 delivered webhook (HTTP 200), got %+v", deliveries)
	}

	testkit.AssertRLSIsolated(t, ctx, env, tcA, tcB, func(tx pgx.Tx) (int, error) {
		rows, err := db.New(tx).ListWebhookEndpoints(ctx)
		return len(rows), err
	})
	testkit.AssertRLSIsolated(t, ctx, env, tcA, tcB, func(tx pgx.Tx) (int, error) {
		rows, err := db.New(tx).ListWebhookDeliveries(ctx, db.ListWebhookDeliveriesParams{Limit: 20})
		return len(rows), err
	})
}

func TestWebhookRetryDeadLetterCircuitBreakerAndReplay(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, 0)
	vaultSvc := newTestVault(t, env, io.Discard)

	var (
		failMode atomic.Bool
		attempts atomic.Int32
		mu       sync.Mutex
		okBodies []string
	)
	failMode.Store(true)

	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		attempts.Add(1)
		if failMode.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		mu.Lock()
		okBodies = append(okBodies, string(body))
		mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	queueName := "webhook_dlq_" + shortID(testkit.MustUUIDv7(t))
	jobSvc, err := jobs.New(jobs.Config{
		Pool:              env.Pool,
		Schema:            "core",
		Queues:            map[string]river.QueueConfig{queueName: {MaxWorkers: 1}},
		Logger:            logger,
		MaxAttempts:       1,
		FetchCooldown:     10 * time.Millisecond,
		FetchPollInterval: 30 * time.Millisecond,
		TestOnly:          true,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	whSvc, err := webhook.NewService(webhook.ServiceConfig{
		TxManager:           env.TxManager,
		Vault:               vaultSvc,
		Jobs:                jobSvc,
		AllowPrivateTargets: true,
		FailureThreshold:    2,
		BreakerResetTimeout: 30 * time.Second,
		BaseRetryBackoff:    60 * time.Millisecond,
		MaxRetryBackoff:     120 * time.Millisecond,
		JobQueue:            queueName,
		Logger:              logger,
	})
	if err != nil {
		t.Fatalf("webhook.NewService: %v", err)
	}
	if err := whSvc.RegisterWorkers(jobSvc); err != nil {
		t.Fatalf("RegisterWorkers: %v", err)
	}

	application, err := app.New(app.Config{
		AppName:       "ygg-webhook-dlq-test",
		ServerVersion: "v0.3.0",
		TxManager:     env.TxManager,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := application.Register(jobSvc); err != nil {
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

	ten := testkit.CreateTenant(t, ctx, env)
	tc := txmanager.TxContext{
		TenantID:      ten.ID,
		UserID:        testkit.MustUUIDv7(t),
		TraceID:       testkit.NewTraceID("wh-dlq"),
		PrincipalType: txmanager.PrincipalUser,
	}

	ep, _, err := whSvc.UpsertEndpoint(ctx, tc, webhook.UpsertEndpointInput{
		Name:        "Flaky Receiver",
		TargetURL:   receiver.URL + "/flaky",
		EventTopics: []string{"invoice.*"},
		IsActive:    true,
		TimeoutMs:   2000,
		MaxRetries:  2, // 1 initial attempt + 2 retries = 3 total attempts; circuit opens on 2nd failure.
	})
	if err != nil {
		t.Fatalf("UpsertEndpoint: %v", err)
	}

	if err := whSvc.HandleOutboxEvent(ctx, db.CoreOutboxEvent{
		ID:             testkit.MustUUIDv7(t),
		TenantID:       ten.ID,
		Topic:          "invoice.overdue",
		IdempotencyKey: "dlq-" + shortID(ep.ID),
		Payload:        []byte(`{"invoice":"INV-10"}`),
	}); err != nil {
		t.Fatalf("HandleOutboxEvent: %v", err)
	}

	// Wait until retries exhaust and delivery settles in dead_letter.
	var dlqDelivery db.CoreWebhookDelivery
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		list, lErr := whSvc.ListDeliveries(ctx, tc, ep.ID, webhook.StatusDeadLetter, 10)
		if lErr == nil && len(list) == 1 {
			dlqDelivery = list[0]
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if dlqDelivery.ID == uuid.Nil {
		listAll, _ := whSvc.ListDeliveries(ctx, tc, ep.ID, "", 10)
		t.Fatalf("timed out waiting for dead_letter delivery; current state=%+v", listAll)
	}
	if dlqDelivery.AttemptCount != 3 {
		t.Fatalf("expected 3 recorded attempts (initial + 2 retries), got %d", dlqDelivery.AttemptCount)
	}
	// Because FailureThreshold == 2, HTTP receiver received at most 2 calls while 3rd attempt failed fast on open circuit!
	if gotCalls := attempts.Load(); gotCalls != 2 {
		t.Fatalf("expected CircuitBreaker to short-circuit 3rd HTTP attempt (want 2 HTTP calls, got %d)", gotCalls)
	}
	if !strings.Contains(dlqDelivery.LastError.String, "unavailable") && !strings.Contains(dlqDelivery.LastError.String, "circuit") {
		t.Logf("dlq last_error: %q", dlqDelivery.LastError.String)
	}

	// Recover target server and trigger ReplayWebhookDelivery.
	failMode.Store(false)
	replayed, err := whSvc.ReplayDelivery(ctx, tc, dlqDelivery.ID)
	if err != nil {
		t.Fatalf("ReplayDelivery: %v", err)
	}
	if replayed.Status != webhook.StatusPending || replayed.AttemptCount != 0 {
		t.Fatalf("expected replayed delivery reset to pending (attempts=0), got %+v", replayed)
	}

	var recovered db.CoreWebhookDelivery
	deadline = time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		list, lErr := whSvc.ListDeliveries(ctx, tc, ep.ID, webhook.StatusDelivered, 10)
		if lErr == nil && len(list) == 1 {
			recovered = list[0]
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if recovered.ID != dlqDelivery.ID || recovered.Status != webhook.StatusDelivered {
		t.Fatalf("expected replayed delivery %s to reach delivered, got %+v", dlqDelivery.ID, recovered)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(okBodies) != 1 || !strings.Contains(okBodies[0], "INV-10") {
		t.Fatalf("expected recovered receiver body INV-10, got %v", okBodies)
	}
}
