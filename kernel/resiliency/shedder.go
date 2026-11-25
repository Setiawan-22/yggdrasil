package resiliency

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
)

const defaultShedRetryAfter = 2 * time.Second

// LoadShedderConfig configures concurrent inflight request shedding.
type LoadShedderConfig struct {
	MaxInflight int64
	RetryAfter  time.Duration
	ExemptPaths []string
	Logger      *slog.Logger
}

// LoadShedder rejects excess concurrent requests fast with 503 Service Unavailable
// when inflight concurrency reaches MaxInflight.
type LoadShedder struct {
	maxInflight int64
	retryAfter  time.Duration
	exempt      map[string]struct{}
	logger      *slog.Logger

	inflight atomic.Int64
}

// NewLoadShedder constructs a LoadShedder (defaulting exempt paths to /healthz and /readyz).
func NewLoadShedder(cfg LoadShedderConfig) *LoadShedder {
	retry := cfg.RetryAfter
	if retry <= 0 {
		retry = defaultShedRetryAfter
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	paths := cfg.ExemptPaths
	if len(paths) == 0 {
		paths = []string{"/healthz", "/readyz"}
	}
	exempt := make(map[string]struct{}, len(paths))
	for _, p := range paths {
		if p != "" {
			exempt[p] = struct{}{}
		}
	}

	return &LoadShedder{
		maxInflight: cfg.MaxInflight,
		retryAfter:  retry,
		exempt:      exempt,
		logger:      logger,
	}
}

// Inflight returns the current active request count tracked by this shedder.
func (s *LoadShedder) Inflight() int64 {
	if s == nil {
		return 0
	}
	return s.inflight.Load()
}

// Acquire tries to reserve an inflight slot. When granted, callers must invoke the
// returned release function (safe to call multiple times).
func (s *LoadShedder) Acquire() (release func(), ok bool) {
	if s == nil || s.maxInflight <= 0 {
		return func() {}, true
	}

	for {
		cur := s.inflight.Load()
		if cur >= s.maxInflight {
			return nil, false
		}
		if s.inflight.CompareAndSwap(cur, cur+1) {
			var once sync.Once
			return func() {
				once.Do(func() {
					s.inflight.Add(-1)
				})
			}, true
		}
	}
}

// HTTPMiddleware sheds excess concurrent HTTP requests with HTTP 503 and Retry-After.
func (s *LoadShedder) HTTPMiddleware(next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if s == nil {
			next.ServeHTTP(w, r)
			return
		}
		if _, exempt := s.exempt[r.URL.Path]; exempt {
			next.ServeHTTP(w, r)
			return
		}

		release, ok := s.Acquire()
		if !ok {
			retrySecs := formatRetryAfterSeconds(s.retryAfter)
			w.Header().Set("Retry-After", retrySecs)
			writeResiliencyJSONError(
				w,
				r.Context(),
				http.StatusServiceUnavailable,
				"SERVICE_UNAVAILABLE",
				"err.resiliency.overloaded",
				map[string]string{
					"retry_after":  retrySecs,
					"max_inflight": strconv.FormatInt(s.maxInflight, 10),
				},
				true,
			)
			return
		}
		defer release()
		next.ServeHTTP(w, r)
	})
}

// ConnectInterceptor sheds excess concurrent ConnectRPC requests with SERVICE_UNAVAILABLE.
func (s *LoadShedder) ConnectInterceptor() connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if s == nil {
				return next(ctx, spec, stream)
			}
			release, ok := s.Acquire()
			if !ok {
				retrySecs := formatRetryAfterSeconds(s.retryAfter)
				if callInfo, ok := connect.CallInfoForServerContext(ctx); ok {
					callInfo.ResponseHeader().Set("Retry-After", retrySecs)
				}
				err := errcontract.ServiceUnavailable("err.resiliency.overloaded").WithParams(map[string]string{
					"retry_after": retrySecs,
				})
				return errcontract.ToConnectError(ctx, err, s.logger)
			}
			defer release()
			return next(ctx, spec, stream)
		}
	}
}
