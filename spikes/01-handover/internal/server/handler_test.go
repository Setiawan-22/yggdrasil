package server

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strconv"
	"testing"
	"time"
)

func discardLogger() *slog.Logger {
	return slog.New(slog.NewJSONHandler(io.Discard, nil))
}

func TestHealthzEndpoint(t *testing.T) {
	h := NewHandler("v1.2.3-test", 50*time.Millisecond, discardLogger())

	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req.Header.Set("X-Trace-ID", "trace-abc-123")
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}
	if got := rec.Header().Get("X-Server-Version"); got != "v1.2.3-test" {
		t.Fatalf("expected X-Server-Version v1.2.3-test, got %q", got)
	}
	if got := rec.Header().Get("X-Server-PID"); got != strconv.Itoa(os.Getpid()) {
		t.Fatalf("expected X-Server-PID %d, got %q", os.Getpid(), got)
	}
	if got := rec.Header().Get("X-Trace-ID"); got != "trace-abc-123" {
		t.Fatalf("expected propagated X-Trace-ID trace-abc-123, got %q", got)
	}

	var resp healthResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal response: %v", err)
	}
	if resp.Status != "ok" || resp.PID != os.Getpid() || resp.Version != "v1.2.3-test" || resp.OS != runtime.GOOS {
		t.Fatalf("unexpected healthz payload: %+v", resp)
	}
}

func TestHealthzGeneratesAndSanitizesTraceID(t *testing.T) {
	h := NewHandler("v1.0.0", 50*time.Millisecond, discardLogger())

	req1 := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if got := rec1.Header().Get("X-Trace-ID"); len(got) != 32 {
		t.Fatalf("expected 32-char generated hex trace id, got %q", got)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	req2.Header.Set("X-Trace-ID", "bad\r\nheader")
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if got := rec2.Header().Get("X-Trace-ID"); got == "bad\r\nheader" || len(got) != 32 {
		t.Fatalf("expected invalid trace id to be replaced, got %q", got)
	}
}

func TestSlowEndpointCompletes(t *testing.T) {
	h := NewHandler("v1.0.0", 60*time.Millisecond, discardLogger())

	req := httptest.NewRequest(http.MethodGet, "/slow", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected status 200, got %d", rec.Code)
	}
	var resp slowResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal slow response: %v", err)
	}
	if resp.Status != "ok" || resp.PID != os.Getpid() || resp.Version != "v1.0.0" || resp.ElapsedMs < 50 {
		t.Fatalf("unexpected slow payload: %+v", resp)
	}
}

func TestSlowEndpointCancelsEarlyOnClientDisconnect(t *testing.T) {
	// Zero duration exercises the default 3s wait; cancellation should return immediately.
	h := NewHandler("v1.0.0", 0, discardLogger())

	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()

	start := time.Now()
	req := httptest.NewRequest(http.MethodGet, "/slow", nil).WithContext(ctx)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if elapsed := time.Since(start); elapsed >= 500*time.Millisecond {
		t.Fatalf("expected early cancellation well before 3s, took %v", elapsed)
	}
	if rec.Code != 499 {
		t.Fatalf("expected status 499 on cancelled request, got %d", rec.Code)
	}
}

func TestMethodAndRouteRejections(t *testing.T) {
	h := NewHandler("v1.0.0", 50*time.Millisecond, discardLogger())

	for _, tc := range []struct {
		method string
		path   string
		want   int
	}{
		{http.MethodPost, "/healthz", http.StatusMethodNotAllowed},
		{http.MethodPost, "/slow", http.StatusMethodNotAllowed},
		{http.MethodGet, "/unknown", http.StatusNotFound},
	} {
		req := httptest.NewRequest(tc.method, tc.path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.want {
			t.Fatalf("%s %s: expected %d, got %d", tc.method, tc.path, tc.want, rec.Code)
		}
	}
}

func TestNewHTTPServerTimeoutsAndProtocols(t *testing.T) {
	srv := NewHTTPServer("127.0.0.1:0", NewHandler("v1.0.0", DefaultSlowDuration, discardLogger()))

	if srv.ReadHeaderTimeout != 5*time.Second {
		t.Fatalf("ReadHeaderTimeout = %v, want 5s", srv.ReadHeaderTimeout)
	}
	if srv.ReadTimeout != 10*time.Second {
		t.Fatalf("ReadTimeout = %v, want 10s", srv.ReadTimeout)
	}
	if srv.WriteTimeout != 15*time.Second || srv.WriteTimeout <= DefaultSlowDuration {
		t.Fatalf("WriteTimeout = %v, must be 15s and > DefaultSlowDuration", srv.WriteTimeout)
	}
	if srv.IdleTimeout != 60*time.Second {
		t.Fatalf("IdleTimeout = %v, want 60s", srv.IdleTimeout)
	}
	if srv.MaxHeaderBytes != 1<<20 {
		t.Fatalf("MaxHeaderBytes = %d, want 1<<20", srv.MaxHeaderBytes)
	}
	if srv.Protocols == nil || !srv.Protocols.HTTP1() || !srv.Protocols.UnencryptedHTTP2() {
		t.Fatalf("expected HTTP1 and UnencryptedHTTP2 (h2c) enabled, got %v", srv.Protocols)
	}
}

func TestGracefulShutdownDrainsInFlightSlowAndSupportsH2C(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()

	srv := NewHTTPServer(ln.Addr().String(), NewHandler("v1.0.0", 200*time.Millisecond, discardLogger()))
	serveErr := make(chan error, 1)
	go func() {
		serveErr <- srv.Serve(ln)
	}()

	baseURL := "http://" + ln.Addr().String()

	// Verify h2c (unencrypted HTTP/2) transport compatibility used by ConnectRPC.
	h2cProto := new(http.Protocols)
	h2cProto.SetUnencryptedHTTP2(true)
	h2cClient := &http.Client{
		Transport: &http.Transport{Protocols: h2cProto},
		Timeout:   5 * time.Second,
	}
	h2cResp, err := h2cClient.Get(baseURL + "/healthz")
	if err != nil {
		t.Fatalf("h2c healthz request failed: %v", err)
	}
	h2cResp.Body.Close()
	if h2cResp.StatusCode != http.StatusOK || h2cResp.ProtoMajor != 2 {
		t.Fatalf("expected HTTP/2 200 response over h2c, got proto=%s status=%d", h2cResp.Proto, h2cResp.StatusCode)
	}

	// Start in-flight /slow request over HTTP/1.1, then trigger srv.Shutdown during execution.
	slowResCh := make(chan int, 1)
	slowErrCh := make(chan error, 1)
	go func() {
		resp, reqErr := http.Get(baseURL + "/slow")
		if reqErr != nil {
			slowErrCh <- reqErr
			return
		}
		defer resp.Body.Close()
		slowResCh <- resp.StatusCode
	}()

	time.Sleep(50 * time.Millisecond)

	drainCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := srv.Shutdown(drainCtx); err != nil {
		t.Fatalf("srv.Shutdown failed: %v", err)
	}

	select {
	case reqErr := <-slowErrCh:
		t.Fatalf("in-flight /slow failed during shutdown: %v", reqErr)
	case code := <-slowResCh:
		if code != http.StatusOK {
			t.Fatalf("in-flight /slow status = %d, want 200", code)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for in-flight /slow")
	}

	if err := <-serveErr; err != http.ErrServerClosed {
		t.Fatalf("expected http.ErrServerClosed, got %v", err)
	}
}
