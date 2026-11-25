// Package resiliency provides multi-tenant token-bucket rate limiting,
// stateful circuit breaking, and inflight load shedding with errcontract responses.
package resiliency

import (
	"context"
	"encoding/json"
	"log/slog"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/google/uuid"
	"google.golang.org/protobuf/encoding/protojson"
)

const (
	defaultBucketTTL  = 15 * time.Minute
	defaultMaxBuckets = 50000
	pruneCheckEvery   = 256
)

// ScopeLimits configures token bucket throughput and burst for one rate-limit scope.
// Setting RequestsPerSecond <= 0 or Burst <= 0 disables enforcement for that scope.
type ScopeLimits struct {
	RequestsPerSecond float64
	Burst             int
}

// Limits defines the per-request rate limits applied to IP, tenant, and user scopes.
type Limits struct {
	IP     ScopeLimits
	Tenant ScopeLimits
	User   ScopeLimits
}

// Decision describes the result of evaluating a request against all configured scopes.
type Decision struct {
	Allowed    bool
	Scope      string
	RetryAfter time.Duration
}

// RateLimiterConfig configures a multi-scope RateLimiter.
type RateLimiterConfig struct {
	Limits            Limits
	LimitResolver     func(ctx context.Context, tenantID uuid.UUID) Limits
	TrustProxyHeaders bool
	BucketTTL         time.Duration
	MaxBuckets        int
	Now               func() time.Time
}

type tokenBucket struct {
	tokens   float64
	lastFill time.Time
	lastSeen time.Time
}

// RateLimiter enforces in-memory per-IP, per-tenant, and per-user token buckets.
type RateLimiter struct {
	limits            Limits
	resolver          func(ctx context.Context, tenantID uuid.UUID) Limits
	trustProxyHeaders bool
	bucketTTL         time.Duration
	maxBuckets        int
	nowFn             func() time.Time

	mu      sync.Mutex
	buckets map[string]*tokenBucket
	ops     uint64
}

// NewRateLimiter constructs a validated RateLimiter.
func NewRateLimiter(cfg RateLimiterConfig) *RateLimiter {
	ttl := cfg.BucketTTL
	if ttl <= 0 {
		ttl = defaultBucketTTL
	}
	maxB := cfg.MaxBuckets
	if maxB <= 0 {
		maxB = defaultMaxBuckets
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &RateLimiter{
		limits:            cfg.Limits,
		resolver:          cfg.LimitResolver,
		trustProxyHeaders: cfg.TrustProxyHeaders,
		bucketTTL:         ttl,
		maxBuckets:        maxB,
		nowFn:             nowFn,
		buckets:           make(map[string]*tokenBucket),
	}
}

// Allow evaluates the request against IP, Tenant, and User rate limits atomically.
func (rl *RateLimiter) Allow(ctx context.Context, clientIP string, tenantID, userID uuid.UUID) Decision {
	if rl == nil {
		return Decision{Allowed: true}
	}

	effective := rl.limits
	if rl.resolver != nil {
		effective = rl.resolver(ctx, tenantID)
	}

	type checkItem struct {
		scope string
		key   string
		lim   ScopeLimits
	}

	var checks []checkItem
	if cleanIP := normalizeIP(clientIP); cleanIP != "" && effective.IP.RequestsPerSecond > 0 && effective.IP.Burst > 0 {
		checks = append(checks, checkItem{scope: "ip", key: "ip:" + cleanIP, lim: effective.IP})
	}
	if tenantID != uuid.Nil && effective.Tenant.RequestsPerSecond > 0 && effective.Tenant.Burst > 0 {
		checks = append(checks, checkItem{scope: "tenant", key: "tenant:" + tenantID.String(), lim: effective.Tenant})
	}
	if userID != uuid.Nil && effective.User.RequestsPerSecond > 0 && effective.User.Burst > 0 {
		userKey := "user:" + userID.String()
		if tenantID != uuid.Nil {
			userKey = "user:" + tenantID.String() + ":" + userID.String()
		}
		checks = append(checks, checkItem{scope: "user", key: userKey, lim: effective.User})
	}
	if len(checks) == 0 {
		return Decision{Allowed: true}
	}

	now := rl.nowFn()
	rl.mu.Lock()
	defer rl.mu.Unlock()

	rl.ops++
	if rl.ops%pruneCheckEvery == 0 || len(rl.buckets) > rl.maxBuckets {
		rl.pruneLocked(now)
	}

	// Check every configured bucket before consuming tokens so a rejection in a later
	// scope does not drain earlier scopes unfairly.
	for _, c := range checks {
		b := rl.getOrCreateLocked(c.key, c.lim, now)
		if b.tokens < 1.0 {
			waitSecs := (1.0 - b.tokens) / c.lim.RequestsPerSecond
			retryAfter := time.Duration(math.Ceil(waitSecs * float64(time.Second)))
			if retryAfter < time.Second {
				retryAfter = time.Second
			}
			return Decision{
				Allowed:    false,
				Scope:      c.scope,
				RetryAfter: retryAfter,
			}
		}
	}

	for _, c := range checks {
		b := rl.getOrCreateLocked(c.key, c.lim, now)
		b.tokens -= 1.0
		b.lastSeen = now
	}
	return Decision{Allowed: true}
}

func (rl *RateLimiter) getOrCreateLocked(key string, lim ScopeLimits, now time.Time) *tokenBucket {
	b, ok := rl.buckets[key]
	if !ok {
		if len(rl.buckets) >= rl.maxBuckets {
			rl.pruneLocked(now)
		}
		if len(rl.buckets) >= rl.maxBuckets {
			// Evict one entry when completely full so bucket map remains bounded.
			for evictKey := range rl.buckets {
				delete(rl.buckets, evictKey)
				break
			}
		}
		b = &tokenBucket{
			tokens:   float64(lim.Burst),
			lastFill: now,
			lastSeen: now,
		}
		rl.buckets[key] = b
		return b
	}

	elapsed := now.Sub(b.lastFill).Seconds()
	if elapsed > 0 {
		b.tokens = min(float64(lim.Burst), b.tokens+elapsed*lim.RequestsPerSecond)
		b.lastFill = now
	}
	b.lastSeen = now
	return b
}

func (rl *RateLimiter) pruneLocked(now time.Time) {
	cutoff := now.Add(-rl.bucketTTL)
	for k, b := range rl.buckets {
		if b.lastSeen.Before(cutoff) {
			delete(rl.buckets, k)
		}
	}
}

// RateLimitInterceptor enforces limiter on ConnectRPC endpoints and emits
// standardized RESOURCE_EXHAUSTED (err.resiliency.rate_limited) errors with Retry-After.
func RateLimitInterceptor(limiter *RateLimiter, logger *slog.Logger) connect.ServerInterceptor {
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if limiter == nil {
				return next(ctx, spec, stream)
			}

			p := iam.PrincipalFromContext(ctx)
			clientIP := extractConnectClientIP(ctx, limiter.trustProxyHeaders)
			decision := limiter.Allow(ctx, clientIP, p.TenantID, p.UserID)
			if !decision.Allowed {
				retrySecs := formatRetryAfterSeconds(decision.RetryAfter)
				if callInfo, ok := connect.CallInfoForServerContext(ctx); ok {
					callInfo.ResponseHeader().Set("Retry-After", retrySecs)
				}
				err := errcontract.RateLimited("err.resiliency.rate_limited").WithParams(map[string]string{
					"scope":       decision.Scope,
					"retry_after": retrySecs,
				})
				return errcontract.ToConnectError(ctx, err, logger)
			}

			return next(ctx, spec, stream)
		}
	}
}

// RateLimitHTTPMiddleware enforces limiter on net/http routes (such as SSE or REST endpoints)
// returning HTTP 429 Too Many Requests with Retry-After and ErrorDetail JSON payload.
func RateLimitHTTPMiddleware(limiter *RateLimiter, logger *slog.Logger, next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if limiter == nil {
			next.ServeHTTP(w, r)
			return
		}
		ctx := r.Context()
		p := iam.PrincipalFromContext(ctx)
		clientIP := extractHTTPClientIP(r, limiter.trustProxyHeaders)
		decision := limiter.Allow(ctx, clientIP, p.TenantID, p.UserID)
		if !decision.Allowed {
			retrySecs := formatRetryAfterSeconds(decision.RetryAfter)
			w.Header().Set("Retry-After", retrySecs)
			writeResiliencyJSONError(
				w,
				ctx,
				http.StatusTooManyRequests,
				"RATE_LIMITED",
				"err.resiliency.rate_limited",
				map[string]string{
					"scope":       decision.Scope,
					"retry_after": retrySecs,
				},
				true,
			)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func extractConnectClientIP(ctx context.Context, trustProxy bool) string {
	if callInfo, ok := connect.CallInfoForServerContext(ctx); ok {
		if trustProxy {
			if forwarded := firstForwardedIP(callInfo.RequestHeader().Get("X-Forwarded-For")); forwarded != "" {
				return forwarded
			}
			if realIP := normalizeIP(callInfo.RequestHeader().Get("X-Real-IP")); realIP != "" {
				return realIP
			}
		}
		if peer := callInfo.PeerAddr; peer != "" {
			return normalizeIP(peer)
		}
	}
	return ""
}

func extractHTTPClientIP(r *http.Request, trustProxy bool) string {
	if r == nil {
		return ""
	}
	if trustProxy {
		if forwarded := firstForwardedIP(r.Header.Get("X-Forwarded-For")); forwarded != "" {
			return forwarded
		}
		if realIP := normalizeIP(r.Header.Get("X-Real-IP")); realIP != "" {
			return realIP
		}
	}
	return normalizeIP(r.RemoteAddr)
}

func firstForwardedIP(header string) string {
	first, _, _ := strings.Cut(header, ",")
	return normalizeIP(first)
}

func normalizeIP(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if host, _, err := net.SplitHostPort(trimmed); err == nil {
		trimmed = host
	}
	if parsed := net.ParseIP(trimmed); parsed != nil {
		return parsed.String()
	}
	return ""
}

func formatRetryAfterSeconds(d time.Duration) string {
	secs := int(math.Ceil(d.Seconds()))
	if secs < 1 {
		secs = 1
	}
	return strconv.Itoa(secs)
}

func writeResiliencyJSONError(
	w http.ResponseWriter,
	ctx context.Context,
	httpStatus int,
	code string,
	i18nKey string,
	params map[string]string,
	retryable bool,
) {
	detail := &errv1.ErrorDetail{
		Code:      code,
		I18NKey:   i18nKey,
		Params:    params,
		TraceId:   obs.TraceIDFromContext(ctx),
		Retryable: retryable,
	}
	raw, err := protojson.MarshalOptions{UseProtoNames: true}.Marshal(detail)
	if err != nil {
		raw, _ = json.Marshal(map[string]any{
			"code":      code,
			"i18n_key":  i18nKey,
			"trace_id":  obs.TraceIDFromContext(ctx),
			"retryable": retryable,
		})
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(httpStatus)
	_, _ = w.Write(append(raw, '\n'))
}
