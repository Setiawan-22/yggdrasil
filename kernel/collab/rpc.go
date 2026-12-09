package collab

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	collabv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/collab/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/collab/v1/collabv1connect"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
)

var _ collabv1connect.CollabServiceHandler = (*RPCHandler)(nil)

// EntityAuthorizer validates that principal p is allowed to perform action
// ("read" or "write") on the target (entityType, entityID) within p.TenantID.
type EntityAuthorizer func(ctx context.Context, p iam.Principal, entityType string, entityID uuid.UUID, action string) error

// RPCHandlerConfig configures the CollabService ConnectRPC handler.
type RPCHandlerConfig struct {
	Service          *Service
	Validator        protovalidate.Validator
	EntityAuthorizer EntityAuthorizer
	Logger           *slog.Logger
}

// RPCHandler implements collabv1connect.CollabServiceHandler and satisfies
// app.Module structurally without importing kernel/app.
type RPCHandler struct {
	svc              *Service
	validator        protovalidate.Validator
	entityAuthorizer EntityAuthorizer
	logger           *slog.Logger
}

// NewRPCHandler constructs a CollabService RPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Service == nil {
		return nil, errors.New("collab: service is required")
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, fmt.Errorf("collab: initialize protovalidate: %w", err)
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &RPCHandler{
		svc:              cfg.Service,
		validator:        validator,
		entityAuthorizer: cfg.EntityAuthorizer,
		logger:           logger,
	}, nil
}

// Name implements app.Module.
func (h *RPCHandler) Name() string {
	return "kernel.collab"
}

// RegisterRoutes mounts CollabService onto ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("collab: connect server is required")
	}
	collabv1connect.RegisterCollabServiceHandler(rpc, h)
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

// ListComments lists comments bound to (entity_type, entity_id).
func (h *RPCHandler) ListComments(ctx context.Context, req *collabv1.ListCommentsRequest) (*collabv1.ListCommentsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.collab.read", false)
	if err != nil {
		return nil, err
	}
	entityID, err := parseUUIDField("entity_id", req.GetEntityId())
	if err != nil {
		return nil, err
	}
	if err := h.authorizeEntity(ctx, p, req.GetEntityType(), entityID, "read"); err != nil {
		return nil, err
	}
	includeInternal := req.GetIncludeInternal() && (h.entityAuthorizer == nil || canAccessInternalNotes(p))

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListComments(ctx, p.ToTxContext(traceID), req.GetEntityType(), entityID, includeInternal, req.GetLimit())
	if err != nil {
		return nil, err
	}
	items := make([]*collabv1.EntityComment, 0, len(rows))
	for _, r := range rows {
		items = append(items, commentToProto(r))
	}
	return &collabv1.ListCommentsResponse{Items: items}, nil
}

// AddComment creates a comment or threaded reply and pushes SSE + activity entries.
func (h *RPCHandler) AddComment(ctx context.Context, req *collabv1.AddCommentRequest) (*collabv1.AddCommentResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.collab.write", false)
	if err != nil {
		return nil, err
	}
	entityID, err := parseUUIDField("entity_id", req.GetEntityId())
	if err != nil {
		return nil, err
	}
	if err := h.authorizeEntity(ctx, p, req.GetEntityType(), entityID, "write"); err != nil {
		return nil, err
	}
	if req.GetIsInternal() && h.entityAuthorizer != nil && !canAccessInternalNotes(p) {
		return nil, errcontract.PermissionDenied("err.iam.forbidden")
	}
	var parentID uuid.UUID
	if raw := req.GetParentCommentId(); raw != "" {
		parsed, pErr := parseUUIDField("parent_comment_id", raw)
		if pErr != nil {
			return nil, pErr
		}
		parentID = parsed
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	created, err := h.svc.AddComment(ctx, p.ToTxContext(traceID), AddCommentInput{
		EntityType:         req.GetEntityType(),
		EntityID:           entityID,
		ParentCommentID:    parentID,
		AuthorMembershipID: p.MembershipID,
		Body:               req.GetBody(),
		IsInternal:         req.GetIsInternal(),
	})
	if err != nil {
		return nil, err
	}
	return &collabv1.AddCommentResponse{Comment: commentToProto(created)}, nil
}

// DeleteComment soft-deletes a comment by author or moderator.
func (h *RPCHandler) DeleteComment(ctx context.Context, req *collabv1.DeleteCommentRequest) (*collabv1.DeleteCommentResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.collab.write", true)
	if err != nil {
		return nil, err
	}
	commentID, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	if err := h.svc.DeleteComment(ctx, p.ToTxContext(traceID), p, commentID); err != nil {
		return nil, err
	}
	return &collabv1.DeleteCommentResponse{}, nil
}

// ListAttachments returns active attachments linked to (entity_type, entity_id).
func (h *RPCHandler) ListAttachments(ctx context.Context, req *collabv1.ListAttachmentsRequest) (*collabv1.ListAttachmentsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.collab.read", false)
	if err != nil {
		return nil, err
	}
	entityID, err := parseUUIDField("entity_id", req.GetEntityId())
	if err != nil {
		return nil, err
	}
	if err := h.authorizeEntity(ctx, p, req.GetEntityType(), entityID, "read"); err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListAttachments(ctx, p.ToTxContext(traceID), req.GetEntityType(), entityID)
	if err != nil {
		return nil, err
	}
	items := make([]*collabv1.EntityAttachment, 0, len(rows))
	for _, r := range rows {
		items = append(items, attachmentRowToProto(r))
	}
	return &collabv1.ListAttachmentsResponse{Items: items}, nil
}

// AttachFile attaches a clean core.files record to (entity_type, entity_id).
func (h *RPCHandler) AttachFile(ctx context.Context, req *collabv1.AttachFileRequest) (*collabv1.AttachFileResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.collab.write", false)
	if err != nil {
		return nil, err
	}
	entityID, err := parseUUIDField("entity_id", req.GetEntityId())
	if err != nil {
		return nil, err
	}
	if err := h.authorizeEntity(ctx, p, req.GetEntityType(), entityID, "write"); err != nil {
		return nil, err
	}
	fileID, err := parseUUIDField("file_id", req.GetFileId())
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	created, err := h.svc.AttachFile(ctx, p.ToTxContext(traceID), req.GetEntityType(), entityID, fileID, p.MembershipID)
	if err != nil {
		return nil, err
	}
	return &collabv1.AttachFileResponse{Attachment: attachmentModelToProto(created)}, nil
}

// DetachFile soft-deletes an entity attachment link.
func (h *RPCHandler) DetachFile(ctx context.Context, req *collabv1.DetachFileRequest) (*collabv1.DetachFileResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.collab.delete", true)
	if err != nil {
		return nil, err
	}
	attID, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	if err := h.svc.DetachFile(ctx, p.ToTxContext(traceID), attID); err != nil {
		return nil, err
	}
	return &collabv1.DetachFileResponse{}, nil
}

// ListActivities returns the activity timeline for (entity_type, entity_id).
func (h *RPCHandler) ListActivities(ctx context.Context, req *collabv1.ListActivitiesRequest) (*collabv1.ListActivitiesResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.collab.read", false)
	if err != nil {
		return nil, err
	}
	entityID, err := parseUUIDField("entity_id", req.GetEntityId())
	if err != nil {
		return nil, err
	}
	if err := h.authorizeEntity(ctx, p, req.GetEntityType(), entityID, "read"); err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListActivities(ctx, p.ToTxContext(traceID), req.GetEntityType(), entityID, req.GetLimit())
	if err != nil {
		return nil, err
	}
	items := make([]*collabv1.EntityActivity, 0, len(rows))
	for _, r := range rows {
		items = append(items, activityToProto(r))
	}
	return &collabv1.ListActivitiesResponse{Items: items}, nil
}

func (h *RPCHandler) authorizeTenant(ctx context.Context, action string, forbidImpersonation bool) (iam.Principal, error) {
	p := iam.PrincipalFromContext(ctx)
	if !p.Authenticated || p.TenantID == uuid.Nil {
		return iam.Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if forbidImpersonation && p.IsImpersonating() {
		return iam.Principal{}, errcontract.PermissionDenied("err.iam.impersonation_forbidden")
	}

	tenantEnt := iam.NewTenantEntity(p.TenantID, "")
	if err := iam.Authorize(ctx, h.svc.cedar, action, tenantEnt.UID, cedar.EntityMap{tenantEnt.UID: tenantEnt}); err != nil {
		return iam.Principal{}, err
	}
	return p, nil
}

func (h *RPCHandler) authorizeEntity(ctx context.Context, p iam.Principal, entityType string, entityID uuid.UUID, action string) error {
	if h.entityAuthorizer == nil {
		return nil
	}
	return h.entityAuthorizer(ctx, p, entityType, entityID, action)
}

func canAccessInternalNotes(p iam.Principal) bool {
	if p.PrincipalType == txmanager.PrincipalSystem {
		return true
	}
	for _, r := range p.Roles {
		switch r {
		case "admin", "tenant_admin", "super_admin", "supervisor", "agent":
			return true
		}
	}
	return false
}

func parseUUIDField(field, raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: field, Code: "INVALID_UUID", I18NKey: "err.validation.failed",
		})
	}
	return id, nil
}
