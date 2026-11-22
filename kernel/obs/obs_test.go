package obs_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/obs"
)

func TestIsSafeTraceID(t *testing.T) {
	valid := []string{
		"a",
		"trace-123_ABC.def",
		"!~",
		strings.Repeat("x", 64),
	}
	for _, s := range valid {
		if !obs.IsSafeTraceID(s) {
			t.Errorf("IsSafeTraceID(%q) = false, want true", s)
		}
	}

	invalid := []string{
		"",
		strings.Repeat("x", 65),
		" ",
		"trace id",
		"trace\tid",
		"trace\nid",
		"trace\rid",
		"trace\x00id",
		"trace\x7fid",
		"trace-é",
	}
	for _, s := range invalid {
		if obs.IsSafeTraceID(s) {
			t.Errorf("IsSafeTraceID(%q) = true, want false", s)
		}
	}
}

func TestResolveAndFormatTraceparent(t *testing.T) {
	// 1. Safe X-Trace-ID wins over traceparent.
	tp := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"
	if got := obs.ResolveTraceID("custom-trace-42", tp); got != "custom-trace-42" {
		t.Fatalf("ResolveTraceID(custom, tp) = %q, want %q", got, "custom-trace-42")
	}

	// 2. Unsafe X-Trace-ID falls back to valid W3C traceparent trace-id.
	if got := obs.ResolveTraceID("bad\nheader", tp); got != "4bf92f3577b34da6a3ce929d0e0e4736" {
		t.Fatalf("ResolveTraceID(unsafe, tp) = %q, want 4bf92f3577b34da6a3ce929d0e0e4736", got)
	}

	// 3. Invalid traceparent generates a random 32-hex trace ID.
	invalidTPs := []string{
		"",
		"01-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01",
		"00-00000000000000000000000000000000-00f067aa0ba902b7-01",
		"00-4bf92f3577b34da6a3ce929d0e0e4736-0000000000000000-01",
		"00-4BF92F3577B34DA6A3CE929D0E0E4736-00f067aa0ba902b7-01",
		"00-nothex-00f067aa0ba902b7-01",
	}
	for _, bad := range invalidTPs {
		got := obs.ResolveTraceID("", bad)
		if len(got) != 32 || !obs.IsSafeTraceID(got) {
			t.Fatalf("ResolveTraceID(\"\", %q) = %q, expected 32-hex safe ID", bad, got)
		}
	}

	// 4. FormatTraceparent round-trips 32-hex and hashes custom trace IDs into valid W3C header.
	id32 := "4bf92f3577b34da6a3ce929d0e0e4736"
	formatted := obs.FormatTraceparent(id32)
	if !strings.HasPrefix(formatted, "00-"+id32+"-") || !strings.HasSuffix(formatted, "-01") || len(formatted) != 55 {
		t.Fatalf("FormatTraceparent(%q) = %q", id32, formatted)
	}
	if roundTrip := obs.ResolveTraceID("", formatted); roundTrip != id32 {
		t.Fatalf("round-trip traceparent got %q, want %q", roundTrip, id32)
	}

	formattedCustom := obs.FormatTraceparent("req-abc")
	if len(formattedCustom) != 55 || obs.ResolveTraceID("", formattedCustom) == "" {
		t.Fatalf("FormatTraceparent(custom) produced invalid traceparent %q", formattedCustom)
	}
	formattedEmpty := obs.FormatTraceparent("")
	if len(formattedEmpty) != 55 || obs.ResolveTraceID("", formattedEmpty) == "" {
		t.Fatalf("FormatTraceparent(empty) produced invalid traceparent %q", formattedEmpty)
	}
}

func TestContextHelpers(t *testing.T) {
	var nilCtx context.Context
	if got := obs.TraceIDFromContext(nilCtx); got != "" {
		t.Fatalf("TraceIDFromContext(nil) = %q", got)
	}
	if got := obs.TenantIDFromContext(nilCtx); got != "" {
		t.Fatalf("TenantIDFromContext(nil) = %q", got)
	}
	if got := obs.UserIDFromContext(nilCtx); got != "" {
		t.Fatalf("UserIDFromContext(nil) = %q", got)
	}

	ctx := obs.WithTraceID(nilCtx, "tr-1")
	ctx = obs.WithTenantID(ctx, "ten-1")
	ctx = obs.WithUserID(ctx, "usr-1")

	if obs.TraceIDFromContext(ctx) != "tr-1" || obs.TenantIDFromContext(ctx) != "ten-1" || obs.UserIDFromContext(ctx) != "usr-1" {
		t.Fatalf("context round-trip mismatch: trace=%q tenant=%q user=%q",
			obs.TraceIDFromContext(ctx), obs.TenantIDFromContext(ctx), obs.UserIDFromContext(ctx))
	}
}

func TestNewLogger_ContextFieldsAndRedaction(t *testing.T) {
	var buf bytes.Buffer
	logger := obs.NewLogger(&buf, slog.LevelDebug)

	ctx := obs.WithTraceID(context.Background(), "tr-99")
	ctx = obs.WithTenantID(ctx, "tenant-a")
	ctx = obs.WithUserID(ctx, "user-1")

	logger.InfoContext(ctx, "login attempt",
		"password", "super-secret-pw",
		"password_hash", "$argon2id$secret",
		"refresh_token", "rtok-123",
		"csrf_token_hash", "hash-123",
		"authorization", "Bearer secret",
		"i18n_key", "err.iam.unauthenticated",
		"object_key", "tenants/a/file.pdf",
	)

	var entry map[string]any
	if err := json.Unmarshal(buf.Bytes(), &entry); err != nil {
		t.Fatalf("unmarshal json log: %v (raw=%s)", err, buf.String())
	}

	if entry["trace_id"] != "tr-99" || entry["tenant_id"] != "tenant-a" || entry["user_id"] != "user-1" {
		t.Fatalf("missing context fields in log entry: %+v", entry)
	}
	for _, secretKey := range []string{"password", "password_hash", "refresh_token", "csrf_token_hash", "authorization"} {
		if entry[secretKey] != "[REDACTED]" {
			t.Errorf("expected %s to be [REDACTED], got %v", secretKey, entry[secretKey])
		}
	}
	if entry["i18n_key"] != "err.iam.unauthenticated" || entry["object_key"] != "tenants/a/file.pdf" {
		t.Errorf("non-secret *_key fields should not be redacted: %+v", entry)
	}
}

func TestHealthzAndReadyzHandlers(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	obs.HealthzHandler("v0.1.0").ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("healthz status = %d, want 200", rec.Code)
	}
	var hz map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &hz); err != nil {
		t.Fatalf("unmarshal healthz: %v", err)
	}
	if hz["status"] != "ok" || hz["version"] != "v0.1.0" {
		t.Fatalf("unexpected healthz body: %+v", hz)
	}

	// Readyz OK
	recOK := httptest.NewRecorder()
	obs.ReadyzHandler(func(context.Context) error { return nil }).ServeHTTP(recOK, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recOK.Code != http.StatusOK {
		t.Fatalf("readyz ok status = %d, want 200", recOK.Code)
	}

	// Readyz Failure must return 503 and NOT leak internal error text
	recFail := httptest.NewRecorder()
	obs.ReadyzHandler(func(context.Context) error {
		return errors.New("dial tcp 10.0.0.5:5432: secret password auth failed")
	}).ServeHTTP(recFail, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	if recFail.Code != http.StatusServiceUnavailable {
		t.Fatalf("readyz fail status = %d, want 503", recFail.Code)
	}
	if strings.Contains(recFail.Body.String(), "10.0.0.5") || strings.Contains(recFail.Body.String(), "secret") {
		t.Fatalf("readyz leaked internal error details: %s", recFail.Body.String())
	}
}

func TestMetricsAndTraceMiddleware(t *testing.T) {
	var logBuf bytes.Buffer
	logger := obs.NewLogger(&logBuf, slog.LevelInfo)
	metrics := obs.NewMetrics()

	var capturedTrace, capturedTenant, capturedUser string
	inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedTrace = obs.TraceIDFromContext(r.Context())
		capturedTenant = obs.TenantIDFromContext(r.Context())
		capturedUser = obs.UserIDFromContext(r.Context())
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "created")
	})

	handler := obs.TraceMiddleware(inner, logger, metrics)

	req := httptest.NewRequest(http.MethodPost, "/api/test", nil)
	req.Header.Set("X-Trace-ID", "safe-trace-id-77")
	// Attempt to spoof identity headers; TraceMiddleware must NEVER read them.
	req.Header.Set("X-Tenant-Id", "spoofed-tenant")
	req.Header.Set("X-User-Id", "spoofed-user")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("status = %d, want 201", rec.Code)
	}
	if capturedTrace != "safe-trace-id-77" {
		t.Fatalf("captured trace = %q, want safe-trace-id-77", capturedTrace)
	}
	if capturedTenant != "" || capturedUser != "" {
		t.Fatalf("TraceMiddleware trusted spoofed headers: tenant=%q user=%q", capturedTenant, capturedUser)
	}
	if got := rec.Header().Get(obs.TraceIDHeader); got != "safe-trace-id-77" {
		t.Fatalf("response X-Trace-ID = %q, want safe-trace-id-77", got)
	}
	if tp := rec.Header().Get(obs.TraceparentHeader); len(tp) != 55 {
		t.Fatalf("response traceparent = %q, want valid 55-char W3C traceparent", tp)
	}

	// Concurrent metrics load for -race verification
	var wg sync.WaitGroup
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			metrics.IncRequests(200 + (idx % 3))
			metrics.ObserveDuration(time.Duration(idx+1) * time.Millisecond)
		}(i)
	}
	wg.Wait()

	mRec := httptest.NewRecorder()
	metrics.Handler().ServeHTTP(mRec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if mRec.Code != http.StatusOK {
		t.Fatalf("/metrics status = %d, want 200", mRec.Code)
	}
	body := mRec.Body.String()
	for _, want := range []string{
		`# TYPE ygg_http_requests_total counter`,
		`ygg_http_requests_total{status="201"} 1`,
		`# TYPE ygg_http_request_duration_seconds histogram`,
		`ygg_http_request_duration_seconds_bucket{le="+Inf"} 33`,
		`ygg_http_request_duration_seconds_count 33`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics output missing %q:\n%s", want, body)
		}
	}

	var logEntry map[string]any
	if err := json.Unmarshal(logBuf.Bytes(), &logEntry); err != nil {
		t.Fatalf("unmarshal middleware log: %v", err)
	}
	if logEntry["trace_id"] != "safe-trace-id-77" {
		t.Fatalf("middleware log trace_id = %v", logEntry["trace_id"])
	}
	if _, hasTenant := logEntry["tenant_id"]; hasTenant {
		t.Fatalf("middleware log unexpectedly contains tenant_id from raw header: %+v", logEntry)
	}
	if _, hasUser := logEntry["user_id"]; hasUser {
		t.Fatalf("middleware log unexpectedly contains user_id from raw header: %+v", logEntry)
	}
}
