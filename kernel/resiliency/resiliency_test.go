package resiliency_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	shellv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/shell/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/shell/v1/shellv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/resiliency"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
)

type stubShellHandler struct{}

func (stubShellHandler) GetManifest(_ context.Context, _ *shellv1.GetManifestRequest) (*shellv1.GetManifestResponse, error) {
	return &shellv1.GetManifestResponse{AppName: "resiliency-test"}, nil
}

func (stubShellHandler) GetPublicConfig(_ context.Context, _ *shellv1.GetPublicConfigRequest) (*shellv1.GetPublicConfigResponse, error) {
	return &shellv1.GetPublicConfigResponse{AppName: "resiliency-test"}, nil
}

func TestRateLimiter_ScopesRefillAndProxyTrust(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	rl := resiliency.NewRateLimiter(resiliency.RateLimiterConfig{
		Limits: resiliency.Limits{
			IP:     resiliency.ScopeLimits{RequestsPerSecond: 10, Burst: 10},
			Tenant: resiliency.ScopeLimits{RequestsPerSecond: 5, Burst: 3},
			User:   resiliency.ScopeLimits{RequestsPerSecond: 1, Burst: 2},
		},
		Now: clock,
	})

	ctx := context.Background()
	tenantA := uuid.New()
	tenantB := uuid.New()
	user1 := uuid.New()
	user2 := uuid.New()

	// User 1 hits user burst=2, 3rd rejected on scope="user".
	if d := rl.Allow(ctx, "198.51.100.1", tenantA, user1); !d.Allowed {
		t.Fatalf("req 1 denied: %+v", d)
	}
	if d := rl.Allow(ctx, "198.51.100.1", tenantA, user1); !d.Allowed {
		t.Fatalf("req 2 denied: %+v", d)
	}
	d3 := rl.Allow(ctx, "198.51.100.1", tenantA, user1)
	if d3.Allowed || d3.Scope != "user" || d3.RetryAfter < time.Second {
		t.Fatalf("req 3 want denied scope=user, got %+v", d3)
	}

	// User 2 in tenantA still succeeds until tenant burst=3 is exhausted (2+1=3 used, 4th fails on tenant).
	if d := rl.Allow(ctx, "198.51.100.1", tenantA, user2); !d.Allowed {
		t.Fatalf("user2 req1 denied: %+v", d)
	}
	d4 := rl.Allow(ctx, "198.51.100.1", tenantA, user2)
	if d4.Allowed || d4.Scope != "tenant" {
		t.Fatalf("user2 req2 want denied scope=tenant, got %+v", d4)
	}

	// Tenant B on a different IP is unaffected by Tenant A saturation.
	if d := rl.Allow(ctx, "198.51.100.2", tenantB, user1); !d.Allowed {
		t.Fatalf("tenantB should be isolated: %+v", d)
	}

	// Advancing clock by 1s refills User 1 and Tenant A buckets.
	advance(1 * time.Second)
	if d := rl.Allow(ctx, "198.51.100.1", tenantA, user1); !d.Allowed {
		t.Fatalf("expected refill after 1s, got %+v", d)
	}
}

func TestRateLimiter_HTTPAndConnectContracts(t *testing.T) {
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	tenantID := uuid.New()
	userID := uuid.New()

	// ConnectRPC interceptor returns RATE_LIMITED (ResourceExhausted) + Retry-After header.
	rl := resiliency.NewRateLimiter(resiliency.RateLimiterConfig{
		Limits: resiliency.Limits{
			User: resiliency.ScopeLimits{RequestsPerSecond: 1, Burst: 1},
		},
	})
	authInject := func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			p := iam.Principal{
				Authenticated: true,
				PrincipalType: txmanager.PrincipalUser,
				TenantID:      tenantID,
				UserID:        userID,
			}
			return next(iam.WithPrincipal(ctx, p), spec, stream)
		}
	}

	srv := connect.NewServer(authInject, resiliency.RateLimitInterceptor(rl, logger))
	mux := http.NewServeMux()
	shellv1connect.RegisterShellServiceHandler(srv, stubShellHandler{})
	connecthttp.Mount(mux, srv)

	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	client := shellv1connect.NewShellServiceClient(connect.NewClient(
		connecthttp.NewTransport(ts.Client(), ts.URL),
	))

	if _, err := client.GetManifest(context.Background(), &shellv1.GetManifestRequest{}); err != nil {
		t.Fatalf("first GetManifest: %v", err)
	}
	clientCtx, clientCallInfo := connect.NewClientContext(context.Background())
	_, err2 := client.GetManifest(clientCtx, &shellv1.GetManifestRequest{})
	var cErr *connect.Error
	if !errors.As(err2, &cErr) || cErr.Code() != connect.CodeResourceExhausted {
		t.Fatalf("expected ResourceExhausted, got %v", err2)
	}
	if retryHdr := clientCallInfo.ResponseHeader().Get("Retry-After"); retryHdr == "" {
		t.Fatal("expected Retry-After header on rate-limited ConnectRPC response")
	}
	if len(cErr.Details()) == 0 {
		t.Fatal("expected ErrorDetail on rate-limited ConnectRPC response")
	}
	detailMsg, uErr := connectproto.UnmarshalErrorDetail(cErr.Details()[0])
	if uErr != nil {
		t.Fatalf("UnmarshalErrorDetail: %v", uErr)
	}
	detail, ok := detailMsg.(*errv1.ErrorDetail)
	if !ok {
		t.Fatalf("unexpected ErrorDetail message type: %T", detailMsg)
	}
	if detail.GetCode() != "RATE_LIMITED" || detail.GetI18NKey() != "err.resiliency.rate_limited" || !detail.GetRetryable() {
		t.Fatalf("unexpected ErrorDetail: %+v", detail)
	}

	// HTTP middleware ignores spoofed X-Forwarded-For unless TrustProxyHeaders=true.
	httpRL := resiliency.NewRateLimiter(resiliency.RateLimiterConfig{
		Limits: resiliency.Limits{
			IP: resiliency.ScopeLimits{RequestsPerSecond: 1, Burst: 1},
		},
		TrustProxyHeaders: false,
	})
	handler := resiliency.RateLimitHTTPMiddleware(httpRL, logger, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	req1 := httptest.NewRequest(http.MethodGet, "/api/v1/realtime/events", nil)
	req1.RemoteAddr = "192.0.2.10:12345"
	req1.Header.Set("X-Forwarded-For", "198.51.100.1")
	rec1 := httptest.NewRecorder()
	handler.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("HTTP req 1 status = %d, want 200", rec1.Code)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/realtime/events", nil)
	req2.RemoteAddr = "192.0.2.10:12346"
	req2.Header.Set("X-Forwarded-For", "198.51.100.99") // Spoofed XFF must not bypass RemoteAddr bucket.
	rec2 := httptest.NewRecorder()
	handler.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusTooManyRequests || rec2.Header().Get("Retry-After") == "" {
		t.Fatalf("HTTP req 2 status=%d Retry-After=%q, want 429 + header", rec2.Code, rec2.Header().Get("Retry-After"))
	}
}

func TestCircuitBreaker_StateTransitionsAndRecovery(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	var mu sync.Mutex
	clock := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	cb := resiliency.NewCircuitBreaker(resiliency.CircuitBreakerConfig{
		Name:              "webhook",
		FailureThreshold:  2,
		ResetTimeout:      5 * time.Second,
		HalfOpenMaxProbes: 1,
		Now:               clock,
		Logger:            obs.NewLogger(io.Discard, slog.LevelInfo),
	})

	downErr := errors.New("connection refused")
	for range 2 {
		if err := cb.Execute(context.Background(), func(context.Context) error { return downErr }); !errors.Is(err, downErr) {
			t.Fatalf("expected downErr, got %v", err)
		}
	}
	if cb.State() != resiliency.StateOpen {
		t.Fatalf("state = %v, want StateOpen", cb.State())
	}

	// Fail fast while Open without invoking fn.
	called := false
	openErr := cb.Execute(context.Background(), func(context.Context) error {
		called = true
		return nil
	})
	if called {
		t.Fatal("open circuit should not execute underlying fn")
	}
	var ce *errcontract.Error
	if !errors.As(openErr, &ce) || ce.Code != "SERVICE_UNAVAILABLE" || !errors.Is(openErr, resiliency.ErrCircuitOpen) {
		t.Fatalf("expected ServiceUnavailable wrapping ErrCircuitOpen, got %v", openErr)
	}

	// After ResetTimeout, half-open probe failure re-opens immediately.
	advance(5 * time.Second)
	if cb.State() != resiliency.StateHalfOpen {
		t.Fatalf("state = %v, want StateHalfOpen", cb.State())
	}
	_ = cb.Execute(context.Background(), func(context.Context) error { return downErr })
	if cb.State() != resiliency.StateOpen {
		t.Fatalf("failed half-open probe must reopen circuit, got %v", cb.State())
	}

	// Next ResetTimeout: half-open probe succeeds -> Closed.
	advance(5 * time.Second)
	if err := cb.Execute(context.Background(), func(context.Context) error { return nil }); err != nil {
		t.Fatalf("healthy half-open probe failed: %v", err)
	}
	if cb.State() != resiliency.StateClosed {
		t.Fatalf("state = %v, want StateClosed", cb.State())
	}
}

func TestLoadShedder_ConcurrencyLimitAndExemptProbes(t *testing.T) {
	shedder := resiliency.NewLoadShedder(resiliency.LoadShedderConfig{
		MaxInflight: 2,
		RetryAfter:  3 * time.Second,
		Logger:      obs.NewLogger(io.Discard, slog.LevelInfo),
	})

	gate := make(chan struct{})
	var entered atomic.Int32
	handler := shedder.HTTPMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			w.WriteHeader(http.StatusOK)
			return
		}
		entered.Add(1)
		<-gate
		w.WriteHeader(http.StatusOK)
	}))

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/work", nil))
			if rec.Code != http.StatusOK {
				t.Errorf("in-budget request status = %d, want 200", rec.Code)
			}
		}()
	}

	for entered.Load() < 2 {
		time.Sleep(5 * time.Millisecond)
	}

	// 3rd concurrent request gets shedded with 503 + Retry-After.
	shedRec := httptest.NewRecorder()
	handler.ServeHTTP(shedRec, httptest.NewRequest(http.MethodGet, "/api/work", nil))
	if shedRec.Code != http.StatusServiceUnavailable || shedRec.Header().Get("Retry-After") != "3" {
		t.Fatalf("shedded response = (code=%d Retry-After=%q), want (503, '3')", shedRec.Code, shedRec.Header().Get("Retry-After"))
	}
	var payload map[string]any
	if err := json.Unmarshal(shedRec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal 503 body: %v", err)
	}
	if payload["code"] != "SERVICE_UNAVAILABLE" || payload["i18n_key"] != "err.resiliency.overloaded" {
		t.Fatalf("unexpected 503 JSON payload: %+v", payload)
	}

	// Exempt /healthz probe must still pass under full load!
	hzRec := httptest.NewRecorder()
	handler.ServeHTTP(hzRec, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if hzRec.Code != http.StatusOK {
		t.Fatalf("exempt /healthz under load status = %d, want 200", hzRec.Code)
	}

	close(gate)
	wg.Wait()

	if shedder.Inflight() != 0 {
		t.Fatalf("inflight counter leaked: got %d, want 0", shedder.Inflight())
	}
}
