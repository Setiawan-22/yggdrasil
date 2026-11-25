package obs

import (
	"context"
	"io"
	"log/slog"
	"os"
	"strings"
)

const redactedValue = "[REDACTED]"

// NewLogger constructs a structured JSON slog.Logger (defaulting to os.Stdout)
// that enriches every log record with trace_id, tenant_id, and user_id from ctx
// and scrubs common secret/token/password attribute keys.
func NewLogger(w io.Writer, level slog.Level) *slog.Logger {
	if w == nil {
		w = os.Stdout
	}
	base := slog.NewJSONHandler(w, &slog.HandlerOptions{
		Level:       level,
		ReplaceAttr: redactSensitiveAttr,
	})
	return slog.New(&contextHandler{next: base})
}

type contextHandler struct {
	next slog.Handler
}

func (h *contextHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h *contextHandler) Handle(ctx context.Context, r slog.Record) error {
	r2 := r.Clone()
	if traceID := TraceIDFromContext(ctx); traceID != "" && !hasAttr(r2, "trace_id") {
		r2.AddAttrs(slog.String("trace_id", traceID))
	}
	if tenantID := TenantIDFromContext(ctx); tenantID != "" && !hasAttr(r2, "tenant_id") {
		r2.AddAttrs(slog.String("tenant_id", tenantID))
	}
	if userID := UserIDFromContext(ctx); userID != "" && !hasAttr(r2, "user_id") {
		r2.AddAttrs(slog.String("user_id", userID))
	}
	return h.next.Handle(ctx, r2)
}

func (h *contextHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return &contextHandler{next: h.next.WithAttrs(attrs)}
}

func (h *contextHandler) WithGroup(name string) slog.Handler {
	return &contextHandler{next: h.next.WithGroup(name)}
}

func hasAttr(r slog.Record, key string) bool {
	found := false
	r.Attrs(func(a slog.Attr) bool {
		if a.Key == key {
			found = true
			return false
		}
		return true
	})
	return found
}

func redactSensitiveAttr(_ []string, a slog.Attr) slog.Attr {
	if isSensitiveKey(a.Key) {
		return slog.String(a.Key, redactedValue)
	}
	return a
}

func isSensitiveKey(key string) bool {
	k := strings.ToLower(strings.TrimSpace(key))
	if k == "" {
		return false
	}
	switch k {
	case "password", "passwd", "password_hash",
		"secret", "client_secret", "jwt_secret", "hmac_secret",
		"token", "access_token", "refresh_token", "csrf_token", "session_token", "auth_token",
		"token_hash", "refresh_token_hash", "csrf_token_hash", "key_hash",
		"api_key", "apikey", "private_key", "signing_key",
		"ciphertext", "encrypted_dek", "dek_nonce", "plaintext", "master_key",
		"authorization", "cookie", "set_cookie", "set-cookie", "credentials", "credential":
		return true
	}
	return strings.Contains(k, "password") ||
		strings.Contains(k, "secret") ||
		strings.HasSuffix(k, "_token") ||
		strings.HasSuffix(k, "_token_hash")
}
