package server

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultSlowDuration matches Spike 1's 3-second simulated in-flight request requirement.
	DefaultSlowDuration = 3 * time.Second

	traceIDHeader = "X-Trace-ID"
	versionHeader = "X-Server-Version"
	pidHeader     = "X-Server-PID"
)

type healthResponse struct {
	Status  string `json:"status"`
	PID     int    `json:"pid"`
	Version string `json:"version"`
	OS      string `json:"os"`
}

type slowResponse struct {
	Status    string `json:"status"`
	PID       int    `json:"pid"`
	Version   string `json:"version"`
	ElapsedMs int64  `json:"elapsed_ms"`
}

// NewHandler registers /healthz and /slow on stdlib ServeMux with method constraints.
func NewHandler(version string, slowDuration time.Duration, logger *slog.Logger) http.Handler {
	if slowDuration <= 0 {
		slowDuration = DefaultSlowDuration
	}
	if logger == nil {
		logger = slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}

	pid := os.Getpid()
	pidStr := strconv.Itoa(pid)
	mux := http.NewServeMux()

	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		traceID := resolveTraceID(r.Header.Get(traceIDHeader))
		setCommonHeaders(w, traceID, version, pidStr)

		logger.InfoContext(r.Context(), "healthz request",
			"trace_id", traceID,
			"pid", pid,
			"version", version,
			"method", r.Method,
			"path", r.URL.Path,
			"status", http.StatusOK,
		)

		writeJSON(w, http.StatusOK, healthResponse{
			Status:  "ok",
			PID:     pid,
			Version: version,
			OS:      runtime.GOOS,
		}, logger, traceID)
	})

	mux.HandleFunc("GET /slow", func(w http.ResponseWriter, r *http.Request) {
		traceID := resolveTraceID(r.Header.Get(traceIDHeader))
		setCommonHeaders(w, traceID, version, pidStr)
		start := time.Now()

		timer := time.NewTimer(slowDuration)
		defer timer.Stop()

		select {
		case <-r.Context().Done():
			elapsedMs := time.Since(start).Milliseconds()
			logger.WarnContext(r.Context(), "slow request cancelled by client",
				"trace_id", traceID,
				"pid", pid,
				"version", version,
				"elapsed_ms", elapsedMs,
			)
			w.WriteHeader(499)
			return
		case <-timer.C:
			elapsedMs := time.Since(start).Milliseconds()
			logger.InfoContext(r.Context(), "slow request completed",
				"trace_id", traceID,
				"pid", pid,
				"version", version,
				"elapsed_ms", elapsedMs,
				"status", http.StatusOK,
			)
			writeJSON(w, http.StatusOK, slowResponse{
				Status:    "ok",
				PID:       pid,
				Version:   version,
				ElapsedMs: elapsedMs,
			}, logger, traceID)
		}
	})

	return mux
}

// NewHTTPServer builds an HTTP/1.1 + h2c (ConnectRPC-compatible) server with strict timeouts.
func NewHTTPServer(addr string, handler http.Handler) *http.Server {
	protocols := new(http.Protocols)
	protocols.SetHTTP1(true)
	protocols.SetUnencryptedHTTP2(true)

	return &http.Server{
		Addr:      addr,
		Handler:   handler,
		Protocols: protocols,
		// ReadHeaderTimeout bounds Slowloris header stalls; WriteTimeout exceeds the 3s /slow handler.
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 20,
	}
}

func setCommonHeaders(w http.ResponseWriter, traceID, version, pidStr string) {
	w.Header().Set(traceIDHeader, traceID)
	w.Header().Set(versionHeader, version)
	w.Header().Set(pidHeader, pidStr)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
}

func writeJSON(w http.ResponseWriter, status int, payload any, logger *slog.Logger, traceID string) {
	body, err := json.Marshal(payload)
	if err != nil {
		logger.Error("marshal json response failed", "trace_id", traceID, "error", err.Error())
		http.Error(w, `{"status":"error"}`, http.StatusInternalServerError)
		return
	}
	w.WriteHeader(status)
	if _, err := w.Write(append(body, '\n')); err != nil {
		logger.Warn("write response failed", "trace_id", traceID, "error", err.Error())
	}
}

func resolveTraceID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > 0 && len(trimmed) <= 64 && isSafeTraceID(trimmed) {
		return trimmed
	}
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf[:])
}

func isSafeTraceID(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x21 || c > 0x7e {
			return false
		}
	}
	return true
}
