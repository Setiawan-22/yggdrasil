package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// InAppNotifier pushes tenant- and recipient-scoped "notification.created" events
// onto realtime.Hub so <NotificationBell /> updates live via SSE.
type InAppNotifier struct {
	hub *realtime.Hub
}

var _ Notifier = (*InAppNotifier)(nil)

// NewInAppNotifier constructs an InAppNotifier backed by hub (hub may be nil in headless mode).
func NewInAppNotifier(hub *realtime.Hub) *InAppNotifier {
	return &InAppNotifier{hub: hub}
}

// Channel implements Notifier.
func (n *InAppNotifier) Channel() Channel {
	return ChannelInApp
}

// Send publishes a scoped notification.created SSE event when a hub is attached.
func (n *InAppNotifier) Send(ctx context.Context, msg Message) error {
	if n == nil || n.hub == nil {
		return nil
	}
	evt, err := buildNotificationSSEEvent(msg)
	if err != nil {
		return err
	}
	return n.hub.Publish(ctx, evt)
}

// PublishTx emits the scoped notification.created SSE event inside tx via hub.PublishTx
// so remote instances receive the event atomically upon commit.
func (n *InAppNotifier) PublishTx(ctx context.Context, tx pgx.Tx, msg Message) error {
	if n == nil || n.hub == nil {
		return nil
	}
	if tx == nil {
		return errors.New("notify: tx is required")
	}
	evt, err := buildNotificationSSEEvent(msg)
	if err != nil {
		return err
	}
	return n.hub.PublishTx(ctx, tx, evt)
}

func buildNotificationSSEEvent(msg Message) (realtime.Event, error) {
	payloadJSON := msg.Payload
	if len(payloadJSON) == 0 {
		payloadJSON = json.RawMessage("{}")
	}
	raw, err := json.Marshal(struct {
		NotificationID string          `json:"notification_id"`
		TemplateKey    string          `json:"template_key,omitempty"`
		Title          string          `json:"title"`
		Body           string          `json:"body"`
		Payload        json.RawMessage `json:"payload"`
	}{
		NotificationID: msg.NotificationID.String(),
		TemplateKey:    msg.TemplateKey,
		Title:          msg.Title,
		Body:           msg.Body,
		Payload:        payloadJSON,
	})
	if err != nil {
		return realtime.Event{}, fmt.Errorf("notify: marshal sse event: %w", err)
	}

	var evtID string
	if msg.NotificationID != uuid.Nil {
		evtID = msg.NotificationID.String()
	}

	return realtime.Event{
		ID:           evtID,
		Type:         "notification.created",
		TenantID:     msg.TenantID,
		OrgUnitID:    msg.OrgUnitID,
		UserID:       msg.UserID,
		MembershipID: msg.RecipientMembershipID,
		Payload:      raw,
		TraceID:      msg.TraceID,
	}, nil
}
