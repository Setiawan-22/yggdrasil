package notify

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	notifyv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/notify/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/notify/v1/notifyv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	_ notifyv1connect.NotificationServiceHandler = (*RPCHandler)(nil)
	_ app.Module                                 = (*RPCHandler)(nil)
)

// RPCHandlerConfig configures the NotificationService ConnectRPC handler.
type RPCHandlerConfig struct {
	Service   *Service
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler exposes NotificationService over ConnectRPC and mounts as an app.Module.
type RPCHandler struct {
	svc       *Service
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler constructs a NotificationService ConnectRPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Service == nil {
		return nil, errors.New("notify: service is required")
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, err
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &RPCHandler{
		svc:       cfg.Service,
		validator: validator,
		logger:    logger,
	}, nil
}

// Name implements app.Module.
func (h *RPCHandler) Name() string {
	return "kernel.notify"
}

// RegisterRoutes registers NotificationService on ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("notify: connect server is required")
	}
	notifyv1connect.RegisterNotificationServiceHandler(rpc, h)
	return nil
}

// Start implements app.Module.
func (h *RPCHandler) Start(context.Context) error {
	return nil
}

// Stop implements app.Module.
func (h *RPCHandler) Stop(context.Context) error {
	return nil
}

// ListNotifications lists in-app notifications strictly for the verified caller's membership.
func (h *RPCHandler) ListNotifications(ctx context.Context, req *notifyv1.ListNotificationsRequest) (*notifyv1.ListNotificationsResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	var cursor uuid.NullUUID
	if raw := strings.TrimSpace(req.GetCursor()); raw != "" {
		id, parseErr := uuid.Parse(raw)
		if parseErr != nil {
			return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "cursor",
				Code:    "INVALID_FORMAT",
				I18NKey: "err.validation.uuid",
			}), h.logger)
		}
		cursor = uuid.NullUUID{UUID: id, Valid: true}
	}

	rows, unread, nextCursor, hasNext, err := h.svc.ListForRecipient(ctx, tc, p.MembershipID, req.GetUnreadOnly(), req.GetPageSize(), cursor)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	items := make([]*notifyv1.NotificationItem, len(rows))
	for i, r := range rows {
		items[i] = notificationToProto(r)
	}
	return &notifyv1.ListNotificationsResponse{
		Items:       items,
		UnreadCount: unread,
		NextCursor:  nextCursor,
		HasNextPage: hasNext,
	}, nil
}

// MarkAsRead marks one notification owned by the caller's membership as read.
func (h *RPCHandler) MarkAsRead(ctx context.Context, req *notifyv1.MarkAsReadRequest) (*notifyv1.MarkAsReadResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	notifID, err := uuid.Parse(strings.TrimSpace(req.GetNotificationId()))
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "notification_id",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.validation.uuid",
		}), h.logger)
	}

	updated, err := h.svc.MarkAsRead(ctx, tc, notifID, p.MembershipID)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	return &notifyv1.MarkAsReadResponse{Item: notificationToProto(updated)}, nil
}

// MarkAllAsRead marks all unread notifications owned by the caller's membership as read.
func (h *RPCHandler) MarkAllAsRead(ctx context.Context, req *notifyv1.MarkAllAsReadRequest) (*notifyv1.MarkAllAsReadResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	updatedCount, err := h.svc.MarkAllAsRead(ctx, tc, p.MembershipID)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	return &notifyv1.MarkAllAsReadResponse{UpdatedCount: updatedCount}, nil
}

// ListTemplates returns visible notification templates (global + caller's tenant).
func (h *RPCHandler) ListTemplates(ctx context.Context, req *notifyv1.ListTemplatesRequest) (*notifyv1.ListTemplatesResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	_, tc, err := callerTxContext(ctx, false)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	rows, err := h.svc.ListTemplates(ctx, tc, req.GetTemplateKey())
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	items := make([]*notifyv1.NotificationTemplate, len(rows))
	for i, r := range rows {
		items[i] = templateToProto(r)
	}
	return &notifyv1.ListTemplatesResponse{Items: items}, nil
}

// UpsertTemplate creates or updates a notification template (admin role required).
func (h *RPCHandler) UpsertTemplate(ctx context.Context, req *notifyv1.UpsertTemplateRequest) (*notifyv1.UpsertTemplateResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, !req.GetGlobalScope())
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	if req.GetGlobalScope() {
		if !isPlatformAdmin(p) {
			return nil, errcontract.ToConnectError(ctx, errcontract.PermissionDenied("err.iam.permission_denied"), h.logger)
		}
	} else if !isTenantAdmin(p) {
		return nil, errcontract.ToConnectError(ctx, errcontract.PermissionDenied("err.iam.permission_denied"), h.logger)
	}

	saved, err := h.svc.UpsertTemplate(ctx, tc, UpsertTemplateRequest{
		TemplateKey: req.GetTemplateKey(),
		Channel:     Channel(req.GetChannel()),
		Locale:      req.GetLocale(),
		SubjectTpl:  req.GetSubjectTpl(),
		BodyTpl:     req.GetBodyTpl(),
		IsActive:    req.GetIsActive(),
		GlobalScope: req.GetGlobalScope(),
	})
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	return &notifyv1.UpsertTemplateResponse{Item: templateToProto(saved)}, nil
}

func callerTxContext(ctx context.Context, requireTenant bool) (iam.Principal, txmanager.TxContext, error) {
	p := iam.PrincipalFromContext(ctx)
	if !p.Authenticated {
		return iam.Principal{}, txmanager.TxContext{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if requireTenant && p.TenantID == uuid.Nil {
		return iam.Principal{}, txmanager.TxContext{}, errcontract.PermissionDenied("err.iam.tenant_required")
	}
	return p, txmanager.TxContext{
		TenantID:      p.TenantID,
		UserID:        p.UserID,
		TraceID:       obs.ResolveTraceID(obs.TraceIDFromContext(ctx), ""),
		PrincipalType: p.PrincipalType,
	}, nil
}

func isTenantAdmin(p iam.Principal) bool {
	if p.PrincipalType == txmanager.PrincipalSystem {
		return true
	}
	return slices.Contains(p.Roles, "admin") ||
		slices.Contains(p.Roles, "tenant_admin") ||
		slices.Contains(p.Roles, "super_admin")
}

func isPlatformAdmin(p iam.Principal) bool {
	if p.PrincipalType == txmanager.PrincipalSystem {
		return true
	}
	return slices.Contains(p.Roles, "super_admin")
}

func notificationToProto(n db.CoreNotification) *notifyv1.NotificationItem {
	var recipID string
	if n.RecipientMembershipID.Valid {
		recipID = n.RecipientMembershipID.UUID.String()
	}
	item := &notifyv1.NotificationItem{
		Id:                    n.ID.String(),
		TenantId:              n.TenantID.String(),
		RecipientMembershipId: recipID,
		Channel:               n.Channel,
		TemplateKey:           n.TemplateKey.String,
		Title:                 n.Title,
		Body:                  n.Body,
		PayloadJson:           string(n.PayloadJson),
		Status:                n.Status,
		TraceId:               n.TraceID,
		CreatedAt:             timestamppb.New(n.CreatedAt.Time),
	}
	if n.ReadAt.Valid {
		item.ReadAt = timestamppb.New(n.ReadAt.Time)
	}
	return item
}

func templateToProto(t db.CoreNotificationTemplate) *notifyv1.NotificationTemplate {
	var tenantID string
	if t.TenantID.Valid {
		tenantID = t.TenantID.UUID.String()
	}
	return &notifyv1.NotificationTemplate{
		Id:          t.ID.String(),
		TenantId:    tenantID,
		TemplateKey: t.TemplateKey,
		Channel:     t.Channel,
		Locale:      t.Locale,
		SubjectTpl:  t.SubjectTpl,
		BodyTpl:     t.BodyTpl,
		IsActive:    t.IsActive,
		Version:     t.Version,
		UpdatedAt:   timestamppb.New(t.UpdatedAt.Time),
	}
}
