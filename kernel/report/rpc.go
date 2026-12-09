package report

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	reportv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/report/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/report/v1/reportv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/barcode"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var _ reportv1connect.ReportServiceHandler = (*RPCHandler)(nil)

// RPCHandlerConfig configures the ReportService ConnectRPC handler.
type RPCHandlerConfig struct {
	Service   *Service
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler implements reportv1connect.ReportServiceHandler and satisfies
// app.Module structurally without importing kernel/app.
type RPCHandler struct {
	svc       *Service
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler constructs a ReportService RPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Service == nil {
		return nil, errors.New("report: service is required")
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, fmt.Errorf("report: initialize protovalidate: %w", err)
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
	return "kernel.report"
}

// RegisterRoutes mounts ReportService onto ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("report: connect server is required")
	}
	reportv1connect.RegisterReportServiceHandler(rpc, h)
	return nil
}

// Start implements app.Module.
func (h *RPCHandler) Start(context.Context) error { return nil }

// Stop implements app.Module.
func (h *RPCHandler) Stop(context.Context) error { return nil }

// ListReportDefinitions lists tenant-visible report definitions.
func (h *RPCHandler) ListReportDefinitions(ctx context.Context, req *reportv1.ListReportDefinitionsRequest) (*reportv1.ListReportDefinitionsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.report.read", false)
	if err != nil {
		return nil, err
	}
	var activeOnly *bool
	if req.ActiveOnly != nil {
		v := req.GetActiveOnly()
		activeOnly = &v
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListDefinitions(ctx, p.ToTxContext(traceID), req.GetEntityType(), activeOnly, req.GetLimit())
	if err != nil {
		return nil, err
	}
	items := make([]*reportv1.ReportDefinition, 0, len(rows))
	for _, r := range rows {
		items = append(items, definitionToProto(r))
	}
	return &reportv1.ListReportDefinitionsResponse{Items: items}, nil
}

// GetReportDefinition loads a report definition by id or report_key.
func (h *RPCHandler) GetReportDefinition(ctx context.Context, req *reportv1.GetReportDefinitionRequest) (*reportv1.GetReportDefinitionResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.report.read", false)
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	tc := p.ToTxContext(traceID)

	var def db.CoreReportDefinition
	if req.GetId() != "" {
		id, pErr := parseUUIDField("id", req.GetId())
		if pErr != nil {
			return nil, pErr
		}
		def, err = h.svc.GetDefinitionByID(ctx, tc, id)
	} else if req.GetReportKey() != "" {
		var activeOnly *bool
		if req.ActiveOnly != nil {
			v := req.GetActiveOnly()
			activeOnly = &v
		}
		def, err = h.svc.GetDefinitionByKey(ctx, tc, req.GetReportKey(), activeOnly)
	} else {
		return nil, fieldValidationErr("id", "REQUIRED", "err.validation.required", "id or report_key is required")
	}
	if err != nil {
		return nil, err
	}
	return &reportv1.GetReportDefinitionResponse{Definition: definitionToProto(def)}, nil
}

// UpsertReportDefinition creates or updates a tenant-scoped report definition.
func (h *RPCHandler) UpsertReportDefinition(ctx context.Context, req *reportv1.UpsertReportDefinitionRequest) (*reportv1.UpsertReportDefinitionResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.report.manage", true)
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	def, err := h.svc.UpsertDefinition(ctx, p.ToTxContext(traceID), UpsertDefinitionInput{
		ReportKey:      req.GetReportKey(),
		Name:           req.GetName(),
		EntityType:     req.GetEntityType(),
		DefinitionJSON: []byte(req.GetDefinitionJson()),
		IsActive:       req.GetIsActive(),
	})
	if err != nil {
		return nil, err
	}
	return &reportv1.UpsertReportDefinitionResponse{Definition: definitionToProto(def)}, nil
}

// DeleteReportDefinition soft-deletes a tenant-owned report definition.
func (h *RPCHandler) DeleteReportDefinition(ctx context.Context, req *reportv1.DeleteReportDefinitionRequest) (*reportv1.DeleteReportDefinitionResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.report.manage", true)
	if err != nil {
		return nil, err
	}
	id, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	if err := h.svc.DeleteDefinition(ctx, p.ToTxContext(traceID), id); err != nil {
		return nil, err
	}
	return &reportv1.DeleteReportDefinitionResponse{Deleted: true}, nil
}

// RunReport executes a report synchronously or queues an async report run.
func (h *RPCHandler) RunReport(ctx context.Context, req *reportv1.RunReportRequest) (*reportv1.RunReportResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.report.run", false)
	if err != nil {
		return nil, err
	}

	var defID uuid.UUID
	if req.GetReportDefinitionId() != "" {
		defID, err = parseUUIDField("report_definition_id", req.GetReportDefinitionId())
		if err != nil {
			return nil, err
		}
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	res, err := h.svc.RunReport(ctx, p.ToTxContext(traceID), RunReportInput{
		ReportDefinitionID: defID,
		ReportKey:          req.GetReportKey(),
		OutputFormat:       req.GetOutputFormat(),
		QueryParamsJSON:    []byte(req.GetQueryParamsJson()),
		Async:              req.GetAsync(),
	})
	if err != nil {
		return nil, err
	}
	resp := &reportv1.RunReportResponse{
		InlineContent: res.InlineContent,
		ContentType:   res.ContentType,
		Filename:      res.Filename,
	}
	if res.Run.ID != uuid.Nil {
		resp.Run = runToProto(res.Run)
	}
	return resp, nil
}

// GetReportRun loads a report run by ID in the caller's tenant.
func (h *RPCHandler) GetReportRun(ctx context.Context, req *reportv1.GetReportRunRequest) (*reportv1.GetReportRunResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.report.read", false)
	if err != nil {
		return nil, err
	}
	id, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	run, err := h.svc.GetRun(ctx, p.ToTxContext(traceID), id)
	if err != nil {
		return nil, err
	}
	return &reportv1.GetReportRunResponse{Run: runToProto(run)}, nil
}

// ListReportRuns lists recent report runs in the caller's tenant.
func (h *RPCHandler) ListReportRuns(ctx context.Context, req *reportv1.ListReportRunsRequest) (*reportv1.ListReportRunsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.report.read", false)
	if err != nil {
		return nil, err
	}

	var defID uuid.NullUUID
	if req.GetReportDefinitionId() != "" {
		parsed, pErr := parseUUIDField("report_definition_id", req.GetReportDefinitionId())
		if pErr != nil {
			return nil, pErr
		}
		defID = uuid.NullUUID{UUID: parsed, Valid: true}
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListRuns(ctx, p.ToTxContext(traceID), defID, req.GetStatus(), req.GetLimit())
	if err != nil {
		return nil, err
	}
	items := make([]*reportv1.ReportRun, 0, len(rows))
	for _, r := range rows {
		items = append(items, runToProto(r))
	}
	return &reportv1.ListReportRunsResponse{Items: items}, nil
}

// RenderBarcode renders a 1D or 2D barcode as SVG or PNG.
func (h *RPCHandler) RenderBarcode(ctx context.Context, req *reportv1.RenderBarcodeRequest) (*reportv1.RenderBarcodeResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	if _, err := h.authorizeTenant(ctx, "core.barcode.render", false); err != nil {
		return nil, err
	}

	opts := barcode.Options{
		Width:  int(req.GetWidth()),
		Height: int(req.GetHeight()),
		Margin: int(req.GetMargin()),
	}
	f := barcode.Format(req.GetFormat())

	switch req.GetOutput() {
	case "svg":
		data, err := barcode.RenderSVG(f, req.GetContent(), opts)
		if err != nil {
			return nil, err
		}
		return &reportv1.RenderBarcodeResponse{
			Data:        data,
			ContentType: "image/svg+xml",
		}, nil
	case "png":
		data, err := barcode.RenderPNG(f, req.GetContent(), opts)
		if err != nil {
			return nil, err
		}
		return &reportv1.RenderBarcodeResponse{
			Data:        data,
			ContentType: "image/png",
		}, nil
	default:
		return nil, fieldValidationErr("output", "UNSUPPORTED_OUTPUT", "err.validation.failed", "output must be svg or png")
	}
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

func definitionToProto(d db.CoreReportDefinition) *reportv1.ReportDefinition {
	var tenantID string
	if d.TenantID.Valid {
		tenantID = d.TenantID.UUID.String()
	}
	return &reportv1.ReportDefinition{
		Id:             d.ID.String(),
		TenantId:       tenantID,
		ReportKey:      d.ReportKey,
		Name:           d.Name,
		EntityType:     d.EntityType.String,
		DefinitionJson: string(d.DefinitionJson),
		IsActive:       d.IsActive,
		Version:        d.Version,
		CreatedAt:      timestamppb.New(d.CreatedAt.Time),
		UpdatedAt:      timestamppb.New(d.UpdatedAt.Time),
	}
}

func runToProto(r db.CoreReportRun) *reportv1.ReportRun {
	var outputFileID string
	if r.OutputFileID.Valid {
		outputFileID = r.OutputFileID.UUID.String()
	}
	return &reportv1.ReportRun{
		Id:                 r.ID.String(),
		TenantId:           r.TenantID.String(),
		ReportDefinitionId: r.ReportDefinitionID.String(),
		OutputFormat:       r.OutputFormat,
		QueryParamsJson:    string(r.QueryParamsJson),
		OutputFileId:       outputFileID,
		Status:             r.Status,
		ErrorMessage:       r.ErrorMessage.String,
		TraceId:            r.TraceID.String,
		Version:            r.Version,
		CreatedAt:          timestamppb.New(r.CreatedAt.Time),
		UpdatedAt:          timestamppb.New(r.UpdatedAt.Time),
	}
}
