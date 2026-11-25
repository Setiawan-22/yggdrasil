package notify

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/mail"
	"net/smtp"
	"strconv"
	"strings"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/resiliency"
)

const (
	defaultSMTPHost    = "127.0.0.1"
	defaultSMTPPort    = 1025
	defaultSMTPTimeout = 10 * time.Second
)

// EmailConfig configures the SMTP/Mailpit Notifier implementation.
type EmailConfig struct {
	Host           string
	Port           int
	Username       string
	Password       string
	From           string
	StartTLS       bool
	Timeout        time.Duration
	Breaker        *resiliency.CircuitBreaker
	DisableBreaker bool
	Logger         *slog.Logger
}

// EmailNotifier delivers Email notifications via SMTP with CRLF header sanitization,
// strict timeouts, and optional CircuitBreaker protection.
type EmailNotifier struct {
	addr     string
	host     string
	username string
	password string
	fromAddr string
	startTLS bool
	timeout  time.Duration
	breaker  *resiliency.CircuitBreaker
	logger   *slog.Logger
}

var _ Notifier = (*EmailNotifier)(nil)

// NewEmailNotifier validates cfg and constructs an EmailNotifier.
func NewEmailNotifier(cfg EmailConfig) (*EmailNotifier, error) {
	host := strings.TrimSpace(cfg.Host)
	if host == "" {
		host = defaultSMTPHost
	}
	port := cfg.Port
	if port <= 0 {
		port = defaultSMTPPort
	}
	fromRaw := strings.TrimSpace(cfg.From)
	if fromRaw == "" {
		fromRaw = "no-reply@yggdrasil.local"
	}
	if hasHeaderBreak(fromRaw) {
		return nil, errors.New("notify: invalid From address")
	}
	parsedFrom, err := mail.ParseAddress(fromRaw)
	if err != nil {
		return nil, fmt.Errorf("notify: invalid From address: %w", err)
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultSMTPTimeout
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	breaker := cfg.Breaker
	if breaker == nil && !cfg.DisableBreaker {
		breaker = resiliency.NewCircuitBreaker(resiliency.CircuitBreakerConfig{
			Name:   "notify.smtp",
			Logger: logger,
		})
	}

	return &EmailNotifier{
		addr:     net.JoinHostPort(host, strconv.Itoa(port)),
		host:     host,
		username: cfg.Username,
		password: cfg.Password,
		fromAddr: parsedFrom.Address,
		startTLS: cfg.StartTLS,
		timeout:  timeout,
		breaker:  breaker,
		logger:   logger,
	}, nil
}

// Channel implements Notifier.
func (e *EmailNotifier) Channel() Channel {
	return ChannelEmail
}

// Send delivers an email notification over SMTP protected by the configured CircuitBreaker.
func (e *EmailNotifier) Send(ctx context.Context, msg Message) error {
	if e == nil {
		return errors.New("notify: email notifier is nil")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	toRaw := strings.TrimSpace(msg.RecipientAddress)
	if toRaw == "" || hasHeaderBreak(toRaw) {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "recipient_address",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.validation.email",
		})
	}
	parsedTo, err := mail.ParseAddress(toRaw)
	if err != nil {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "recipient_address",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.validation.email",
		}).WithCause(err)
	}

	subject := sanitizeHeaderValue(msg.Title)
	if subject == "" {
		subject = "Yggdrasil Notification"
	}
	rawEmail := buildRFC5322Message(e.fromAddr, parsedTo.Address, subject, msg.Body, msg.TraceID)

	deliverFn := func(callCtx context.Context) error {
		return e.sendSMTP(callCtx, parsedTo.Address, rawEmail)
	}
	if e.breaker != nil {
		return e.breaker.Execute(ctx, deliverFn)
	}
	return deliverFn(ctx)
}

func (e *EmailNotifier) sendSMTP(ctx context.Context, rcpt string, rawMsg []byte) error {
	dialCtx, cancel := context.WithTimeout(ctx, e.timeout)
	defer cancel()

	var dialer net.Dialer
	conn, err := dialer.DialContext(dialCtx, "tcp", e.addr)
	if err != nil {
		return fmt.Errorf("notify: smtp dial %s: %w", e.addr, err)
	}
	defer conn.Close()

	if deadline, ok := dialCtx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}

	client, err := smtp.NewClient(conn, e.host)
	if err != nil {
		return fmt.Errorf("notify: smtp handshake: %w", err)
	}
	defer func() { _ = client.Close() }()

	if e.startTLS {
		if ok, _ := client.Extension("STARTTLS"); ok {
			if err := client.StartTLS(&tls.Config{ServerName: e.host, MinVersion: tls.VersionTLS12}); err != nil {
				return fmt.Errorf("notify: smtp starttls: %w", err)
			}
		}
	}
	if e.username != "" {
		if ok, _ := client.Extension("AUTH"); ok {
			auth := smtp.PlainAuth("", e.username, e.password, e.host)
			if err := client.Auth(auth); err != nil {
				return fmt.Errorf("notify: smtp auth: %w", err)
			}
		}
	}

	if err := client.Mail(e.fromAddr); err != nil {
		return fmt.Errorf("notify: smtp MAIL FROM: %w", err)
	}
	if err := client.Rcpt(rcpt); err != nil {
		return fmt.Errorf("notify: smtp RCPT TO: %w", err)
	}
	wc, err := client.Data()
	if err != nil {
		return fmt.Errorf("notify: smtp DATA: %w", err)
	}
	if _, err := wc.Write(rawMsg); err != nil {
		_ = wc.Close()
		return fmt.Errorf("notify: smtp write body: %w", err)
	}
	if err := wc.Close(); err != nil {
		return fmt.Errorf("notify: smtp close body: %w", err)
	}
	if err := client.Quit(); err != nil {
		return fmt.Errorf("notify: smtp QUIT: %w", err)
	}
	return nil
}

func hasHeaderBreak(s string) bool {
	return strings.ContainsAny(s, "\r\n")
}

func sanitizeHeaderValue(s string) string {
	cleaned := strings.NewReplacer("\r", " ", "\n", " ").Replace(s)
	return strings.TrimSpace(cleaned)
}

func buildRFC5322Message(from, to, subject, body, traceID string) []byte {
	var buf bytes.Buffer
	buf.WriteString("From: " + from + "\r\n")
	buf.WriteString("To: " + to + "\r\n")
	buf.WriteString("Subject: " + subject + "\r\n")
	if safeTrace := sanitizeHeaderValue(traceID); safeTrace != "" {
		buf.WriteString("X-Ygg-Trace-Id: " + safeTrace + "\r\n")
	}
	buf.WriteString("MIME-Version: 1.0\r\n")
	buf.WriteString("Content-Type: text/plain; charset=utf-8\r\n")
	buf.WriteString("\r\n")
	buf.WriteString(strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\n", "\r\n"))
	return buf.Bytes()
}
