package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/resiliency"
)

const (
	defaultWebhookTimeout   = 5 * time.Second
	maxWebhookResponseBytes = 4096
)

// WebhookConfig configures HTTP webhook delivery and resiliency.
type WebhookConfig struct {
	HTTPClient    *http.Client
	Timeout       time.Duration
	SigningSecret []byte
	Breaker       *resiliency.CircuitBreaker
	Logger        *slog.Logger
}

// WebhookNotifier delivers Webhook notifications over HTTP POST protected by
// kernel/resiliency.CircuitBreaker and optional HMAC-SHA256 request signing.
type WebhookNotifier struct {
	client        *http.Client
	signingSecret []byte
	breaker       *resiliency.CircuitBreaker
	logger        *slog.Logger
}

var _ Notifier = (*WebhookNotifier)(nil)

// NewWebhookNotifier constructs a WebhookNotifier with strict timeouts and CircuitBreaker protection.
func NewWebhookNotifier(cfg WebhookConfig) *WebhookNotifier {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultWebhookTimeout
	}
	client := cfg.HTTPClient
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	breaker := cfg.Breaker
	if breaker == nil {
		breaker = resiliency.NewCircuitBreaker(resiliency.CircuitBreakerConfig{
			Name:   "notify.webhook",
			Logger: logger,
		})
	}
	return &WebhookNotifier{
		client:        client,
		signingSecret: slices.Clone(cfg.SigningSecret),
		breaker:       breaker,
		logger:        logger,
	}
}

// Channel implements Notifier.
func (w *WebhookNotifier) Channel() Channel {
	return ChannelWebhook
}

// Send executes an HTTP POST to msg.RecipientAddress protected by CircuitBreaker.
func (w *WebhookNotifier) Send(ctx context.Context, msg Message) error {
	if w == nil {
		return errors.New("notify: webhook notifier is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	rawURL := strings.TrimSpace(msg.RecipientAddress)
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Host == "" || (parsed.Scheme != "https" && parsed.Scheme != "http") {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "recipient_address",
			Code:    "INVALID_URL",
			I18NKey: "err.validation.invalid_url",
		})
	}

	payloadJSON := msg.Payload
	if len(payloadJSON) == 0 {
		payloadJSON = json.RawMessage("{}")
	}
	envelope, err := json.Marshal(struct {
		NotificationID string          `json:"notification_id"`
		TenantID       string          `json:"tenant_id"`
		TemplateKey    string          `json:"template_key,omitempty"`
		Title          string          `json:"title"`
		Body           string          `json:"body"`
		Payload        json.RawMessage `json:"payload"`
		TraceID        string          `json:"trace_id,omitempty"`
		SentAt         string          `json:"sent_at"`
	}{
		NotificationID: msg.NotificationID.String(),
		TenantID:       msg.TenantID.String(),
		TemplateKey:    msg.TemplateKey,
		Title:          msg.Title,
		Body:           msg.Body,
		Payload:        payloadJSON,
		TraceID:        msg.TraceID,
		SentAt:         time.Now().UTC().Format(time.RFC3339Nano),
	})
	if err != nil {
		return fmt.Errorf("notify: marshal webhook payload: %w", err)
	}

	return w.breaker.Execute(ctx, func(callCtx context.Context) error {
		req, err := http.NewRequestWithContext(callCtx, http.MethodPost, rawURL, bytes.NewReader(envelope))
		if err != nil {
			return fmt.Errorf("notify: build webhook request: %w", err)
		}
		req.Header.Set("Content-Type", "application/json; charset=utf-8")
		req.Header.Set("User-Agent", "Yggdrasil-Notify/0.2")
		if msg.TraceID != "" {
			req.Header.Set(obs.TraceIDHeader, msg.TraceID)
		}
		if len(w.signingSecret) > 0 {
			mac := hmac.New(sha256.New, w.signingSecret)
			mac.Write(envelope)
			req.Header.Set("X-Ygg-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		}

		resp, err := w.client.Do(req)
		if err != nil {
			return fmt.Errorf("notify: webhook POST failed: %w", err)
		}
		defer resp.Body.Close()
		_, _ = io.CopyN(io.Discard, resp.Body, maxWebhookResponseBytes)

		if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
			return fmt.Errorf("notify: webhook endpoint returned status %d", resp.StatusCode)
		}
		return nil
	})
}
