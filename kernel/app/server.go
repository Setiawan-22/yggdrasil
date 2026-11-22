package app

import (
	"log/slog"
	"net/http"
	"strings"
	"time"
)

const (
	DefaultReadHeaderTimeout = 5 * time.Second
	DefaultReadTimeout       = 10 * time.Second
	DefaultWriteTimeout      = 15 * time.Second
	DefaultIdleTimeout       = 60 * time.Second
	DefaultMaxHeaderBytes    = 1 << 20
	defaultDrain             = 15 * time.Second
)

// RunConfig configures process startup, handover, and graceful shutdown.
type RunConfig struct {
	Addr         string
	PIDFile      string
	Version      string
	DrainTimeout time.Duration
	Logger       *slog.Logger
	Handler      http.Handler
	App          *App
}

// NewHTTPServer builds an HTTP/1.1 + h2c ConnectRPC-compatible server with strict
// Slowloris and resource exhaustion bounds.
func NewHTTPServer(addr string, handler http.Handler) *http.Server {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)

	return &http.Server{
		Addr:              addr,
		Handler:           handler,
		Protocols:         protocols,
		ReadHeaderTimeout: DefaultReadHeaderTimeout,
		ReadTimeout:       DefaultReadTimeout,
		WriteTimeout:      DefaultWriteTimeout,
		IdleTimeout:       DefaultIdleTimeout,
		MaxHeaderBytes:    DefaultMaxHeaderBytes,
	}
}

// CORSMiddleware enforces a strict exact-match Origin allowlist.
// Access-Control-Allow-* headers are emitted ONLY when Origin exactly matches
// an entry in allowedOrigins; wildcard "*" is rejected.
func CORSMiddleware(allowedOrigins []string, next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}

	allowlist := make(map[string]struct{}, len(allowedOrigins))
	for _, raw := range allowedOrigins {
		origin := strings.TrimSpace(raw)
		if origin == "" || origin == "*" {
			continue
		}
		allowlist[origin] = struct{}{}
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin == "" {
			next.ServeHTTP(w, r)
			return
		}

		if _, allowed := allowlist[origin]; !allowed {
			if r.Method == http.MethodOptions {
				w.WriteHeader(http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
			return
		}

		h := w.Header()
		h.Set("Access-Control-Allow-Origin", origin)
		h.Add("Vary", "Origin")
		h.Set("Access-Control-Allow-Credentials", "true")
		h.Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		h.Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Connect-Protocol-Version, Connect-Timeout-Ms, X-Trace-ID, X-CSRF-Token, X-Ygg-Client-Version, If-None-Match")
		h.Set("Access-Control-Expose-Headers", "X-Trace-ID, traceparent, Connect-Protocol-Version, Connect-Error-Code, Connect-Timeout-Ms, ETag")
		h.Set("Access-Control-Max-Age", "7200")

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}

		next.ServeHTTP(w, r)
	})
}
