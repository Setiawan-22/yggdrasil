package privacy

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	privacyv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/privacy/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/privacy/v1/privacyv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var _ privacyv1connect.PrivacyServiceHandler = (*RPCHandler)(nil)

// RPCHandlerConfig configures the PrivacyService ConnectRPC handler.
type RPCHandlerConfig struct {
	Service   *Service
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler implements privacyv1connect.PrivacyServiceHandler and satisfies
// app.Module structurally without importing kernel/app.
type RPCHandler struct {
	svc       *Service
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler constructs a PrivacyService RPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Service == nil {
		return nil, errors.New("privacy: service is required")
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
	return "kernel.privacy"
}

// RegisterRoutes mounts PrivacyService onto ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("privacy: connect server is required")
	}
	privacyv1connect.RegisterPrivacyServiceHandler(rpc, h)
	return nil
}

// Start implements app.Module.
func (h *RPCHandler) Start(context.Context) error { return nil }

// Stop implements app.Module.
func (h *RPCHandler) Stop(context.Context) error { return nil }

// UpsertRetentionPolicy creates or updates a data retention policy.
func (h *RPCHandler) UpsertRetentionPolicy(ctx context.Context, req *privacyv1.UpsertRetentionPolicyRequest) (*privacyv1.UpsertRetentionPolicyResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.privacy.manage", true)
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	row, err := h.svc.UpsertRetentionPolicy(ctx, p.ToTxContext(traceID), req.GetEntityType(), req.GetRetentionDays(), req.GetAction(), req.GetIsActive())
	if err != nil {
		return nil, err
	}
	return &privacyv1.UpsertRetentionPolicyResponse{Policy: policyToProto(row)}, nil
}

// ListRetentionPolicies lists retention policies for the caller's tenant.
func (h *RPCHandler) ListRetentionPolicies(ctx context.Context, req *privacyv1.ListRetentionPoliciesRequest) (*privacyv1.ListRetentionPoliciesResponse, error) {
	if req == nil {
		req = &privacyv1.ListRetentionPoliciesRequest{}
	}
	p, err := h.authorizeTenant(ctx, "core.privacy.read", false)
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListRetentionPolicies(ctx, p.ToTxContext(traceID))
	if err != nil {
		return nil, err
	}
	items := make([]*privacyv1.RetentionPolicy, 0, len(rows))
	for _, r := range rows {
		items = append(items, policyToProto(r))
	}
	return &privacyv1.ListRetentionPoliciesResponse{Items: items}, nil
}

// RequestErasure creates a UU PDP erasure request.
func (h *RPCHandler) RequestErasure(ctx context.Context, req *privacyv1.RequestErasureRequest) (*privacyv1.RequestErasureResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.privacy.manage", true)
	if err != nil {
		return nil, err
	}
	subjectID, err := parseUUIDField("subject_id", req.GetSubjectId())
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	row, err := h.svc.RequestErasure(ctx, p.ToTxContext(traceID), req.GetSubjectType(), subjectID, req.GetReason())
	if err != nil {
		return nil, err
	}
	return &privacyv1.RequestErasureResponse{Request: erasureToProto(row)}, nil
}

// ApproveErasure approves a pending UU PDP erasure request and enqueues execution.
func (h *RPCHandler) ApproveErasure(ctx context.Context, req *privacyv1.ApproveErasureRequest) (*privacyv1.ApproveErasureResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.privacy.manage", true)
	if err != nil {
		return nil, err
	}
	reqID, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	row, err := h.svc.ApproveErasure(ctx, p.ToTxContext(traceID), reqID)
	if err != nil {
		return nil, err
	}
	return &privacyv1.ApproveErasureResponse{Request: erasureToProto(row)}, nil
}

// ListErasureRequests lists UU PDP erasure requests for the caller's tenant.
func (h *RPCHandler) ListErasureRequests(ctx context.Context, req *privacyv1.ListErasureRequestsRequest) (*privacyv1.ListErasureRequestsResponse, error) {
	if req == nil {
		req = &privacyv1.ListErasureRequestsRequest{}
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.privacy.read", false)
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListErasureRequests(ctx, p.ToTxContext(traceID), req.GetStatus(), req.GetLimit())
	if err != nil {
		return nil, err
	}
	items := make([]*privacyv1.ErasureRequest, 0, len(rows))
	for _, r := range rows {
		items = append(items, erasureToProto(r))
	}
	return &privacyv1.ListErasureRequestsResponse{Items: items}, nil
}

// CryptoShredSubject immediately shreds the PII key ring for a subject.
func (h *RPCHandler) CryptoShredSubject(ctx context.Context, req *privacyv1.CryptoShredSubjectRequest) (*privacyv1.CryptoShredSubjectResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.privacy.manage", true)
	if err != nil {
		return nil, err
	}
	subjectID, err := parseUUIDField("subject_id", req.GetSubjectId())
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	shreddedAt, err := h.svc.CryptoShredSubject(ctx, p.ToTxContext(traceID), req.GetSubjectType(), subjectID)
	if err != nil {
		return nil, err
	}
	return &privacyv1.CryptoShredSubjectResponse{
		Shredded:   true,
		ShreddedAt: timestamppb.New(shreddedAt),
	}, nil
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

func parseUUIDField(field, raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: field, Code: "INVALID_UUID", I18NKey: "err.validation.failed",
		})
	}
	return id, nil
}

func policyToProto(r db.CoreDataRetentionPolicy) *privacyv1.RetentionPolicy {
	return &privacyv1.RetentionPolicy{
		Id:            r.ID.String(),
		TenantId:      r.TenantID.String(),
		EntityType:    r.EntityType,
		RetentionDays: r.RetentionDays,
		Action:        r.Action,
		IsActive:      r.IsActive,
		Version:       r.Version,
		CreatedAt:     timestamppb.New(r.CreatedAt.Time),
		UpdatedAt:     timestamppb.New(r.UpdatedAt.Time),
	}
}

func erasureToProto(r db.CoreErasureRequest) *privacyv1.ErasureRequest {
	out := &privacyv1.ErasureRequest{
		Id:           r.ID.String(),
		TenantId:     r.TenantID.String(),
		SubjectType:  r.SubjectType,
		SubjectId:    r.SubjectID.String(),
		Reason:       r.Reason,
		Status:       r.Status,
		ErrorMessage: r.ErrorMessage.String,
		Version:      r.Version,
		CreatedAt:    timestamppb.New(r.CreatedAt.Time),
		UpdatedAt:    timestamppb.New(r.UpdatedAt.Time),
	}
	if r.RequestedBy.Valid {
		out.RequestedBy = r.RequestedBy.UUID.String()
	}
	if r.ApprovedBy.Valid {
		out.ApprovedBy = r.ApprovedBy.UUID.String()
	}
	if r.CompletedAt.Valid {
		out.CompletedAt = timestamppb.New(r.CompletedAt.Time)
	}
	return out
}
