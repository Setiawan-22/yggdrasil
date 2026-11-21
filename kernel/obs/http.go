package obs

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var defaultDurationBuckets = []float64{
	0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10,
}

// Metrics collects HTTP request counts by status code and request latency histograms
// using lock-free atomics for Prometheus text exposition without external dependencies.
type Metrics struct {
	mu           sync.RWMutex
	statusCounts map[int]*atomic.Uint64

	bucketCounts []atomic.Uint64
	totalCount   atomic.Uint64
	totalNanos   atomic.Uint64
}

// NewMetrics allocates a new Metrics registry.
func NewMetrics() *Metrics {
	return &Metrics{
		statusCounts: make(map[int]*atomic.Uint64),
		bucketCounts: make([]atomic.Uint64, len(defaultDurationBuckets)),
	}
}

// IncRequests increments the counter for the given HTTP status code.
func (m *Metrics) IncRequests(status int) {
	if m == nil {
		return
	}
	m.mu.RLock()
	ctr := m.statusCounts[status]
	m.mu.RUnlock()
	if ctr != nil {
		ctr.Add(1)
		return
	}

	m.mu.Lock()
	ctr = m.statusCounts[status]
	if ctr == nil {
		ctr = new(atomic.Uint64)
		m.statusCounts[status] = ctr
	}
	m.mu.Unlock()
	ctr.Add(1)
}

// ObserveDuration records a request duration sample into the Prometheus histogram.
func (m *Metrics) ObserveDuration(d time.Duration) {
	if m == nil {
		return
	}
	if d < 0 {
		d = 0
	}
	secs := d.Seconds()
	for i, bound := range defaultDurationBuckets {
		if secs <= bound {
			m.bucketCounts[i].Add(1)
		}
	}
	m.totalCount.Add(1)
	m.totalNanos.Add(uint64(d.Nanoseconds()))
}

// Handler returns an http.Handler serving metrics in Prometheus 0.0.4 text format.
func (m *Metrics) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)
		if r.Method == http.MethodHead || m == nil {
			return
		}
		_, _ = io.WriteString(w, m.formatPrometheus())
	})
}

func (m *Metrics) formatPrometheus() string {
	var b strings.Builder

	b.WriteString("# HELP ygg_http_requests_total Total number of HTTP requests processed.\n")
	b.WriteString("# TYPE ygg_http_requests_total counter\n")

	m.mu.RLock()
	statuses := make([]int, 0, len(m.statusCounts))
	counts := make(map[int]uint64, len(m.statusCounts))
	for status, ctr := range m.statusCounts {
		statuses = append(statuses, status)
		counts[status] = ctr.Load()
	}
	m.mu.RUnlock()

	slices.Sort(statuses)
	for _, status := range statuses {
		fmt.Fprintf(&b, "ygg_http_requests_total{status=%q} %d\n", strconv.Itoa(status), counts[status])
	}

	b.WriteString("# HELP ygg_http_request_duration_seconds HTTP request latency in seconds.\n")
	b.WriteString("# TYPE ygg_http_request_duration_seconds histogram\n")
	for i, bound := range defaultDurationBuckets {
		fmt.Fprintf(&b, "ygg_http_request_duration_seconds_bucket{le=%q} %d\n",
			strconv.FormatFloat(bound, 'g', -1, 64),
			m.bucketCounts[i].Load(),
		)
	}
	totalCount := m.totalCount.Load()
	totalSecs := float64(m.totalNanos.Load()) / float64(time.Second)
	fmt.Fprintf(&b, "ygg_http_request_duration_seconds_bucket{le=\"+Inf\"} %d\n", totalCount)
	fmt.Fprintf(&b, "ygg_http_request_duration_seconds_sum %s\n", strconv.FormatFloat(totalSecs, 'g', -1, 64))
	fmt.Fprintf(&b, "ygg_http_request_duration_seconds_count %d\n", totalCount)

	return b.String()
}

// HealthzHandler returns a liveness probe handler reporting status, version, pid, and os.
func HealthzHandler(version string) http.Handler {
	pid := os.Getpid()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeProbeJSON(w, http.StatusOK, map[string]any{
			"status":  "ok",
			"version": version,
			"pid":     pid,
			"os":      runtime.GOOS,
		})
	})
}

// ReadyzHandler returns a readiness probe handler executing check with a bounded timeout.
// Internal error details are never written to the HTTP response.
func ReadyzHandler(check func(context.Context) error) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if check != nil {
			ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
			defer cancel()
			if err := check(ctx); err != nil {
				writeProbeJSON(w, http.StatusServiceUnavailable, map[string]any{
					"status": "not_ready",
				})
				return
			}
		}
		writeProbeJSON(w, http.StatusOK, map[string]any{
			"status": "ready",
		})
	})
}

func writeProbeJSON(w http.ResponseWriter, status int, payload map[string]any) {
	body, err := json.Marshal(payload)
	if err != nil {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, "{\"status\":\"error\"}\n")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}

// TraceMiddleware extracts or generates a safe trace_id (never trusting X-Tenant-Id
// or X-User-Id headers), attaches trace_id and W3C traceparent headers to responses,
// and records request logs and metrics.
func TraceMiddleware(next http.Handler, logger *slog.Logger, metrics *Metrics) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	if logger == nil {
		logger = NewLogger(nil, slog.LevelInfo)
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		traceID := ResolveTraceID(r.Header.Get(TraceIDHeader), r.Header.Get(TraceparentHeader))
		ctx := WithTraceID(r.Context(), traceID)

		w.Header().Set(TraceIDHeader, traceID)
		w.Header().Set(TraceparentHeader, FormatTraceparent(traceID))

		rw := &statusResponseWriter{ResponseWriter: w, status: http.StatusOK}
		start := time.Now()
		next.ServeHTTP(rw, r.WithContext(ctx))
		elapsed := time.Since(start)

		if metrics != nil {
			metrics.IncRequests(rw.status)
			metrics.ObserveDuration(elapsed)
		}

		logger.InfoContext(ctx, "http request",
			"method", r.Method,
			"path", r.URL.Path,
			"status", rw.status,
			"duration_ms", elapsed.Milliseconds(),
		)
	})
}

type statusResponseWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (w *statusResponseWriter) WriteHeader(code int) {
	if !w.wroteHeader {
		w.status = code
		w.wroteHeader = true
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusResponseWriter) Write(p []byte) (int, error) {
	if !w.wroteHeader {
		w.wroteHeader = true
	}
	return w.ResponseWriter.Write(p)
}

// Unwrap exposes the underlying ResponseWriter for http.ResponseController (e.g., streaming deadlines).
func (w *statusResponseWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}
