package tenant

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	tenantv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/tenant/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/tenant/v1/tenantv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
)

var _ tenantv1connect.TenantServiceHandler = (*RPCHandler)(nil)

// RPCHandlerConfig configures the TenantService ConnectRPC module.
type RPCHandlerConfig struct {
	Service   *Service
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler implements tenantv1connect.TenantServiceHandler and satisfies app.Module
// structurally without importing kernel/app.
type RPCHandler struct {
	svc       *Service
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler constructs a TenantService RPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Service == nil {
		return nil, errors.New("tenant: service is required")
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, fmt.Errorf("tenant: initialize protovalidate: %w", err)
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
	return "kernel.tenant"
}

// RegisterRoutes mounts TenantService onto ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("tenant: connect server is required")
	}
	tenantv1connect.RegisterTenantServiceHandler(rpc, h)
	return nil
}

// Start implements app.Module.
func (h *RPCHandler) Start(context.Context) error {
	return nil
}

// Stop releases HA subscriptions held by the tenant service.
func (h *RPCHandler) Stop(context.Context) error {
	if h != nil && h.svc != nil {
		h.svc.Close()
	}
	return nil
}

// ProvisionTenant atomically provisions a new tenant workspace.
func (h *RPCHandler) ProvisionTenant(ctx context.Context, req *tenantv1.ProvisionTenantRequest) (*tenantv1.ProvisionTenantResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p, err := h.authorizeAction(ctx, "core.tenant.provision", uuid.Nil, true)
	if err != nil {
		return nil, err
	}

	res, err := h.svc.ProvisionTenant(ctx, p, ProvisionInput{
		Slug:             req.GetSlug(),
		Name:             req.GetName(),
		RootOrgUnitCode:  req.GetRootOrgUnitCode(),
		RootOrgUnitName:  req.GetRootOrgUnitName(),
		AdminEmail:       req.GetAdminEmail(),
		AdminDisplayName: req.GetAdminDisplayName(),
		AdminPassword:    req.GetAdminPassword(),
		ThemeTokensJSON:  req.GetThemeTokensJson(),
	})
	if err != nil {
		return nil, err
	}

	return &tenantv1.ProvisionTenantResponse{
		Tenant:            tenantToProto(res.Tenant),
		RootOrgUnitId:     res.RootOrgUnitID.String(),
		AdminUserId:       uuidOrEmpty(res.AdminUserID),
		AdminMembershipId: uuidOrEmpty(res.AdminMembershipID),
	}, nil
}

// SuspendTenant transitions a tenant to suspended status.
func (h *RPCHandler) SuspendTenant(ctx context.Context, req *tenantv1.SuspendTenantRequest) (*tenantv1.SuspendTenantResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	targetTenantID, err := parseTenantIDField(req.GetTenantId())
	if err != nil {
		return nil, err
	}
	p, err := h.authorizeAction(ctx, "core.tenant.manage", targetTenantID, true)
	if err != nil {
		return nil, err
	}

	updated, err := h.svc.SuspendTenant(ctx, p, targetTenantID, req.GetReason())
	if err != nil {
		return nil, err
	}
	return &tenantv1.SuspendTenantResponse{Tenant: tenantToProto(updated)}, nil
}

// ResumeTenant restores a suspended tenant back to active status.
func (h *RPCHandler) ResumeTenant(ctx context.Context, req *tenantv1.ResumeTenantRequest) (*tenantv1.ResumeTenantResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	targetTenantID, err := parseTenantIDField(req.GetTenantId())
	if err != nil {
		return nil, err
	}
	p, err := h.authorizeAction(ctx, "core.tenant.manage", targetTenantID, true)
	if err != nil {
		return nil, err
	}

	updated, err := h.svc.ResumeTenant(ctx, p, targetTenantID)
	if err != nil {
		return nil, err
	}
	return &tenantv1.ResumeTenantResponse{Tenant: tenantToProto(updated)}, nil
}

// ExportTenantArchive enqueues an async redacted tenant ZIP archive job.
func (h *RPCHandler) ExportTenantArchive(ctx context.Context, req *tenantv1.ExportTenantArchiveRequest) (*tenantv1.ExportTenantArchiveResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	targetTenantID := p.TenantID
	if raw := req.GetTenantId(); raw != "" {
		parsed, err := parseTenantIDField(raw)
		if err != nil {
			return nil, err
		}
		targetTenantID = parsed
	}

	authorizedPrincipal, err := h.authorizeAction(ctx, "core.tenant.manage", targetTenantID, false)
	if err != nil {
		return nil, err
	}

	jobID, err := h.svc.ExportTenantArchive(ctx, authorizedPrincipal, targetTenantID)
	if err != nil {
		return nil, err
	}
	return &tenantv1.ExportTenantArchiveResponse{
		JobId:  jobID,
		Status: "queued",
	}, nil
}

// PurgeTenant schedules soft-deletion & purge for a suspended tenant.
func (h *RPCHandler) PurgeTenant(ctx context.Context, req *tenantv1.PurgeTenantRequest) (*tenantv1.PurgeTenantResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	targetTenantID, err := parseTenantIDField(req.GetTenantId())
	if err != nil {
		return nil, err
	}
	p, err := h.authorizeAction(ctx, "core.tenant.manage", targetTenantID, true)
	if err != nil {
		return nil, err
	}

	updated, err := h.svc.PurgeTenant(ctx, p, targetTenantID, req.GetConfirmationSlug(), req.GetDelayHours())
	if err != nil {
		return nil, err
	}
	return &tenantv1.PurgeTenantResponse{Tenant: tenantToProto(updated)}, nil
}

// GetUsageSummary returns configured quotas and current usage counters for caller's tenant.
func (h *RPCHandler) GetUsageSummary(ctx context.Context, req *tenantv1.GetUsageSummaryRequest) (*tenantv1.GetUsageSummaryResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p, err := h.authorizeAction(ctx, "core.tenant.quota.read", uuid.Nil, false)
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	summary, err := h.svc.GetUsageSummary(ctx, p.ToTxContext(traceID), req.GetPeriodKey())
	if err != nil {
		return nil, err
	}

	quotas := make([]*tenantv1.QuotaRule, 0, len(summary.Quotas))
	for _, q := range summary.Quotas {
		quotas = append(quotas, quotaToProto(q))
	}
	return &tenantv1.GetUsageSummaryResponse{
		TenantId:  summary.TenantID.String(),
		PeriodKey: summary.PeriodKey,
		Quotas:    quotas,
		Metrics:   summary.Metrics,
	}, nil
}

// UpsertTenantQuota creates or updates a quota limit for caller's tenant.
func (h *RPCHandler) UpsertTenantQuota(ctx context.Context, req *tenantv1.UpsertTenantQuotaRequest) (*tenantv1.UpsertTenantQuotaResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p, err := h.authorizeAction(ctx, "core.tenant.quota.manage", uuid.Nil, true)
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	saved, err := h.svc.UpsertQuota(
		ctx,
		p.ToTxContext(traceID),
		req.GetMetricKey(),
		req.GetSoftLimit(),
		req.GetHardLimit(),
		req.GetPeriod(),
	)
	if err != nil {
		return nil, err
	}
	return &tenantv1.UpsertTenantQuotaResponse{Quota: quotaToProto(saved)}, nil
}

func (h *RPCHandler) authorizeAction(ctx context.Context, action string, resourceTenantID uuid.UUID, forbidImpersonation bool) (iam.Principal, error) {
	p := iam.PrincipalFromContext(ctx)
	if !p.Authenticated {
		return iam.Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if forbidImpersonation && p.IsImpersonating() {
		return iam.Principal{}, errcontract.PermissionDenied("err.iam.impersonation_forbidden")
	}

	target := resourceTenantID
	if target == uuid.Nil {
		target = p.TenantID
	}
	if target == uuid.Nil {
		return iam.Principal{}, errcontract.PermissionDenied("err.iam.forbidden")
	}

	tenantEnt := iam.NewTenantEntity(target, "")
	if err := iam.Authorize(ctx, h.svc.cedar, action, tenantEnt.UID, cedar.EntityMap{tenantEnt.UID: tenantEnt}); err != nil {
		return iam.Principal{}, err
	}
	return p, nil
}

func parseTenantIDField(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "tenant_id", Code: "INVALID_UUID", I18NKey: "err.validation.failed",
		})
	}
	return id, nil
}
