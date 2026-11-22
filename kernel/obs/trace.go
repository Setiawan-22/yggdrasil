package obs

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const (
	// TraceIDHeader carries the correlation trace ID on HTTP requests and responses.
	TraceIDHeader = "X-Trace-ID"
	// TraceparentHeader carries the W3C Trace Context traceparent header.
	TraceparentHeader = "traceparent"
)

type ctxKey uint8

const (
	ctxKeyTraceID ctxKey = iota + 1
	ctxKeyTenantID
	ctxKeyUserID
)

// WithTraceID returns a child context carrying traceID.
func WithTraceID(ctx context.Context, traceID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ctxKeyTraceID, traceID)
}

// TraceIDFromContext returns the trace ID stored in ctx, or "".
func TraceIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(ctxKeyTraceID).(string)
	return v
}

// WithTenantID returns a child context carrying tenantID.
func WithTenantID(ctx context.Context, tenantID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ctxKeyTenantID, tenantID)
}

// TenantIDFromContext returns the tenant ID stored in ctx, or "".
func TenantIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(ctxKeyTenantID).(string)
	return v
}

// WithUserID returns a child context carrying userID.
func WithUserID(ctx context.Context, userID string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ctxKeyUserID, userID)
}

// UserIDFromContext returns the user ID stored in ctx, or "".
func UserIDFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	v, _ := ctx.Value(ctxKeyUserID).(string)
	return v
}

// IsSafeTraceID reports whether s is 1..64 printable ASCII bytes (0x21..0x7e),
// preventing log/header injection and oversized Postgres GUC payloads.
func IsSafeTraceID(s string) bool {
	if len(s) == 0 || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < 0x21 || s[i] > 0x7e {
			return false
		}
	}
	return true
}

// ResolveTraceID returns rawHeader when safe, else extracts the 32-hex trace ID
// from a valid W3C traceparent (00-<32hex>-<16hex>-<2hex>), else generates a random 32-hex ID.
func ResolveTraceID(rawHeader, traceparent string) string {
	trimmed := strings.TrimSpace(rawHeader)
	if IsSafeTraceID(trimmed) {
		return trimmed
	}
	if parsed, ok := parseTraceparentTraceID(strings.TrimSpace(traceparent)); ok {
		return parsed
	}
	return randomHex(16)
}

// FormatTraceparent formats traceID into a valid W3C traceparent header
// ("00-<32hex>-<16hex>-01"). Non-32-hex safe trace IDs are hashed to 32 hex
// so downstream W3C consumers always receive a spec-compliant header.
func FormatTraceparent(traceID string) string {
	var traceHex string
	candidate := strings.ToLower(strings.TrimSpace(traceID))
	switch {
	case isValidHexID(candidate, 32):
		traceHex = candidate
	case traceID != "":
		sum := sha256.Sum256([]byte(traceID))
		if isAllZeroBytes(sum[:16]) {
			sum[0] = 1
		}
		traceHex = hex.EncodeToString(sum[:16])
	default:
		traceHex = randomHex(16)
	}

	spanHex := randomHex(8)
	return fmt.Sprintf("00-%s-%s-01", traceHex, spanHex)
}

func parseTraceparentTraceID(tp string) (string, bool) {
	// W3C traceparent version 00 has exact length 55: "00-"(3) + 32 + "-"(1) + 16 + "-"(1) + 2.
	if len(tp) != 55 || tp[2] != '-' || tp[35] != '-' || tp[52] != '-' {
		return "", false
	}
	if tp[0:2] != "00" {
		return "", false
	}
	traceID := tp[3:35]
	parentID := tp[36:52]
	flags := tp[53:55]
	if !isValidHexID(traceID, 32) || !isValidHexID(parentID, 16) || !isLowerHex(flags) {
		return "", false
	}
	return traceID, true
}

func isValidHexID(s string, wantLen int) bool {
	if len(s) != wantLen || !isLowerHex(s) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] != '0' {
			return true
		}
	}
	return false
}

func isLowerHex(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		isDigit := c >= '0' && c <= '9'
		isLower := c >= 'a' && c <= 'f'
		if !isDigit && !isLower {
			return false
		}
	}
	return true
}

func isAllZeroBytes(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

func randomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	// Guarantee non-zero W3C trace/span IDs even in degenerate entropy edge cases.
	if isAllZeroBytes(buf) {
		buf[nBytes-1] = 1
	}
	return hex.EncodeToString(buf)
}
