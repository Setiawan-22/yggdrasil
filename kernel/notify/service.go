package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
)

const (
	// DefaultQueue is the River queue used for asynchronous notification delivery.
	DefaultQueue      = "notifications"
	outboxTopicQueued = "notify.queued"
	maxStoredErrLen   = 512
)

var templateKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

// DeliverJobArgs defines the transactional River job payload for asynchronous delivery.
type DeliverJobArgs struct {
	NotificationID uuid.UUID       `json:"notification_id"`
	TenantID       uuid.UUID       `json:"tenant_id"`
	OrgUnitID      uuid.NullUUID   `json:"org_unit_id,omitempty"`
	UserID         uuid.NullUUID   `json:"user_id,omitempty"`
	MembershipID   uuid.NullUUID   `json:"membership_id,omitempty"`
	RecipientAddr  string          `json:"recipient_address,omitempty"`
	Channel        Channel         `json:"channel"`
	TemplateKey    string          `json:"template_key,omitempty"`
	Title          string          `json:"title"`
	Body           string          `json:"body"`
	Payload        json.RawMessage `json:"payload,omitempty"`
	TraceID        string          `json:"trace_id,omitempty"`
}

// Kind identifies this job for River's worker registry.
func (DeliverJobArgs) Kind() string {
	return "ygg.notify.deliver"
}

// InsertOpts sets the default River queue for notification delivery jobs.
func (DeliverJobArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       DefaultQueue,
		MaxAttempts: 5,
	}
}

type deliverWorker struct {
	river.WorkerDefaults[DeliverJobArgs]
	svc *Service
}

func (w *deliverWorker) Work(ctx context.Context, job *river.Job[DeliverJobArgs]) error {
	if w == nil || w.svc == nil {
		return errors.New("notify: worker service is nil")
	}
	a := job.Args
	tc := txmanager.TxContext{
		TenantID:      a.TenantID,
		UserID:        a.UserID.UUID,
		TraceID:       a.TraceID,
		PrincipalType: txmanager.PrincipalSystem,
	}
	if a.UserID.Valid && a.UserID.UUID != uuid.Nil {
		tc.PrincipalType = txmanager.PrincipalUser
	}
	return w.svc.Deliver(ctx, tc, Message{
		NotificationID:        a.NotificationID,
		TenantID:              a.TenantID,
		OrgUnitID:             a.OrgUnitID,
		UserID:                a.UserID,
		RecipientMembershipID: a.MembershipID,
		RecipientAddress:      a.RecipientAddr,
		Channel:               a.Channel,
		TemplateKey:           a.TemplateKey,
		Title:                 a.Title,
		Body:                  a.Body,
		Payload:               a.Payload,
		TraceID:               a.TraceID,
	})
}

// SendRequest specifies inputs for creating and dispatching a notification.
type SendRequest struct {
	Channel               Channel
	RecipientMembershipID uuid.NullUUID
	RecipientAddress      string
	OrgUnitID             uuid.NullUUID
	UserID                uuid.NullUUID
	TemplateKey           string
	Locale                string
	Vars                  map[string]any
	Title                 string
	Body                  string
	Payload               json.RawMessage
	Metadata              map[string]string
}

// UpsertTemplateRequest configures creation or update of a notification template.
type UpsertTemplateRequest struct {
	TemplateKey string
	Channel     Channel
	Locale      string
	SubjectTpl  string
	BodyTpl     string
	IsActive    bool
	GlobalScope bool
}

// ServiceConfig configures the Notification Gateway Service.
type ServiceConfig struct {
	TxManager *txmanager.TxManager
	Jobs      *jobs.Service
	Hub       *realtime.Hub
	Email     *EmailNotifier
	Webhook   *WebhookNotifier
	Drivers   []Notifier
	QueueName string
	Logger    *slog.Logger
}

// Service orchestrates template resolution, transactional persistence to core.notifications,
// Outbox/River delivery enqueueing, and multi-channel dispatch via registered Notifier drivers.
type Service struct {
	txm       *txmanager.TxManager
	jobs      *jobs.Service
	hub       *realtime.Hub
	inApp     *InAppNotifier
	queueName string
	logger    *slog.Logger

	mu      sync.RWMutex
	drivers map[Channel]Notifier
}

// New validates cfg, registers built-in and custom Notifier drivers, and binds the River
// notification delivery worker when cfg.Jobs is supplied.
func New(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("notify: txmanager is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	queueName := strings.TrimSpace(cfg.QueueName)
	if queueName == "" {
		queueName = DefaultQueue
	}

	inApp := NewInAppNotifier(cfg.Hub)
	s := &Service{
		txm:       cfg.TxManager,
		jobs:      cfg.Jobs,
		hub:       cfg.Hub,
		inApp:     inApp,
		queueName: queueName,
		logger:    logger,
		drivers:   make(map[Channel]Notifier),
	}

	if cfg.Email != nil {
		s.RegisterDriver(cfg.Email)
	}
	if cfg.Webhook != nil {
		s.RegisterDriver(cfg.Webhook)
	}
	s.RegisterDriver(inApp)

	for _, d := range cfg.Drivers {
		if d != nil {
			s.RegisterDriver(d)
		}
	}

	if cfg.Jobs != nil {
		if err := jobs.RegisterWorker(cfg.Jobs, &deliverWorker{svc: s}); err != nil {
			return nil, fmt.Errorf("notify: register river worker: %w", err)
		}
	}
	return s, nil
}

// RegisterDriver attaches or replaces the Notifier implementation for d.Channel().
// Third-party channels (e.g., "whatsapp", "fcm") can register at startup without modifying kernel code.
func (s *Service) RegisterDriver(d Notifier) {
	if s == nil || d == nil {
		return
	}
	ch := Channel(strings.TrimSpace(string(d.Channel())))
	if ch == "" {
		return
	}
	s.mu.Lock()
	s.drivers[ch] = d
	s.mu.Unlock()
}

// EnqueueTx persists a notification into core.notifications inside tx, enqueues a River
// delivery job inside tx (when Jobs is configured), and publishes an outbox_events entry
// atomically inside the same transaction.
func (s *Service) EnqueueTx(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, req SendRequest) (db.CoreNotification, error) {
	if s == nil || s.txm == nil {
		return db.CoreNotification{}, errors.New("notify: service is not initialized")
	}
	if ctx == nil {
		return db.CoreNotification{}, errors.New("notify: nil context")
	}
	if tx == nil {
		return db.CoreNotification{}, errors.New("notify: tx is required")
	}
	if tc.TenantID == uuid.Nil {
		return db.CoreNotification{}, errors.New("notify: tenant_id is required")
	}

	ch := Channel(strings.TrimSpace(string(req.Channel)))
	if ch == "" {
		return db.CoreNotification{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "channel",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	if !IsBuiltInChannel(ch) {
		return db.CoreNotification{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "channel",
			Code:    "UNSUPPORTED_CHANNEL",
			I18NKey: "err.notify.unsupported_channel",
		})
	}
	if !req.RecipientMembershipID.Valid && strings.TrimSpace(req.RecipientAddress) == "" {
		return db.CoreNotification{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "recipient",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	title := strings.TrimSpace(req.Title)
	body := req.Body
	tplKey := strings.TrimSpace(req.TemplateKey)
	if tplKey != "" {
		tplTitle, tplBody, found, err := ResolveAndRenderTemplate(ctx, tx, tc.TenantID, tplKey, ch, req.Locale, req.Vars)
		if err != nil {
			return db.CoreNotification{}, err
		}
		if found {
			if title == "" {
				title = tplTitle
			}
			if body == "" {
				body = tplBody
			}
		}
	}
	if title == "" && ch != ChannelInApp {
		title = "Notification"
	}
	if title == "" {
		return db.CoreNotification{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "title",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	payload := req.Payload
	if len(payload) == 0 {
		payload = []byte("{}")
	} else if !json.Valid(payload) {
		return db.CoreNotification{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "payload",
			Code:    "INVALID_JSON",
			I18NKey: "err.validation.invalid_json",
		})
	}

	id, err := uuid.NewV7()
	if err != nil {
		return db.CoreNotification{}, fmt.Errorf("notify: generate uuidv7: %w", err)
	}
	traceID := obs.ResolveTraceID(tc.TraceID, "")

	inserted, err := db.New(tx).InsertNotification(ctx, db.InsertNotificationParams{
		ID:                    id,
		TenantID:              tc.TenantID,
		RecipientMembershipID: req.RecipientMembershipID,
		RecipientAddress:      pgtype.Text{String: strings.TrimSpace(req.RecipientAddress), Valid: strings.TrimSpace(req.RecipientAddress) != ""},
		Channel:               string(ch),
		TemplateKey:           pgtype.Text{String: tplKey, Valid: tplKey != ""},
		Title:                 title,
		Body:                  body,
		PayloadJson:           payload,
		Status:                "pending",
		TraceID:               traceID,
	})
	if err != nil {
		return db.CoreNotification{}, fmt.Errorf("notify: insert notification: %w", err)
	}

	args := DeliverJobArgs{
		NotificationID: inserted.ID,
		TenantID:       inserted.TenantID,
		OrgUnitID:      req.OrgUnitID,
		UserID:         req.UserID,
		MembershipID:   req.RecipientMembershipID,
		RecipientAddr:  strings.TrimSpace(req.RecipientAddress),
		Channel:        ch,
		TemplateKey:    tplKey,
		Title:          title,
		Body:           body,
		Payload:        payload,
		TraceID:        traceID,
	}

	if s.jobs != nil {
		if _, err := s.jobs.EnqueueTx(ctx, tx, args, &river.InsertOpts{Queue: s.queueName}); err != nil {
			return db.CoreNotification{}, err
		}
	}

	outboxPayload, err := json.Marshal(struct {
		NotificationID string `json:"notification_id"`
		Channel        string `json:"channel"`
		TemplateKey    string `json:"template_key,omitempty"`
	}{
		NotificationID: inserted.ID.String(),
		Channel:        string(ch),
		TemplateKey:    tplKey,
	})
	if err != nil {
		return db.CoreNotification{}, fmt.Errorf("notify: marshal outbox payload: %w", err)
	}
	if _, err := outbox.PublishTx(ctx, tx, outbox.Event{
		TenantID:       tc.TenantID,
		Topic:          outboxTopicQueued,
		IdempotencyKey: "notify:" + inserted.ID.String(),
		Payload:        outboxPayload,
		TraceID:        traceID,
	}); err != nil {
		return db.CoreNotification{}, err
	}

	return inserted, nil
}

// Send persists req into core.notifications via TxManager and dispatches immediately
// through the registered Notifier driver, recording final 'sent' or 'failed' status.
func (s *Service) Send(ctx context.Context, tc txmanager.TxContext, req SendRequest) (db.CoreNotification, error) {
	if s == nil || s.txm == nil {
		return db.CoreNotification{}, errors.New("notify: service is not initialized")
	}
	if ctx == nil {
		return db.CoreNotification{}, errors.New("notify: nil context")
	}

	var persisted db.CoreNotification
	err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		ch := Channel(strings.TrimSpace(string(req.Channel)))
		if ch == "" {
			return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "channel",
				Code:    "REQUIRED",
				I18NKey: "err.validation.required",
			})
		}

		title := strings.TrimSpace(req.Title)
		body := req.Body
		tplKey := strings.TrimSpace(req.TemplateKey)
		if tplKey != "" {
			tplTitle, tplBody, found, tErr := ResolveAndRenderTemplate(ctx, tx, tc.TenantID, tplKey, ch, req.Locale, req.Vars)
			if tErr != nil {
				return tErr
			}
			if found {
				if title == "" {
					title = tplTitle
				}
				if body == "" {
					body = tplBody
				}
			}
		}
		if title == "" {
			title = "Notification"
		}

		payload := req.Payload
		if len(payload) == 0 {
			payload = []byte("{}")
		}
		id, idErr := uuid.NewV7()
		if idErr != nil {
			return idErr
		}
		var qErr error
		persisted, qErr = db.New(tx).InsertNotification(ctx, db.InsertNotificationParams{
			ID:                    id,
			TenantID:              tc.TenantID,
			RecipientMembershipID: req.RecipientMembershipID,
			RecipientAddress:      pgtype.Text{String: strings.TrimSpace(req.RecipientAddress), Valid: strings.TrimSpace(req.RecipientAddress) != ""},
			Channel:               string(ch),
			TemplateKey:           pgtype.Text{String: tplKey, Valid: tplKey != ""},
			Title:                 title,
			Body:                  body,
			PayloadJson:           payload,
			Status:                "pending",
			TraceID:               obs.ResolveTraceID(tc.TraceID, ""),
		})
		return qErr
	})
	if err != nil {
		return db.CoreNotification{}, err
	}

	msg := Message{
		NotificationID:        persisted.ID,
		TenantID:              persisted.TenantID,
		OrgUnitID:             req.OrgUnitID,
		UserID:                req.UserID,
		RecipientMembershipID: persisted.RecipientMembershipID,
		RecipientAddress:      persisted.RecipientAddress.String,
		Channel:               Channel(persisted.Channel),
		TemplateKey:           persisted.TemplateKey.String,
		Title:                 persisted.Title,
		Body:                  persisted.Body,
		Payload:               persisted.PayloadJson,
		TraceID:               persisted.TraceID,
		Metadata:              req.Metadata,
		CreatedAt:             persisted.CreatedAt.Time,
	}
	if deliverErr := s.Deliver(ctx, tc, msg); deliverErr != nil {
		persisted.Status = "failed"
		persisted.ErrorMessage = pgtype.Text{String: truncateErrString(deliverErr.Error()), Valid: true}
		return persisted, deliverErr
	}
	persisted.Status = "sent"
	return persisted, nil
}

// Deliver invokes the registered Notifier for msg.Channel and updates core.notifications
// status ('sent' or 'failed') via TxManager.
func (s *Service) Deliver(ctx context.Context, tc txmanager.TxContext, msg Message) error {
	if s == nil || s.txm == nil {
		return errors.New("notify: service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.mu.RLock()
	driver := s.drivers[msg.Channel]
	s.mu.RUnlock()

	if driver == nil {
		err := fmt.Errorf("notify: no driver registered for channel %q", msg.Channel)
		if msg.NotificationID != uuid.Nil {
			_ = s.recordDeliveryStatus(ctx, tc, msg.NotificationID, "failed", err.Error())
		}
		return err
	}

	sendErr := driver.Send(ctx, msg)
	if msg.NotificationID != uuid.Nil {
		if sendErr != nil {
			_ = s.recordDeliveryStatus(ctx, tc, msg.NotificationID, "failed", sendErr.Error())
		} else {
			if statusErr := s.recordDeliveryStatus(ctx, tc, msg.NotificationID, "sent", ""); statusErr != nil {
				return statusErr
			}
		}
	}
	return sendErr
}

func (s *Service) recordDeliveryStatus(ctx context.Context, tc txmanager.TxContext, notificationID uuid.UUID, status, errMsg string) error {
	if tc.TenantID == uuid.Nil {
		return errors.New("notify: tenant_id is required to update status")
	}
	if tc.TraceID == "" {
		tc.TraceID = obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	}
	if tc.UserID == uuid.Nil {
		tc.UserID = notificationID
		tc.PrincipalType = txmanager.PrincipalSystem
	}

	errNull := pgtype.Text{}
	if status == "failed" && errMsg != "" {
		errNull = pgtype.Text{String: truncateErrString(errMsg), Valid: true}
	}

	return s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, err := db.New(tx).UpdateNotificationDelivery(ctx, db.UpdateNotificationDeliveryParams{
			ID:           notificationID,
			Status:       status,
			ErrorMessage: errNull,
		})
		return err
	})
}

// ListForRecipient returns paginated notifications and unread count strictly scoped to membershipID.
func (s *Service) ListForRecipient(
	ctx context.Context,
	tc txmanager.TxContext,
	membershipID uuid.UUID,
	unreadOnly bool,
	pageSize int32,
	cursor uuid.NullUUID,
) (items []db.CoreNotification, unreadCount int64, nextCursor string, hasNext bool, err error) {
	if s == nil || s.txm == nil {
		return nil, 0, "", false, errors.New("notify: service is not initialized")
	}
	if membershipID == uuid.Nil {
		return nil, 0, "", false, errcontract.PermissionDenied("err.notify.membership_required")
	}
	if pageSize <= 0 || pageSize > 100 {
		pageSize = 20
	}

	err = s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		mNull := uuid.NullUUID{UUID: membershipID, Valid: true}
		rows, qErr := q.ListNotificationsForRecipient(ctx, db.ListNotificationsForRecipientParams{
			RecipientMembershipID: mNull,
			Limit:                 pageSize + 1,
			UnreadOnly:            unreadOnly,
			CursorID:              cursor,
		})
		if qErr != nil {
			return qErr
		}
		if len(rows) > int(pageSize) {
			hasNext = true
			rows = rows[:pageSize]
			nextCursor = rows[len(rows)-1].ID.String()
		}
		items = rows

		unreadCount, qErr = q.CountUnreadNotificationsForRecipient(ctx, mNull)
		return qErr
	})
	return items, unreadCount, nextCursor, hasNext, err
}

// MarkAsRead marks one notification belonging strictly to membershipID as read.
func (s *Service) MarkAsRead(ctx context.Context, tc txmanager.TxContext, notificationID, membershipID uuid.UUID) (db.CoreNotification, error) {
	if s == nil || s.txm == nil {
		return db.CoreNotification{}, errors.New("notify: service is not initialized")
	}
	if membershipID == uuid.Nil {
		return db.CoreNotification{}, errcontract.PermissionDenied("err.notify.membership_required")
	}

	var updated db.CoreNotification
	err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		updated, qErr = db.New(tx).MarkNotificationAsRead(ctx, db.MarkNotificationAsReadParams{
			ID:                    notificationID,
			RecipientMembershipID: uuid.NullUUID{UUID: membershipID, Valid: true},
		})
		return qErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.CoreNotification{}, errcontract.NotFound("err.notify.not_found")
		}
		return db.CoreNotification{}, err
	}
	return updated, nil
}

// MarkAllAsRead marks all unread notifications belonging strictly to membershipID as read.
func (s *Service) MarkAllAsRead(ctx context.Context, tc txmanager.TxContext, membershipID uuid.UUID) (int64, error) {
	if s == nil || s.txm == nil {
		return 0, errors.New("notify: service is not initialized")
	}
	if membershipID == uuid.Nil {
		return 0, errcontract.PermissionDenied("err.notify.membership_required")
	}

	var count int64
	err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		count, qErr = db.New(tx).MarkAllNotificationsAsRead(ctx, uuid.NullUUID{UUID: membershipID, Valid: true})
		return qErr
	})
	return count, err
}

// ListTemplates lists notification templates visible to tc (global + caller's tenant).
func (s *Service) ListTemplates(ctx context.Context, tc txmanager.TxContext, templateKey string) ([]db.CoreNotificationTemplate, error) {
	if s == nil || s.txm == nil {
		return nil, errors.New("notify: service is not initialized")
	}

	var keyNull pgtype.Text
	if trimmed := strings.TrimSpace(templateKey); trimmed != "" {
		keyNull = pgtype.Text{String: trimmed, Valid: true}
	}

	var rows []db.CoreNotificationTemplate
	var err error
	if tc.TenantID != uuid.Nil {
		err = s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			var qErr error
			rows, qErr = db.New(tx).ListNotificationTemplates(ctx, db.ListNotificationTemplatesParams{
				TemplateKey: keyNull,
				TenantID:    uuid.NullUUID{UUID: tc.TenantID, Valid: true},
			})
			return qErr
		})
	} else {
		err = s.txm.WithinSystemTx(ctx, obs.ResolveTraceID(tc.TraceID, ""), tc.UserID, func(tx pgx.Tx) error {
			var qErr error
			rows, qErr = db.New(tx).ListNotificationTemplates(ctx, db.ListNotificationTemplatesParams{
				TemplateKey: keyNull,
			})
			return qErr
		})
	}
	return rows, err
}

// UpsertTemplate validates and persists a global or tenant-scoped notification template.
func (s *Service) UpsertTemplate(ctx context.Context, tc txmanager.TxContext, req UpsertTemplateRequest) (db.CoreNotificationTemplate, error) {
	if s == nil || s.txm == nil {
		return db.CoreNotificationTemplate{}, errors.New("notify: service is not initialized")
	}
	normKey := strings.TrimSpace(req.TemplateKey)
	if !templateKeyPattern.MatchString(normKey) {
		return db.CoreNotificationTemplate{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "template_key",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.validation.pattern",
		})
	}
	ch := Channel(strings.TrimSpace(string(req.Channel)))
	if !IsBuiltInChannel(ch) {
		return db.CoreNotificationTemplate{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "channel",
			Code:    "UNSUPPORTED_CHANNEL",
			I18NKey: "err.notify.unsupported_channel",
		})
	}
	locale := strings.TrimSpace(req.Locale)
	if locale == "" {
		locale = defaultTemplateLocale
	}
	if err := validateTemplateText("subject_tpl", req.SubjectTpl); err != nil {
		return db.CoreNotificationTemplate{}, err
	}
	if err := validateTemplateText("body_tpl", req.BodyTpl); err != nil {
		return db.CoreNotificationTemplate{}, err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return db.CoreNotificationTemplate{}, err
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	tenantScope := uuid.NullUUID{UUID: tc.TenantID, Valid: !req.GlobalScope && tc.TenantID != uuid.Nil}
	if !req.GlobalScope && !tenantScope.Valid {
		return db.CoreNotificationTemplate{}, errors.New("notify: tenant_id is required")
	}

	var saved db.CoreNotificationTemplate
	mutate := func(tx pgx.Tx) error {
		var qErr error
		saved, qErr = db.New(tx).UpsertNotificationTemplate(ctx, db.UpsertNotificationTemplateParams{
			ID:          id,
			TenantID:    tenantScope,
			TemplateKey: normKey,
			Channel:     string(ch),
			Locale:      locale,
			SubjectTpl:  req.SubjectTpl,
			BodyTpl:     req.BodyTpl,
			IsActive:    req.IsActive,
			CreatedBy:   actor,
			UpdatedBy:   actor,
		})
		return qErr
	}
	if req.GlobalScope {
		err = s.txm.WithinSystemTx(ctx, obs.ResolveTraceID(tc.TraceID, ""), tc.UserID, mutate)
	} else {
		err = s.txm.WithinTx(ctx, tc, mutate)
	}
	return saved, err
}

func truncateErrString(s string) string {
	if len(s) <= maxStoredErrLen {
		return s
	}
	return s[:maxStoredErrLen]
}
