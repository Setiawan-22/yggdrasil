package bulkio

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"

	bulkiov1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/bulkio/v1"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/notify"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	JobKindBulkIO = "core.bulkio.process"

	KindImport = "import"
	KindExport = "export"

	StatusQueued              = "queued"
	StatusRunning             = "running"
	StatusCompleted           = "completed"
	StatusCompletedWithErrors = "completed_with_errors"
	StatusFailed              = "failed"

	defaultListLimit = int32(50)
	maxSampleErrors  = 50
)

var errDryRunRollback = errors.New("bulkio: intentional dry_run rollback")

// RowError describes a single validated row failure reported in core.bulk_jobs
// and uploaded error reports.
type RowError struct {
	RowNumber int32  `json:"row_number"`
	Field     string `json:"field,omitempty"`
	Code      string `json:"code"`
	I18nKey   string `json:"i18n_key"`
	Message   string `json:"message"`
}

// EntityRegistration wires domain-specific import/export callbacks for an entity_type.
type EntityRegistration struct {
	ImportRow  func(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, rowNum int32, row map[string]string) error
	ExportRows func(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, filterJSON string) (headers []string, rows []map[string]string, err error)
}

// ServiceConfig configures asynchronous CSV/XLSX bulk jobs.
type ServiceConfig struct {
	TxManager *txmanager.TxManager
	Storage   *storage.FileService
	Jobs      *jobs.Service
	Notify    *notify.Service
	Cedar     *iam.CedarEngine
	JobQueue  string
	Logger    *slog.Logger
}

// Service orchestrates asynchronous CSV/XLSX imports and exports via River + TxManager.
type Service struct {
	txManager *txmanager.TxManager
	storage   *storage.FileService
	jobs      *jobs.Service
	notify    *notify.Service
	cedar     *iam.CedarEngine
	jobQueue  string
	logger    *slog.Logger

	mu       sync.RWMutex
	entities map[string]EntityRegistration
}

// NewService validates cfg and initializes the bulkio Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("bulkio: txmanager is required")
	}
	if cfg.Storage == nil {
		return nil, errors.New("bulkio: storage service is required")
	}
	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("bulkio: initialize default cedar engine: %w", err)
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &Service{
		txManager: cfg.TxManager,
		storage:   cfg.Storage,
		jobs:      cfg.Jobs,
		notify:    cfg.Notify,
		cedar:     cedarEng,
		jobQueue:  strings.TrimSpace(cfg.JobQueue),
		logger:    logger,
		entities:  make(map[string]EntityRegistration),
	}, nil
}

// RegisterEntity registers import/export callbacks for entityType.
func (s *Service) RegisterEntity(entityType string, reg EntityRegistration) error {
	if s == nil {
		return errors.New("bulkio: service is not initialized")
	}
	key := strings.ToLower(strings.TrimSpace(entityType))
	if key == "" {
		return errors.New("bulkio: entity_type is required")
	}
	s.mu.Lock()
	s.entities[key] = reg
	s.mu.Unlock()
	return nil
}

func (s *Service) lookupEntity(entityType string) (EntityRegistration, bool) {
	key := strings.ToLower(strings.TrimSpace(entityType))
	s.mu.RLock()
	reg, ok := s.entities[key]
	s.mu.RUnlock()
	return reg, ok
}

// BulkJobArgs carries parameters for the River bulk import/export worker.
type BulkJobArgs struct {
	TenantID   string `json:"tenant_id"`
	UserID     string `json:"user_id"`
	BulkJobID  string `json:"bulk_job_id"`
	FilterJSON string `json:"filter_json,omitempty"`
	TraceID    string `json:"trace_id"`
}

// Kind implements river.JobArgs.
func (BulkJobArgs) Kind() string {
	return JobKindBulkIO
}

// RegisterWorkers registers the bulkio River worker before jobsSvc.Start.
func (s *Service) RegisterWorkers(jobsSvc *jobs.Service) error {
	if s == nil {
		return errors.New("bulkio: service is required")
	}
	if jobsSvc == nil {
		return errors.New("bulkio: jobs service is required")
	}
	return jobs.RegisterWorker(jobsSvc, &bulkWorker{svc: s})
}

// StartImport persists a queued import job in core.bulk_jobs and enqueues its
// River worker inside one atomic TxManager transaction.
func (s *Service) StartImport(ctx context.Context, tc txmanager.TxContext, entityType, format string, sourceFileID uuid.UUID, dryRun bool) (db.CoreBulkJob, error) {
	if s == nil || s.txManager == nil {
		return db.CoreBulkJob{}, errors.New("bulkio: service is not initialized")
	}
	if s.jobs == nil {
		return db.CoreBulkJob{}, errcontract.ServiceUnavailable("err.bulkio.jobs_unavailable")
	}
	reg, ok := s.lookupEntity(entityType)
	if !ok || reg.ImportRow == nil {
		return db.CoreBulkJob{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "entity_type", Code: "UNSUPPORTED_ENTITY", I18NKey: "err.bulkio.unsupported_entity",
		})
	}
	if format != FormatCSV && format != FormatXLSX {
		return db.CoreBulkJob{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "format", Code: "UNSUPPORTED_FORMAT", I18NKey: "err.bulkio.unsupported_format",
		})
	}

	jobID, err := uuid.NewV7()
	if err != nil {
		return db.CoreBulkJob{}, err
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}

	var created db.CoreBulkJob
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		fileMeta, fErr := q.GetFileByID(ctx, sourceFileID)
		if fErr != nil {
			if errors.Is(fErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.file.not_found")
			}
			return fErr
		}
		if fileMeta.ScanStatus == storage.ScanStatusQuarantined {
			return errcontract.PermissionDenied("err.file.quarantined")
		}

		var qErr error
		created, qErr = q.CreateBulkJob(ctx, db.CreateBulkJobParams{
			ID:           jobID,
			TenantID:     tc.TenantID,
			JobKind:      KindImport,
			EntityType:   strings.TrimSpace(entityType),
			Format:       format,
			SourceFileID: uuid.NullUUID{UUID: sourceFileID, Valid: true},
			DryRun:       dryRun,
			Status:       StatusQueued,
			TraceID:      pgtype.Text{String: tc.TraceID, Valid: tc.TraceID != ""},
			CreatedBy:    actor,
		})
		if qErr != nil {
			return qErr
		}
		_, jErr := s.jobs.EnqueueTx(ctx, tx, BulkJobArgs{
			TenantID:  tc.TenantID.String(),
			UserID:    tc.UserID.String(),
			BulkJobID: created.ID.String(),
			TraceID:   tc.TraceID,
		}, s.insertOpts())
		return jErr
	})
	if err != nil {
		return db.CoreBulkJob{}, err
	}
	return created, nil
}

// StartExport persists a queued export job in core.bulk_jobs and enqueues its
// River worker inside one atomic TxManager transaction.
func (s *Service) StartExport(ctx context.Context, tc txmanager.TxContext, entityType, format, filterJSON string) (db.CoreBulkJob, error) {
	if s == nil || s.txManager == nil {
		return db.CoreBulkJob{}, errors.New("bulkio: service is not initialized")
	}
	if s.jobs == nil {
		return db.CoreBulkJob{}, errcontract.ServiceUnavailable("err.bulkio.jobs_unavailable")
	}
	reg, ok := s.lookupEntity(entityType)
	if !ok || reg.ExportRows == nil {
		return db.CoreBulkJob{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "entity_type", Code: "UNSUPPORTED_ENTITY", I18NKey: "err.bulkio.unsupported_entity",
		})
	}
	if format != FormatCSV && format != FormatXLSX {
		return db.CoreBulkJob{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "format", Code: "UNSUPPORTED_FORMAT", I18NKey: "err.bulkio.unsupported_format",
		})
	}
	if strings.TrimSpace(filterJSON) != "" && !json.Valid([]byte(filterJSON)) {
		return db.CoreBulkJob{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "filter_json", Code: "INVALID_JSON", I18NKey: "err.validation.invalid_json",
		})
	}

	jobID, err := uuid.NewV7()
	if err != nil {
		return db.CoreBulkJob{}, err
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}

	var created db.CoreBulkJob
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		created, qErr = db.New(tx).CreateBulkJob(ctx, db.CreateBulkJobParams{
			ID:           jobID,
			TenantID:     tc.TenantID,
			JobKind:      KindExport,
			EntityType:   strings.TrimSpace(entityType),
			Format:       format,
			SourceFileID: uuid.NullUUID{},
			DryRun:       false,
			Status:       StatusQueued,
			TraceID:      pgtype.Text{String: tc.TraceID, Valid: tc.TraceID != ""},
			CreatedBy:    actor,
		})
		if qErr != nil {
			return qErr
		}
		_, jErr := s.jobs.EnqueueTx(ctx, tx, BulkJobArgs{
			TenantID:   tc.TenantID.String(),
			UserID:     tc.UserID.String(),
			BulkJobID:  created.ID.String(),
			FilterJSON: strings.TrimSpace(filterJSON),
			TraceID:    tc.TraceID,
		}, s.insertOpts())
		return jErr
	})
	if err != nil {
		return db.CoreBulkJob{}, err
	}
	return created, nil
}

// GetJob loads a bulk job record within tc.TenantID.
func (s *Service) GetJob(ctx context.Context, tc txmanager.TxContext, id uuid.UUID) (db.CoreBulkJob, error) {
	if s == nil || s.txManager == nil {
		return db.CoreBulkJob{}, errors.New("bulkio: service is not initialized")
	}
	var job db.CoreBulkJob
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		job, qErr = db.New(tx).GetBulkJobByID(ctx, id)
		if errors.Is(qErr, pgx.ErrNoRows) {
			return errcontract.NotFound("err.bulkio.job_not_found")
		}
		return qErr
	})
	if err != nil {
		return db.CoreBulkJob{}, err
	}
	return job, nil
}

// ListJobs lists bulk jobs in tc.TenantID with optional entityType/status filters.
func (s *Service) ListJobs(ctx context.Context, tc txmanager.TxContext, entityType, status string, limit int32) ([]db.CoreBulkJob, error) {
	if s == nil || s.txManager == nil {
		return nil, errors.New("bulkio: service is not initialized")
	}
	if limit <= 0 || limit > 200 {
		limit = defaultListLimit
	}
	var etNull, statusNull pgtype.Text
	if et := strings.TrimSpace(entityType); et != "" {
		etNull = pgtype.Text{String: et, Valid: true}
	}
	if st := strings.TrimSpace(status); st != "" {
		statusNull = pgtype.Text{String: st, Valid: true}
	}

	var rows []db.CoreBulkJob
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListBulkJobs(ctx, db.ListBulkJobsParams{
			Limit:      limit,
			EntityType: etNull,
			Status:     statusNull,
		})
		return qErr
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

type bulkWorker struct {
	river.WorkerDefaults[BulkJobArgs]
	svc *Service
}

func (w *bulkWorker) Work(ctx context.Context, job *river.Job[BulkJobArgs]) error {
	tenantID, err := uuid.Parse(strings.TrimSpace(job.Args.TenantID))
	if err != nil || tenantID == uuid.Nil {
		return fmt.Errorf("bulkio: invalid tenant_id %q", job.Args.TenantID)
	}
	userID, err := uuid.Parse(strings.TrimSpace(job.Args.UserID))
	if err != nil || userID == uuid.Nil {
		userID = uuid.MustParse("00000000-0000-0000-0000-000000000001")
	}
	bulkJobID, err := uuid.Parse(strings.TrimSpace(job.Args.BulkJobID))
	if err != nil || bulkJobID == uuid.Nil {
		return fmt.Errorf("bulkio: invalid bulk_job_id %q", job.Args.BulkJobID)
	}

	traceID := obs.ResolveTraceID(job.Args.TraceID, "")
	tc := txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalSystem,
	}

	bj, err := w.svc.GetJob(ctx, tc, bulkJobID)
	if err != nil {
		var ce *errcontract.Error
		if errors.As(err, &ce) && ce.Code == "NOT_FOUND" {
			return nil
		}
		return err
	}

	_ = w.svc.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, uErr := db.New(tx).UpdateBulkJobProgress(ctx, db.UpdateBulkJobProgressParams{
			ID: bj.ID, Status: StatusRunning,
		})
		return uErr
	})

	if bj.JobKind == KindExport {
		return w.svc.executeExport(ctx, tc, bj, job.Args.FilterJSON)
	}
	return w.svc.executeImport(ctx, tc, bj)
}

func (s *Service) executeImport(ctx context.Context, tc txmanager.TxContext, bj db.CoreBulkJob) error {
	reg, ok := s.lookupEntity(bj.EntityType)
	if !ok || reg.ImportRow == nil {
		return s.markFailed(ctx, tc, bj, RowError{RowNumber: 0, Code: "UNSUPPORTED_ENTITY", I18nKey: "err.bulkio.unsupported_entity", Message: "unregistered entity handler"})
	}
	if !bj.SourceFileID.Valid {
		return s.markFailed(ctx, tc, bj, RowError{RowNumber: 0, Code: "MISSING_SOURCE_FILE", I18nKey: "err.validation.required", Message: "source_file_id is required"})
	}

	_, rc, err := s.storage.Download(ctx, tc, bj.SourceFileID.UUID)
	if err != nil {
		return s.markFailed(ctx, tc, bj, RowError{RowNumber: 0, Code: "DOWNLOAD_FAILED", I18nKey: "err.file.not_found", Message: err.Error()})
	}
	defer func() { _ = rc.Close() }()

	var rows []map[string]string
	switch bj.Format {
	case FormatXLSX:
		_, rows, err = ReadXLSX(rc)
	default:
		_, rows, err = ReadCSV(rc)
	}
	if err != nil {
		return s.markFailed(ctx, tc, bj, RowError{RowNumber: 1, Code: "PARSE_ERROR", I18nKey: "err.bulkio.parse_error", Message: err.Error()})
	}

	var (
		rowErrors    []RowError
		successCount int32
	)
	txErr := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		for idx, row := range rows {
			rowNum := int32(idx + 2)
			subTx, spErr := tx.Begin(ctx)
			if spErr != nil {
				return spErr
			}
			impErr := reg.ImportRow(ctx, subTx, tc, rowNum, row)
			if impErr != nil {
				_ = subTx.Rollback(ctx)
				rowErrors = append(rowErrors, normalizeRowErrors(rowNum, impErr)...)
				continue
			}
			if bj.DryRun {
				_ = subTx.Rollback(ctx)
			} else if cmErr := subTx.Commit(ctx); cmErr != nil {
				rowErrors = append(rowErrors, RowError{
					RowNumber: rowNum, Code: "COMMIT_FAILED", I18nKey: "err.system.internal", Message: cmErr.Error(),
				})
				continue
			}
			successCount++
		}
		if bj.DryRun {
			return errDryRunRollback
		}
		return nil
	})
	if txErr != nil && !errors.Is(txErr, errDryRunRollback) {
		return s.markFailed(ctx, tc, bj, RowError{RowNumber: 0, Code: "TX_FAILED", I18nKey: "err.system.internal", Message: txErr.Error()})
	}

	var resultFileNull uuid.NullUUID
	if len(rowErrors) > 0 {
		reportBytes, mErr := json.MarshalIndent(rowErrors, "", "  ")
		if mErr == nil {
			reportFile, uErr := s.storage.Upload(ctx, tc, storage.UploadInput{
				Filename: fmt.Sprintf("bulk-errors-%s.json", bj.ID.String()),
				MimeType: "application/json",
				Reader:   bytes.NewReader(reportBytes),
			})
			if uErr == nil {
				resultFileNull = uuid.NullUUID{UUID: reportFile.ID, Valid: true}
			}
		}
	}

	status := StatusCompleted
	if len(rowErrors) > 0 {
		status = StatusCompletedWithErrors
	}
	sample := rowErrors
	if len(sample) > maxSampleErrors {
		sample = sample[:maxSampleErrors]
	}
	summaryBytes, _ := json.Marshal(sample)

	return s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		completed, qErr := db.New(tx).CompleteBulkJob(ctx, db.CompleteBulkJobParams{
			ID:               bj.ID,
			Status:           status,
			TotalRows:        int32(len(rows)),
			ProcessedRows:    int32(len(rows)),
			SuccessRows:      successCount,
			ErrorRows:        int32(len(rowErrors)),
			ResultFileID:     resultFileNull,
			ErrorSummaryJson: summaryBytes,
		})
		if qErr != nil {
			return qErr
		}
		return s.emitCompletion(ctx, tx, tc, completed)
	})
}

func (s *Service) executeExport(ctx context.Context, tc txmanager.TxContext, bj db.CoreBulkJob, filterJSON string) error {
	reg, ok := s.lookupEntity(bj.EntityType)
	if !ok || reg.ExportRows == nil {
		return s.markFailed(ctx, tc, bj, RowError{RowNumber: 0, Code: "UNSUPPORTED_ENTITY", I18nKey: "err.bulkio.unsupported_entity", Message: "unregistered entity exporter"})
	}

	var (
		headers []string
		rows    []map[string]string
	)
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var eErr error
		headers, rows, eErr = reg.ExportRows(ctx, tx, tc, filterJSON)
		return eErr
	})
	if err != nil {
		return s.markFailed(ctx, tc, bj, RowError{RowNumber: 0, Code: "EXPORT_QUERY_FAILED", I18nKey: "err.system.internal", Message: err.Error()})
	}

	var buf bytes.Buffer
	var filename, mimeType string
	if bj.Format == FormatXLSX {
		filename = fmt.Sprintf("export-%s-%s.xlsx", bj.EntityType, bj.ID.String())
		mimeType = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
		if err := WriteXLSX(&buf, "Export", headers, rows); err != nil {
			return s.markFailed(ctx, tc, bj, RowError{RowNumber: 0, Code: "WRITE_XLSX_FAILED", I18nKey: "err.system.internal", Message: err.Error()})
		}
	} else {
		filename = fmt.Sprintf("export-%s-%s.csv", bj.EntityType, bj.ID.String())
		mimeType = "text/csv"
		if err := WriteCSV(&buf, headers, rows); err != nil {
			return s.markFailed(ctx, tc, bj, RowError{RowNumber: 0, Code: "WRITE_CSV_FAILED", I18nKey: "err.system.internal", Message: err.Error()})
		}
	}

	exportedFile, err := s.storage.Upload(ctx, tc, storage.UploadInput{
		Filename: filename,
		MimeType: mimeType,
		Reader:   bytes.NewReader(buf.Bytes()),
	})
	if err != nil {
		return s.markFailed(ctx, tc, bj, RowError{RowNumber: 0, Code: "UPLOAD_FAILED", I18nKey: "err.system.internal", Message: err.Error()})
	}

	return s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		completed, qErr := db.New(tx).CompleteBulkJob(ctx, db.CompleteBulkJobParams{
			ID:               bj.ID,
			Status:           StatusCompleted,
			TotalRows:        int32(len(rows)),
			ProcessedRows:    int32(len(rows)),
			SuccessRows:      int32(len(rows)),
			ErrorRows:        0,
			ResultFileID:     uuid.NullUUID{UUID: exportedFile.ID, Valid: true},
			ErrorSummaryJson: []byte("[]"),
		})
		if qErr != nil {
			return qErr
		}
		return s.emitCompletion(ctx, tx, tc, completed)
	})
}

func (s *Service) markFailed(ctx context.Context, tc txmanager.TxContext, bj db.CoreBulkJob, rowErr RowError) error {
	summaryBytes, _ := json.Marshal([]RowError{rowErr})
	return s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		completed, qErr := db.New(tx).CompleteBulkJob(ctx, db.CompleteBulkJobParams{
			ID:               bj.ID,
			Status:           StatusFailed,
			TotalRows:        0,
			ProcessedRows:    0,
			SuccessRows:      0,
			ErrorRows:        1,
			ResultFileID:     uuid.NullUUID{},
			ErrorSummaryJson: summaryBytes,
		})
		if qErr != nil {
			return qErr
		}
		return s.emitCompletion(ctx, tx, tc, completed)
	})
}

func (s *Service) emitCompletion(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, bj db.CoreBulkJob) error {
	payload, err := json.Marshal(map[string]any{
		"job_id":       bj.ID.String(),
		"job_kind":     bj.JobKind,
		"entity_type":  bj.EntityType,
		"status":       bj.Status,
		"success_rows": bj.SuccessRows,
		"error_rows":   bj.ErrorRows,
	})
	if err != nil {
		return err
	}
	if _, oErr := outbox.PublishTx(ctx, tx, outbox.Event{
		TenantID:       bj.TenantID,
		Topic:          "bulkio.job.completed",
		IdempotencyKey: fmt.Sprintf("bulkio.completed:%s:%s", bj.ID, bj.Status),
		Payload:        payload,
		TraceID:        tc.TraceID,
	}); oErr != nil {
		return oErr
	}

	if s.notify != nil && tc.UserID != uuid.Nil {
		var recipientMem uuid.NullUUID
		if mem, mErr := db.New(tx).GetTenantMembershipByUserID(ctx, tc.UserID); mErr == nil {
			recipientMem = uuid.NullUUID{UUID: mem.ID, Valid: true}
		}
		if _, nErr := s.notify.EnqueueTx(ctx, tx, tc, notify.SendRequest{
			Channel:               notify.ChannelInApp,
			RecipientMembershipID: recipientMem,
			RecipientAddress:      "user:" + tc.UserID.String(),
			UserID:                uuid.NullUUID{UUID: tc.UserID, Valid: true},
			Title:                 fmt.Sprintf("Bulk %s %s (%s)", bj.JobKind, bj.EntityType, bj.Status),
			Body:                  fmt.Sprintf("Processed %d rows (%d succeeded, %d errors)", bj.ProcessedRows, bj.SuccessRows, bj.ErrorRows),
			Payload:               payload,
		}); nErr != nil {
			return nErr
		}
	}
	return nil
}

func (s *Service) insertOpts() *river.InsertOpts {
	opts := &river.InsertOpts{MaxAttempts: 2}
	if s.jobQueue != "" {
		opts.Queue = s.jobQueue
	}
	return opts
}

func normalizeRowErrors(rowNum int32, err error) []RowError {
	var ce *errcontract.Error
	if errors.As(err, &ce) {
		if len(ce.FieldErrors) > 0 {
			out := make([]RowError, 0, len(ce.FieldErrors))
			for _, fe := range ce.FieldErrors {
				out = append(out, RowError{
					RowNumber: rowNum,
					Field:     fe.GetField(),
					Code:      fe.GetCode(),
					I18nKey:   fe.GetI18NKey(),
					Message:   fmt.Sprintf("%s: %s", fe.GetField(), fe.GetCode()),
				})
			}
			return out
		}
		return []RowError{{
			RowNumber: rowNum,
			Code:      ce.Code,
			I18nKey:   ce.I18nKey,
			Message:   ce.Code,
		}}
	}
	return []RowError{{
		RowNumber: rowNum,
		Code:      "ROW_FAILED",
		I18nKey:   "err.bulkio.row_failed",
		Message:   err.Error(),
	}}
}

func bulkJobToProto(j db.CoreBulkJob) *bulkiov1.BulkJob {
	item := &bulkiov1.BulkJob{
		Id:            j.ID.String(),
		TenantId:      j.TenantID.String(),
		JobKind:       j.JobKind,
		EntityType:    j.EntityType,
		Format:        j.Format,
		DryRun:        j.DryRun,
		Status:        j.Status,
		TotalRows:     j.TotalRows,
		ProcessedRows: j.ProcessedRows,
		SuccessRows:   j.SuccessRows,
		ErrorRows:     j.ErrorRows,
		TraceId:       j.TraceID.String,
		Version:       j.Version,
	}
	if j.SourceFileID.Valid {
		item.SourceFileId = j.SourceFileID.UUID.String()
	}
	if j.ResultFileID.Valid {
		item.ResultFileId = j.ResultFileID.UUID.String()
	}
	if j.CreatedAt.Valid {
		item.CreatedAt = timestamppb.New(j.CreatedAt.Time.UTC())
	}
	if j.UpdatedAt.Valid {
		item.UpdatedAt = timestamppb.New(j.UpdatedAt.Time.UTC())
	}
	var errs []RowError
	if len(j.ErrorSummaryJson) > 0 && json.Unmarshal(j.ErrorSummaryJson, &errs) == nil {
		item.SampleErrors = make([]*bulkiov1.BulkRowError, 0, len(errs))
		for _, e := range errs {
			item.SampleErrors = append(item.SampleErrors, &bulkiov1.BulkRowError{
				RowNumber: e.RowNumber,
				Field:     e.Field,
				Code:      e.Code,
				I18NKey:   e.I18nKey,
				Message:   e.Message,
			})
		}
	}
	return item
}
