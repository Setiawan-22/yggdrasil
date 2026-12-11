package backup

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	backupv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/backup/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/backup/v1/backupv1connect"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var _ backupv1connect.BackupServiceHandler = (*RPCHandler)(nil)

// RPCHandlerConfig configures the BackupService ConnectRPC handler.
type RPCHandlerConfig struct {
	Service   *Service
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler implements backupv1connect.BackupServiceHandler and satisfies app.Module.
type RPCHandler struct {
	svc       *Service
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler constructs a BackupService RPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Service == nil {
		return nil, errors.New("backup: service is required")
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
func (h *RPCHandler) Name() string { return "kernel.backup" }

// RegisterRoutes mounts BackupService onto ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("backup: connect server is required")
	}
	backupv1connect.RegisterBackupServiceHandler(rpc, h)
	return nil
}

// Start implements app.Module.
func (h *RPCHandler) Start(context.Context) error { return nil }

// Stop implements app.Module.
func (h *RPCHandler) Stop(context.Context) error { return nil }

// UpsertBackupSchedule creates or updates a backup schedule.
func (h *RPCHandler) UpsertBackupSchedule(ctx context.Context, req *backupv1.UpsertBackupScheduleRequest) (*backupv1.UpsertBackupScheduleResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeBackup(ctx, true)
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	row, err := h.svc.UpsertSchedule(ctx, traceID, p.UserID, req.GetName(), req.GetCronExpr(), req.GetRetentionCount(), req.GetStoragePrefix(), req.GetIncludeGlobals(), req.GetIsActive())
	if err != nil {
		return nil, err
	}
	return &backupv1.UpsertBackupScheduleResponse{Schedule: scheduleToProto(row)}, nil
}

// ListBackupSchedules lists backup schedules.
func (h *RPCHandler) ListBackupSchedules(ctx context.Context, _ *backupv1.ListBackupSchedulesRequest) (*backupv1.ListBackupSchedulesResponse, error) {
	p, err := h.authorizeBackup(ctx, false)
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListSchedules(ctx, traceID, p.UserID)
	if err != nil {
		return nil, err
	}
	items := make([]*backupv1.BackupSchedule, 0, len(rows))
	for _, r := range rows {
		items = append(items, scheduleToProto(r))
	}
	return &backupv1.ListBackupSchedulesResponse{Items: items}, nil
}

// TriggerBackup queues an immediate backup run.
func (h *RPCHandler) TriggerBackup(ctx context.Context, req *backupv1.TriggerBackupRequest) (*backupv1.TriggerBackupResponse, error) {
	if req == nil {
		req = &backupv1.TriggerBackupRequest{}
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeBackup(ctx, true)
	if err != nil {
		return nil, err
	}
	var schedID uuid.UUID
	if raw := req.GetScheduleId(); raw != "" {
		id, pErr := uuid.Parse(raw)
		if pErr != nil || id == uuid.Nil {
			return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field: "schedule_id", Code: "INVALID_UUID", I18NKey: "err.validation.failed",
			})
		}
		schedID = id
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	row, err := h.svc.TriggerBackup(ctx, traceID, p.UserID, schedID)
	if err != nil {
		return nil, err
	}
	return &backupv1.TriggerBackupResponse{Run: runToProto(row)}, nil
}

// ListBackupRuns lists backup run history.
func (h *RPCHandler) ListBackupRuns(ctx context.Context, req *backupv1.ListBackupRunsRequest) (*backupv1.ListBackupRunsResponse, error) {
	if req == nil {
		req = &backupv1.ListBackupRunsRequest{}
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeBackup(ctx, false)
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListRuns(ctx, traceID, p.UserID, req.GetStatus(), req.GetLimit())
	if err != nil {
		return nil, err
	}
	items := make([]*backupv1.BackupRun, 0, len(rows))
	for _, r := range rows {
		items = append(items, runToProto(r))
	}
	return &backupv1.ListBackupRunsResponse{Items: items}, nil
}

// RestoreBackup verifies SHA-256 checksum and restores a backup archive.
func (h *RPCHandler) RestoreBackup(ctx context.Context, req *backupv1.RestoreBackupRequest) (*backupv1.RestoreBackupResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeBackup(ctx, true)
	if err != nil {
		return nil, err
	}
	var runID uuid.UUID
	if raw := req.GetRunId(); raw != "" {
		id, pErr := uuid.Parse(raw)
		if pErr != nil || id == uuid.Nil {
			return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field: "run_id", Code: "INVALID_UUID", I18NKey: "err.validation.failed",
			})
		}
		runID = id
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	verifiedSHA, err := h.svc.RestoreBackup(ctx, traceID, p.UserID, runID, req.GetObjectKey(), req.GetExpectedSha256(), req.GetConfirm())
	if err != nil {
		return nil, err
	}
	return &backupv1.RestoreBackupResponse{
		Restored:       true,
		VerifiedSha256: verifiedSHA,
	}, nil
}

func (h *RPCHandler) authorizeBackup(ctx context.Context, forbidImpersonation bool) (iam.Principal, error) {
	p := iam.PrincipalFromContext(ctx)
	if !p.Authenticated || p.TenantID == uuid.Nil {
		return iam.Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if forbidImpersonation && p.IsImpersonating() {
		return iam.Principal{}, errcontract.PermissionDenied("err.iam.impersonation_forbidden")
	}
	tenantEnt := iam.NewTenantEntity(p.TenantID, "")
	if err := iam.Authorize(ctx, h.svc.cedar, "core.admin.backup.manage", tenantEnt.UID, cedar.EntityMap{tenantEnt.UID: tenantEnt}); err != nil {
		return iam.Principal{}, err
	}
	return p, nil
}

func scheduleToProto(r db.CoreBackupSchedule) *backupv1.BackupSchedule {
	return &backupv1.BackupSchedule{
		Id:             r.ID.String(),
		Name:           r.Name,
		CronExpr:       r.CronExpr,
		RetentionCount: r.RetentionCount,
		StoragePrefix:  r.StoragePrefix,
		IncludeGlobals: r.IncludeGlobals,
		IsActive:       r.IsActive,
		Version:        r.Version,
		CreatedAt:      timestamppb.New(r.CreatedAt.Time),
		UpdatedAt:      timestamppb.New(r.UpdatedAt.Time),
	}
}

func runToProto(r db.CoreBackupRun) *backupv1.BackupRun {
	out := &backupv1.BackupRun{
		Id:             r.ID.String(),
		TriggerKind:    r.TriggerKind,
		Status:         r.Status,
		ObjectKey:      r.ObjectKey,
		SizeBytes:      r.SizeBytes,
		Sha256Checksum: r.Sha256Checksum,
		PgVersion:      r.PgVersion,
		ErrorMessage:   r.ErrorMessage.String,
		Version:        r.Version,
		CreatedAt:      timestamppb.New(r.CreatedAt.Time),
	}
	if r.ScheduleID.Valid {
		out.ScheduleId = r.ScheduleID.UUID.String()
	}
	if r.StartedAt.Valid {
		out.StartedAt = timestamppb.New(r.StartedAt.Time)
	}
	if r.FinishedAt.Valid {
		out.FinishedAt = timestamppb.New(r.FinishedAt.Time)
	}
	return out
}
