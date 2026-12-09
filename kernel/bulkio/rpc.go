package bulkio

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	bulkiov1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/bulkio/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/bulkio/v1/bulkiov1connect"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
)

var _ bulkiov1connect.BulkIOServiceHandler = (*RPCHandler)(nil)

// RPCHandlerConfig configures the BulkIOService ConnectRPC handler.
type RPCHandlerConfig struct {
	Service   *Service
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler implements bulkiov1connect.BulkIOServiceHandler and satisfies
// app.Module structurally without importing kernel/app.
type RPCHandler struct {
	svc       *Service
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler constructs a BulkIOService RPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Service == nil {
		return nil, errors.New("bulkio: service is required")
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, fmt.Errorf("bulkio: initialize protovalidate: %w", err)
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
	return "kernel.bulkio"
}

// RegisterRoutes mounts BulkIOService onto ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("bulkio: connect server is required")
	}
	bulkiov1connect.RegisterBulkIOServiceHandler(rpc, h)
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

// StartImport queues an asynchronous CSV/XLSX bulk import job.
func (h *RPCHandler) StartImport(ctx context.Context, req *bulkiov1.StartImportRequest) (*bulkiov1.StartImportResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.bulkio.manage", true)
	if err != nil {
		return nil, err
	}
	sourceID, err := parseUUIDField("source_file_id", req.GetSourceFileId())
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	job, err := h.svc.StartImport(ctx, p.ToTxContext(traceID), req.GetEntityType(), req.GetFormat(), sourceID, req.GetDryRun())
	if err != nil {
		return nil, err
	}
	return &bulkiov1.StartImportResponse{Job: bulkJobToProto(job)}, nil
}

// StartExport queues an asynchronous CSV/XLSX bulk export job.
func (h *RPCHandler) StartExport(ctx context.Context, req *bulkiov1.StartExportRequest) (*bulkiov1.StartExportResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.bulkio.manage", true)
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	job, err := h.svc.StartExport(ctx, p.ToTxContext(traceID), req.GetEntityType(), req.GetFormat(), req.GetFilterJson())
	if err != nil {
		return nil, err
	}
	return &bulkiov1.StartExportResponse{Job: bulkJobToProto(job)}, nil
}

// GetBulkJob loads a single bulk job by ID inside the caller's tenant.
func (h *RPCHandler) GetBulkJob(ctx context.Context, req *bulkiov1.GetBulkJobRequest) (*bulkiov1.GetBulkJobResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.bulkio.read", false)
	if err != nil {
		return nil, err
	}
	jobID, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	job, err := h.svc.GetJob(ctx, p.ToTxContext(traceID), jobID)
	if err != nil {
		return nil, err
	}
	return &bulkiov1.GetBulkJobResponse{Job: bulkJobToProto(job)}, nil
}

// ListBulkJobs lists recent bulk import/export jobs in the caller's tenant.
func (h *RPCHandler) ListBulkJobs(ctx context.Context, req *bulkiov1.ListBulkJobsRequest) (*bulkiov1.ListBulkJobsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.bulkio.read", false)
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListJobs(ctx, p.ToTxContext(traceID), req.GetEntityType(), req.GetStatus(), req.GetLimit())
	if err != nil {
		return nil, err
	}
	items := make([]*bulkiov1.BulkJob, 0, len(rows))
	for _, r := range rows {
		items = append(items, bulkJobToProto(r))
	}
	return &bulkiov1.ListBulkJobsResponse{Items: items}, nil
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
