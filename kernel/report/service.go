package report

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/notify"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
)

const (
	JobKindReportRun = "core.report.run"

	StatusQueued    = "queued"
	StatusRunning   = "running"
	StatusCompleted = "completed"
	StatusFailed    = "failed"

	defaultListLimit = int32(50)
	maxErrMsgLen     = 512
)

// DataLoaderFunc loads merged template data and tabular rows for a report execution inside tc's transaction.
type DataLoaderFunc func(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, def db.CoreReportDefinition, params map[string]any) (data map[string]any, rows []map[string]any, err error)

// ServiceConfig configures the kernel/report Service.
type ServiceConfig struct {
	TxManager  *txmanager.TxManager
	Storage    *storage.FileService
	Jobs       *jobs.Service
	Notify     *notify.Service
	Cedar      *iam.CedarEngine
	Registry   *DriverRegistry
	DataLoader DataLoaderFunc
	JobQueue   string
	Logger     *slog.Logger
}

// Service manages report definitions, synchronous/asynchronous report runs, and driver execution.
type Service struct {
	txManager  *txmanager.TxManager
	storage    *storage.FileService
	jobs       *jobs.Service
	notify     *notify.Service
	cedar      *iam.CedarEngine
	registry   *DriverRegistry
	dataLoader DataLoaderFunc
	jobQueue   string
	logger     *slog.Logger
}

// NewService validates cfg and initializes the report Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("report: txmanager is required")
	}
	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("report: initialize default cedar engine: %w", err)
		}
	}
	reg := cfg.Registry
	if reg == nil {
		reg = NewDriverRegistry(CSVDriver{}, XLSXDriver{}, NewTypstDriver(nil))
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &Service{
		txManager:  cfg.TxManager,
		storage:    cfg.Storage,
		jobs:       cfg.Jobs,
		notify:     cfg.Notify,
		cedar:      cedarEng,
		registry:   reg,
		dataLoader: cfg.DataLoader,
		jobQueue:   strings.TrimSpace(cfg.JobQueue),
		logger:     logger,
	}, nil
}

// ReportJobArgs carries parameters for the River async report worker.
type ReportJobArgs struct {
	TenantID    string `json:"tenant_id"`
	UserID      string `json:"user_id"`
	ReportRunID string `json:"report_run_id"`
	TraceID     string `json:"trace_id"`
}

// Kind implements river.JobArgs.
func (ReportJobArgs) Kind() string {
	return JobKindReportRun
}

// RegisterWorkers registers the report River worker before jobsSvc.Start.
func (s *Service) RegisterWorkers(jobsSvc *jobs.Service) error {
	if s == nil {
		return errors.New("report: service is required")
	}
	if jobsSvc == nil {
		return errors.New("report: jobs service is required")
	}
	return jobs.RegisterWorker(jobsSvc, &reportWorker{svc: s})
}

type reportWorker struct {
	river.WorkerDefaults[ReportJobArgs]
	svc *Service
}

func (w *reportWorker) Work(ctx context.Context, job *river.Job[ReportJobArgs]) error {
	if w == nil || w.svc == nil {
		return errors.New("report: worker service is nil")
	}
	tenantID, err := uuid.Parse(job.Args.TenantID)
	if err != nil {
		return err
	}
	userID, _ := uuid.Parse(job.Args.UserID)
	runID, err := uuid.Parse(job.Args.ReportRunID)
	if err != nil {
		return err
	}
	tc := txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       obs.ResolveTraceID(job.Args.TraceID, ""),
		PrincipalType: txmanager.PrincipalSystem,
	}
	if userID != uuid.Nil {
		tc.PrincipalType = txmanager.PrincipalUser
	}
	return w.svc.processReportRun(ctx, tc, runID)
}

// UpsertDefinitionInput specifies fields for creating or updating a report definition.
type UpsertDefinitionInput struct {
	ReportKey      string
	Name           string
	EntityType     string
	DefinitionJSON []byte
	IsActive       bool
	GlobalTemplate bool
}

// UpsertDefinition validates definition_json and persists a tenant-scoped (or System global) report definition.
func (s *Service) UpsertDefinition(ctx context.Context, tc txmanager.TxContext, in UpsertDefinitionInput) (db.CoreReportDefinition, error) {
	if s == nil || s.txManager == nil {
		return db.CoreReportDefinition{}, errors.New("report: service is not initialized")
	}
	if in.GlobalTemplate && tc.PrincipalType != txmanager.PrincipalSystem {
		return db.CoreReportDefinition{}, errcontract.PermissionDenied("err.iam.permission_denied")
	}
	key := strings.TrimSpace(in.ReportKey)
	if key == "" {
		return db.CoreReportDefinition{}, fieldValidationErr("report_key", "REQUIRED", "err.validation.required", "report_key is required")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return db.CoreReportDefinition{}, fieldValidationErr("name", "REQUIRED", "err.validation.required", "name is required")
	}
	if _, err := ParseAndValidateDefinition(in.DefinitionJSON); err != nil {
		return db.CoreReportDefinition{}, err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return db.CoreReportDefinition{}, err
	}
	var tenantID uuid.NullUUID
	if !in.GlobalTemplate {
		tenantID = uuid.NullUUID{UUID: tc.TenantID, Valid: true}
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	entityType := strings.TrimSpace(in.EntityType)

	var out db.CoreReportDefinition
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		out, qErr = db.New(tx).UpsertReportDefinition(ctx, db.UpsertReportDefinitionParams{
			ID:             id,
			TenantID:       tenantID,
			ReportKey:      key,
			Name:           name,
			EntityType:     pgtype.Text{String: entityType, Valid: entityType != ""},
			DefinitionJson: in.DefinitionJSON,
			IsActive:       in.IsActive,
			CreatedBy:      actor,
			UpdatedBy:      actor,
		})
		return qErr
	})
	if err != nil {
		return db.CoreReportDefinition{}, fmt.Errorf("report: upsert definition: %w", err)
	}
	return out, nil
}

// GetDefinitionByID loads a report definition visible to tc.TenantID (tenant-owned or global).
func (s *Service) GetDefinitionByID(ctx context.Context, tc txmanager.TxContext, id uuid.UUID) (db.CoreReportDefinition, error) {
	if s == nil || s.txManager == nil {
		return db.CoreReportDefinition{}, errors.New("report: service is not initialized")
	}
	var out db.CoreReportDefinition
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		out, qErr = db.New(tx).GetReportDefinitionByID(ctx, id)
		return qErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.CoreReportDefinition{}, errcontract.NotFound("err.report.definition_not_found")
		}
		return db.CoreReportDefinition{}, err
	}
	return out, nil
}

// GetDefinitionByKey resolves a report definition by key (tenant override takes precedence over global).
func (s *Service) GetDefinitionByKey(ctx context.Context, tc txmanager.TxContext, key string, activeOnly *bool) (db.CoreReportDefinition, error) {
	if s == nil || s.txManager == nil {
		return db.CoreReportDefinition{}, errors.New("report: service is not initialized")
	}
	var active pgtype.Bool
	if activeOnly != nil {
		active = pgtype.Bool{Bool: *activeOnly, Valid: true}
	}
	var out db.CoreReportDefinition
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		out, qErr = db.New(tx).GetReportDefinitionByKey(ctx, db.GetReportDefinitionByKeyParams{
			ReportKey:  strings.TrimSpace(key),
			ActiveOnly: active,
		})
		return qErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.CoreReportDefinition{}, errcontract.NotFound("err.report.definition_not_found")
		}
		return db.CoreReportDefinition{}, err
	}
	return out, nil
}

// ListDefinitions lists report definitions visible to tc.TenantID.
func (s *Service) ListDefinitions(ctx context.Context, tc txmanager.TxContext, entityType string, activeOnly *bool, limit int32) ([]db.CoreReportDefinition, error) {
	if s == nil || s.txManager == nil {
		return nil, errors.New("report: service is not initialized")
	}
	if limit <= 0 || limit > 200 {
		limit = defaultListLimit
	}
	var active pgtype.Bool
	if activeOnly != nil {
		active = pgtype.Bool{Bool: *activeOnly, Valid: true}
	}
	et := strings.TrimSpace(entityType)
	var items []db.CoreReportDefinition
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		items, qErr = db.New(tx).ListReportDefinitions(ctx, db.ListReportDefinitionsParams{
			Limit:      limit,
			EntityType: pgtype.Text{String: et, Valid: et != ""},
			ActiveOnly: active,
		})
		return qErr
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

// DeleteDefinition soft-deletes a tenant-owned report definition.
func (s *Service) DeleteDefinition(ctx context.Context, tc txmanager.TxContext, id uuid.UUID) error {
	if s == nil || s.txManager == nil {
		return errors.New("report: service is not initialized")
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, qErr := db.New(tx).SoftDeleteReportDefinition(ctx, db.SoftDeleteReportDefinitionParams{
			ID:        id,
			UpdatedBy: actor,
		})
		return qErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errcontract.NotFound("err.report.definition_not_found")
		}
		return err
	}
	return nil
}

// RunReportInput specifies parameters for synchronous or asynchronous report execution.
type RunReportInput struct {
	ReportDefinitionID uuid.UUID
	ReportKey          string
	OutputFormat       string
	QueryParamsJSON    []byte
	Async              bool
}

// RunReportResult holds either an async queued ReportRun or synchronous inline output.
type RunReportResult struct {
	Run           db.CoreReportRun
	InlineContent []byte
	ContentType   string
	Filename      string
}

// RunReport executes a report synchronously (returning inline bytes) or queues an async River job.
func (s *Service) RunReport(ctx context.Context, tc txmanager.TxContext, in RunReportInput) (RunReportResult, error) {
	if s == nil || s.txManager == nil {
		return RunReportResult{}, errors.New("report: service is not initialized")
	}
	format := strings.ToLower(strings.TrimSpace(in.OutputFormat))
	drv, ok := s.registry.Get(format)
	if !ok {
		return RunReportResult{}, fieldValidationErr("output_format", "UNSUPPORTED_FORMAT", "err.report.unsupported_format", "unsupported report output_format")
	}

	params, rawParams, err := parseQueryParams(in.QueryParamsJSON)
	if err != nil {
		return RunReportResult{}, err
	}

	def, err := s.resolveDefinition(ctx, tc, in.ReportDefinitionID, in.ReportKey)
	if err != nil {
		return RunReportResult{}, err
	}
	if !def.IsActive {
		return RunReportResult{}, errcontract.ValidationFailed("err.report.definition_inactive", &errv1.FieldErrorInfo{
			Field: "report_definition_id", Code: "INACTIVE_DEFINITION", I18NKey: "err.report.definition_inactive",
		})
	}

	if in.Async {
		return s.enqueueAsyncRun(ctx, tc, def, format, rawParams)
	}

	parsedDef, err := ParseAndValidateDefinition(def.DefinitionJson)
	if err != nil {
		return RunReportResult{}, err
	}

	var data map[string]any
	var rows []map[string]any
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var lErr error
		data, rows, lErr = s.loadData(ctx, tx, tc, def, params)
		return lErr
	})
	if err != nil {
		return RunReportResult{}, err
	}

	content, contentType, err := drv.Render(ctx, RenderInput{
		Definition: parsedDef,
		Data:       data,
		Rows:       rows,
		Params:     params,
		ReportKey:  def.ReportKey,
		Title:      def.Name,
		TraceID:    tc.TraceID,
	})
	if err != nil {
		return RunReportResult{}, err
	}

	return RunReportResult{
		InlineContent: content,
		ContentType:   contentType,
		Filename:      fmt.Sprintf("%s.%s", def.ReportKey, format),
	}, nil
}

func (s *Service) enqueueAsyncRun(ctx context.Context, tc txmanager.TxContext, def db.CoreReportDefinition, format string, rawParams []byte) (RunReportResult, error) {
	if s.jobs == nil || s.storage == nil {
		return RunReportResult{}, errcontract.ServiceUnavailable("err.report.async_unavailable")
	}
	runID, err := uuid.NewV7()
	if err != nil {
		return RunReportResult{}, err
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}

	var created db.CoreReportRun
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		created, qErr = db.New(tx).CreateReportRun(ctx, db.CreateReportRunParams{
			ID:                 runID,
			TenantID:           tc.TenantID,
			ReportDefinitionID: def.ID,
			OutputFormat:       format,
			QueryParamsJson:    rawParams,
			Status:             StatusQueued,
			TraceID:            pgtype.Text{String: tc.TraceID, Valid: tc.TraceID != ""},
			CreatedBy:          actor,
		})
		if qErr != nil {
			return qErr
		}
		_, jErr := s.jobs.EnqueueTx(ctx, tx, ReportJobArgs{
			TenantID:    tc.TenantID.String(),
			UserID:      tc.UserID.String(),
			ReportRunID: created.ID.String(),
			TraceID:     tc.TraceID,
		}, s.insertOpts())
		return jErr
	})
	if err != nil {
		return RunReportResult{}, err
	}
	return RunReportResult{Run: created}, nil
}

func (s *Service) processReportRun(ctx context.Context, tc txmanager.TxContext, runID uuid.UUID) error {
	var run db.CoreReportRun
	var def db.CoreReportDefinition
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		var qErr error
		run, qErr = q.GetReportRunByID(ctx, runID)
		if qErr != nil {
			return qErr
		}
		if _, qErr = q.UpdateReportRunStatus(ctx, db.UpdateReportRunStatusParams{
			ID:     run.ID,
			Status: StatusRunning,
		}); qErr != nil {
			return qErr
		}
		def, qErr = q.GetReportDefinitionByID(ctx, run.ReportDefinitionID)
		return qErr
	})
	if err != nil {
		return err
	}

	failRun := func(cause error) error {
		msg := cause.Error()
		if len(msg) > maxErrMsgLen {
			msg = msg[:maxErrMsgLen]
		}
		_ = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			_, uErr := db.New(tx).UpdateReportRunStatus(ctx, db.UpdateReportRunStatusParams{
				ID:           run.ID,
				Status:       StatusFailed,
				ErrorMessage: pgtype.Text{String: msg, Valid: true},
			})
			return uErr
		})
		return cause
	}

	drv, ok := s.registry.Get(run.OutputFormat)
	if !ok {
		return failRun(fmt.Errorf("report: unsupported format %q", run.OutputFormat))
	}
	parsedDef, err := ParseAndValidateDefinition(def.DefinitionJson)
	if err != nil {
		return failRun(err)
	}
	params, _, err := parseQueryParams(run.QueryParamsJson)
	if err != nil {
		return failRun(err)
	}

	var data map[string]any
	var rows []map[string]any
	if err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var lErr error
		data, rows, lErr = s.loadData(ctx, tx, tc, def, params)
		return lErr
	}); err != nil {
		return failRun(err)
	}

	content, contentType, err := drv.Render(ctx, RenderInput{
		Definition: parsedDef,
		Data:       data,
		Rows:       rows,
		Params:     params,
		ReportKey:  def.ReportKey,
		Title:      def.Name,
		TraceID:    tc.TraceID,
	})
	if err != nil {
		return failRun(err)
	}

	filename := fmt.Sprintf("%s-%s.%s", def.ReportKey, run.ID.String(), run.OutputFormat)
	uploaded, err := s.storage.Upload(ctx, tc, storage.UploadInput{
		Filename: filename,
		MimeType: contentType,
		Reader:   bytes.NewReader(content),
	})
	if err != nil {
		return failRun(err)
	}

	if err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, uErr := db.New(tx).UpdateReportRunStatus(ctx, db.UpdateReportRunStatusParams{
			ID:           run.ID,
			Status:       StatusCompleted,
			OutputFileID: uuid.NullUUID{UUID: uploaded.ID, Valid: true},
		})
		return uErr
	}); err != nil {
		return err
	}

	if s.notify != nil && tc.UserID != uuid.Nil {
		_, _ = s.notify.Send(ctx, tc, notify.SendRequest{
			Channel: notify.ChannelInApp,
			UserID:  uuid.NullUUID{UUID: tc.UserID, Valid: true},
			Title:   fmt.Sprintf("Report ready: %s", def.Name),
			Body:    fmt.Sprintf("Generated %s (%s)", filename, contentType),
		})
	}
	return nil
}

// GetRun loads a single report run by ID inside tc.TenantID.
func (s *Service) GetRun(ctx context.Context, tc txmanager.TxContext, id uuid.UUID) (db.CoreReportRun, error) {
	if s == nil || s.txManager == nil {
		return db.CoreReportRun{}, errors.New("report: service is not initialized")
	}
	var out db.CoreReportRun
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		out, qErr = db.New(tx).GetReportRunByID(ctx, id)
		return qErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return db.CoreReportRun{}, errcontract.NotFound("err.report.run_not_found")
		}
		return db.CoreReportRun{}, err
	}
	return out, nil
}

// ListRuns lists recent report runs inside tc.TenantID.
func (s *Service) ListRuns(ctx context.Context, tc txmanager.TxContext, defID uuid.NullUUID, status string, limit int32) ([]db.CoreReportRun, error) {
	if s == nil || s.txManager == nil {
		return nil, errors.New("report: service is not initialized")
	}
	if limit <= 0 || limit > 200 {
		limit = defaultListLimit
	}
	st := strings.TrimSpace(status)
	var items []db.CoreReportRun
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		items, qErr = db.New(tx).ListReportRuns(ctx, db.ListReportRunsParams{
			Limit:              limit,
			ReportDefinitionID: defID,
			Status:             pgtype.Text{String: st, Valid: st != ""},
		})
		return qErr
	})
	if err != nil {
		return nil, err
	}
	return items, nil
}

func (s *Service) resolveDefinition(ctx context.Context, tc txmanager.TxContext, id uuid.UUID, key string) (db.CoreReportDefinition, error) {
	if id != uuid.Nil {
		return s.GetDefinitionByID(ctx, tc, id)
	}
	if strings.TrimSpace(key) != "" {
		active := true
		return s.GetDefinitionByKey(ctx, tc, key, &active)
	}
	return db.CoreReportDefinition{}, fieldValidationErr("report_definition_id", "REQUIRED", "err.validation.required", "report_definition_id or report_key is required")
}

func (s *Service) loadData(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, def db.CoreReportDefinition, params map[string]any) (map[string]any, []map[string]any, error) {
	if s.dataLoader != nil {
		return s.dataLoader(ctx, tx, tc, def, params)
	}
	var rows []map[string]any
	if rawRows, ok := params["rows"].([]any); ok {
		rows = make([]map[string]any, 0, len(rawRows))
		for _, item := range rawRows {
			if m, ok := item.(map[string]any); ok {
				rows = append(rows, m)
			}
		}
	}
	return params, rows, nil
}

func (s *Service) insertOpts() *river.InsertOpts {
	if s.jobQueue == "" {
		return nil
	}
	return &river.InsertOpts{Queue: s.jobQueue}
}

func parseQueryParams(raw []byte) (map[string]any, []byte, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return map[string]any{}, []byte("{}"), nil
	}
	var m map[string]any
	if err := json.Unmarshal(trimmed, &m); err != nil {
		return nil, nil, fieldValidationErr("query_params_json", "INVALID_JSON", "err.validation.failed", "query_params_json must be a valid JSON object")
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, trimmed, nil
}
