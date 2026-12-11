package modgrpc

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	modgrpcv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/modgrpc/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/modgrpc/v1/modgrpcv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var _ modgrpcv1connect.ModuleRegistryServiceHandler = (*RPCHandler)(nil)

// RPCHandlerConfig configures the ModuleRegistryService ConnectRPC handler.
type RPCHandlerConfig struct {
	Service   *Service
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler implements modgrpcv1connect.ModuleRegistryServiceHandler and satisfies app.Module.
type RPCHandler struct {
	svc       *Service
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler constructs a ModuleRegistryService RPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Service == nil {
		return nil, errors.New("modgrpc: service is required")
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
func (h *RPCHandler) Name() string { return "kernel.modgrpc" }

// RegisterRoutes mounts ModuleRegistryService onto ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("modgrpc: connect server is required")
	}
	modgrpcv1connect.RegisterModuleRegistryServiceHandler(rpc, h)
	return nil
}

// Start implements app.Module.
func (h *RPCHandler) Start(context.Context) error { return nil }

// Stop implements app.Module.
func (h *RPCHandler) Stop(context.Context) error { return nil }

// RegisterExternalModule registers or updates an out-of-process gRPC module.
func (h *RPCHandler) RegisterExternalModule(ctx context.Context, req *modgrpcv1.RegisterExternalModuleRequest) (*modgrpcv1.RegisterExternalModuleResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeModule(ctx, true)
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	row, err := h.svc.RegisterModule(ctx, traceID, p.UserID, req.GetModuleKey(), req.GetDisplayName(), req.GetEndpointUrl(), req.GetCapabilities(), req.GetAuthSecret())
	if err != nil {
		return nil, err
	}
	return &modgrpcv1.RegisterExternalModuleResponse{Module: moduleToProto(row)}, nil
}

// ListExternalModules lists registered external modules.
func (h *RPCHandler) ListExternalModules(ctx context.Context, _ *modgrpcv1.ListExternalModulesRequest) (*modgrpcv1.ListExternalModulesResponse, error) {
	p, err := h.authorizeModule(ctx, false)
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListModules(ctx, traceID, p.UserID)
	if err != nil {
		return nil, err
	}
	items := make([]*modgrpcv1.ExternalModule, 0, len(rows))
	for _, r := range rows {
		items = append(items, moduleToProto(r))
	}
	return &modgrpcv1.ListExternalModulesResponse{Items: items}, nil
}

// CheckModuleHealth probes an external module's /healthz endpoint.
func (h *RPCHandler) CheckModuleHealth(ctx context.Context, req *modgrpcv1.CheckModuleHealthRequest) (*modgrpcv1.CheckModuleHealthResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeModule(ctx, false)
	if err != nil {
		return nil, err
	}
	modID, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	row, healthy, err := h.svc.CheckHealth(ctx, traceID, p.UserID, modID)
	if err != nil {
		return nil, err
	}
	return &modgrpcv1.CheckModuleHealthResponse{
		Module:  moduleToProto(row),
		Healthy: healthy,
	}, nil
}

// SetModuleStatus enables or disables a registered external module.
func (h *RPCHandler) SetModuleStatus(ctx context.Context, req *modgrpcv1.SetModuleStatusRequest) (*modgrpcv1.SetModuleStatusResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeModule(ctx, true)
	if err != nil {
		return nil, err
	}
	modID, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	row, err := h.svc.SetStatus(ctx, traceID, p.UserID, modID, req.GetStatus())
	if err != nil {
		return nil, err
	}
	return &modgrpcv1.SetModuleStatusResponse{Module: moduleToProto(row)}, nil
}

func (h *RPCHandler) authorizeModule(ctx context.Context, forbidImpersonation bool) (iam.Principal, error) {
	p := iam.PrincipalFromContext(ctx)
	if !p.Authenticated || p.TenantID == uuid.Nil {
		return iam.Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if forbidImpersonation && p.IsImpersonating() {
		return iam.Principal{}, errcontract.PermissionDenied("err.iam.impersonation_forbidden")
	}
	tenantEnt := iam.NewTenantEntity(p.TenantID, "")
	if err := iam.Authorize(ctx, h.svc.cedar, "core.admin.module.manage", tenantEnt.UID, cedar.EntityMap{tenantEnt.UID: tenantEnt}); err != nil {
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

func moduleToProto(r db.CoreExternalModule) *modgrpcv1.ExternalModule {
	out := &modgrpcv1.ExternalModule{
		Id:              r.ID.String(),
		ModuleKey:       r.ModuleKey,
		DisplayName:     r.DisplayName,
		EndpointUrl:     r.EndpointUrl,
		Capabilities:    r.Capabilities,
		Status:          r.Status,
		LastHealthError: r.LastHealthError.String,
		Version:         r.Version,
		CreatedAt:       timestamppb.New(r.CreatedAt.Time),
		UpdatedAt:       timestamppb.New(r.UpdatedAt.Time),
	}
	if r.LastHealthAt.Valid {
		out.LastHealthAt = timestamppb.New(r.LastHealthAt.Time)
	}
	return out
}
