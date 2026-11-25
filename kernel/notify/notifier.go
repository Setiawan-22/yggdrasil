// Package notify provides Yggdrasil Engine's multi-channel notification gateway (#8)
// supporting Email (SMTP/Mailpit), HTTP Webhooks protected by CircuitBreaker (#12),
// In-App persisted notifications + SSE delivery (K1), transactional Outbox + River enqueueing,
// and pluggable third-party Notifier drivers.
package notify

import (
	"context"
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

// Channel identifies a notification delivery transport.
type Channel string

const (
	ChannelEmail   Channel = "email"
	ChannelWebhook Channel = "webhook"
	ChannelInApp   Channel = "in_app"
)

// IsBuiltInChannel reports whether ch is one of the standard v0.2 channels persisted
// in core.notifications / core.notification_templates.
func IsBuiltInChannel(ch Channel) bool {
	return ch == ChannelEmail || ch == ChannelWebhook || ch == ChannelInApp
}

// Message carries the normalized notification payload handed to a Notifier driver.
type Message struct {
	NotificationID        uuid.UUID
	TenantID              uuid.UUID
	OrgUnitID             uuid.NullUUID
	UserID                uuid.NullUUID
	RecipientMembershipID uuid.NullUUID
	RecipientAddress      string
	Channel               Channel
	TemplateKey           string
	Title                 string
	Body                  string
	Payload               json.RawMessage
	TraceID               string
	Metadata              map[string]string
	CreatedAt             time.Time
}

// Notifier is the official pluggable driver contract for notification delivery.
// Third-party adapters (FCM, WhatsApp, Slack, etc.) implement Notifier and register
// with Service.RegisterDriver without modifying kernel code.
type Notifier interface {
	Channel() Channel
	Send(ctx context.Context, msg Message) error
}
