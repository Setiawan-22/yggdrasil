package helpdesk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/smtp"
	"strings"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/riverqueue/river"
)

const (
	// TopicTicketCreated is the transactional outbox topic published when a ticket is created.
	TopicTicketCreated = "helpdesk.ticket.created"
	// QueueHelpdesk is the dedicated River queue for Helpdesk background notifications.
	QueueHelpdesk = "helpdesk"

	defaultSMTPAddr      = "127.0.0.1:1025"
	defaultFromAddr      = "helpdesk@yggdrasil.local"
	defaultRecipientAddr = "support-queue@yggdrasil.local"
	smtpDialTimeout      = 5 * time.Second
	smtpIOTimeout        = 10 * time.Second
)

// TicketCreatedNotifyArgs carries the River job payload for ticket creation email notifications.
type TicketCreatedNotifyArgs struct {
	TenantID       string `json:"tenant_id"`
	TicketID       string `json:"ticket_id"`
	TicketNo       string `json:"ticket_no"`
	Title          string `json:"title"`
	BranchName     string `json:"branch_name"`
	RecipientEmail string `json:"recipient_email"`
	TraceID        string `json:"trace_id"`
}

// Kind returns the River job kind identifier.
func (TicketCreatedNotifyArgs) Kind() string {
	return "helpdesk.ticket_created_notify"
}

// NotifierConfig configures plain SMTP delivery for TicketCreatedNotifyWorker.
type NotifierConfig struct {
	SMTPAddr string
	FromAddr string
	Logger   *slog.Logger
}

// TicketCreatedNotifyWorker sends plain RFC-5322 notification emails via net/smtp.
type TicketCreatedNotifyWorker struct {
	river.WorkerDefaults[TicketCreatedNotifyArgs]
	Config NotifierConfig
}

// NewTicketCreatedNotifyWorker constructs a TicketCreatedNotifyWorker with cfg.
func NewTicketCreatedNotifyWorker(cfg NotifierConfig) *TicketCreatedNotifyWorker {
	return &TicketCreatedNotifyWorker{Config: cfg}
}

// Work delivers a ticket creation notification email over plain SMTP (e.g. Mailpit).
func (w *TicketCreatedNotifyWorker) Work(ctx context.Context, job *river.Job[TicketCreatedNotifyArgs]) error {
	if job == nil {
		return errors.New("helpdesk: nil river job")
	}

	smtpAddr := strings.TrimSpace(w.Config.SMTPAddr)
	if smtpAddr == "" {
		smtpAddr = defaultSMTPAddr
	}
	fromAddr := sanitizeHeaderValue(w.Config.FromAddr)
	if fromAddr == "" {
		fromAddr = defaultFromAddr
	}
	recipient := sanitizeHeaderValue(job.Args.RecipientEmail)
	if recipient == "" {
		recipient = defaultRecipientAddr
	}
	logger := w.Config.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	logCtx := ctx
	if job.Args.TenantID != "" {
		logCtx = obs.WithTenantID(logCtx, job.Args.TenantID)
	}
	if obs.IsSafeTraceID(job.Args.TraceID) {
		logCtx = obs.WithTraceID(logCtx, job.Args.TraceID)
	}

	ticketNo := sanitizeHeaderValue(job.Args.TicketNo)
	title := sanitizeHeaderValue(job.Args.Title)
	branchName := sanitizeHeaderValue(job.Args.BranchName)
	traceID := sanitizeHeaderValue(job.Args.TraceID)

	msg := buildTicketCreatedEmail(fromAddr, recipient, ticketNo, title, branchName, job.Args.TenantID, job.Args.TicketID, traceID)
	if err := sendPlainSMTP(ctx, smtpAddr, fromAddr, recipient, msg); err != nil {
		logger.ErrorContext(logCtx, "helpdesk ticket notification smtp send failed",
			"ticket_id", job.Args.TicketID,
			"ticket_no", ticketNo,
			"smtp_addr", smtpAddr,
			"error", err,
		)
		return err
	}

	logger.InfoContext(logCtx, "helpdesk ticket notification email delivered",
		"ticket_id", job.Args.TicketID,
		"ticket_no", ticketNo,
		"recipient", recipient,
		"smtp_addr", smtpAddr,
	)
	return nil
}

// RegisterOutboxHandlers subscribes Helpdesk domain event handlers to d.
func RegisterOutboxHandlers(d *outbox.Dispatcher, logger *slog.Logger) error {
	if d == nil {
		return errors.New("helpdesk: outbox dispatcher is required")
	}
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	d.Subscribe(TopicTicketCreated, func(ctx context.Context, evt db.CoreOutboxEvent) error {
		var payload TicketCreatedNotifyArgs
		if len(evt.Payload) > 0 {
			if err := json.Unmarshal(evt.Payload, &payload); err != nil {
				return fmt.Errorf("helpdesk: decode outbox payload %s: %w", evt.ID, err)
			}
		}
		logger.InfoContext(ctx, "helpdesk outbox event dispatched",
			"event_id", evt.ID.String(),
			"topic", evt.Topic,
			"ticket_id", payload.TicketID,
			"ticket_no", payload.TicketNo,
		)
		return nil
	})
	return nil
}

func buildTicketCreatedEmail(fromAddr, recipient, ticketNo, title, branchName, tenantID, ticketID, traceID string) []byte {
	var b strings.Builder
	b.WriteString("From: ")
	b.WriteString(fromAddr)
	b.WriteString("\r\n")
	b.WriteString("To: ")
	b.WriteString(recipient)
	b.WriteString("\r\n")
	b.WriteString("Subject: [Yggdrasil Helpdesk] Ticket ")
	b.WriteString(ticketNo)
	b.WriteString(": ")
	b.WriteString(title)
	b.WriteString("\r\n")
	b.WriteString("Date: ")
	b.WriteString(time.Now().UTC().Format(time.RFC1123Z))
	b.WriteString("\r\n")
	b.WriteString("MIME-Version: 1.0\r\n")
	b.WriteString("Content-Type: text/plain; charset=\"UTF-8\"\r\n")
	b.WriteString("\r\n")
	b.WriteString("Ticket: ")
	b.WriteString(ticketNo)
	b.WriteString("\r\n")
	b.WriteString("Title: ")
	b.WriteString(title)
	b.WriteString("\r\n")
	b.WriteString("Branch: ")
	b.WriteString(branchName)
	b.WriteString("\r\n")
	b.WriteString("Tenant-Id: ")
	b.WriteString(sanitizeHeaderValue(tenantID))
	b.WriteString("\r\n")
	b.WriteString("Ticket-Id: ")
	b.WriteString(sanitizeHeaderValue(ticketID))
	b.WriteString("\r\n")
	b.WriteString("Trace-Id: ")
	b.WriteString(traceID)
	b.WriteString("\r\n")
	return []byte(b.String())
}

func sendPlainSMTP(ctx context.Context, smtpAddr, fromAddr, recipient string, msg []byte) error {
	dialer := net.Dialer{Timeout: smtpDialTimeout}
	conn, err := dialer.DialContext(ctx, "tcp", smtpAddr)
	if err != nil {
		return fmt.Errorf("helpdesk: dial smtp %s: %w", smtpAddr, err)
	}

	deadline := time.Now().Add(smtpIOTimeout)
	if ctxDeadline, ok := ctx.Deadline(); ok && ctxDeadline.Before(deadline) {
		deadline = ctxDeadline
	}
	_ = conn.SetDeadline(deadline)

	host, _, splitErr := net.SplitHostPort(smtpAddr)
	if splitErr != nil || host == "" {
		host = smtpAddr
	}

	client, err := smtp.NewClient(conn, host)
	if err != nil {
		_ = conn.Close()
		return fmt.Errorf("helpdesk: init smtp client: %w", err)
	}
	closed := false
	defer func() {
		if !closed {
			_ = client.Close()
		}
	}()

	if err := client.Mail(fromAddr); err != nil {
		return fmt.Errorf("helpdesk: smtp MAIL FROM: %w", err)
	}
	if err := client.Rcpt(recipient); err != nil {
		return fmt.Errorf("helpdesk: smtp RCPT TO: %w", err)
	}
	wc, err := client.Data()
	if err != nil {
		return fmt.Errorf("helpdesk: smtp DATA: %w", err)
	}
	if _, err := wc.Write(msg); err != nil {
		_ = wc.Close()
		return fmt.Errorf("helpdesk: write smtp message: %w", err)
	}
	if err := wc.Close(); err != nil {
		return fmt.Errorf("helpdesk: close smtp data writer: %w", err)
	}
	if err := client.Quit(); err != nil {
		return fmt.Errorf("helpdesk: smtp QUIT: %w", err)
	}
	closed = true
	return nil
}

func sanitizeHeaderValue(raw string) string {
	cleaned := strings.NewReplacer("\r", " ", "\n", " ").Replace(raw)
	return strings.TrimSpace(cleaned)
}
