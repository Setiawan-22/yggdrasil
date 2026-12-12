// Package backup implements PostgreSQL backup & restore orchestration with
// SHA-256 verification, retention pruning, StorageDriver archival, and River scheduling.
package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
)

const (
	// JobKindBackupRun identifies the River job that executes a pg_dump backup and uploads to StorageDriver.
	JobKindBackupRun = "core.backup.run"

	defaultPrefix         = "backups/postgres"
	defaultRetentionCount = int32(7)
	defaultListLimit      = int32(50)
)

var systemActorID = uuid.MustParse("00000000-0000-0000-0000-000000000001")

// Runner abstracts pg_dump and pg_restore execution for testability.
type Runner interface {
	Dump(ctx context.Context, dsn, outPath string) (pgVersion string, err error)
	Restore(ctx context.Context, dsn, inPath string) error
}

// ExecRunner invokes local pg_dump and pg_restore binaries without shell interpolation.
type ExecRunner struct {
	DumpBin    string
	RestoreBin string
}

// Dump executes pg_dump -Fc -f <outPath> <dsn>.
func (r ExecRunner) Dump(ctx context.Context, dsn, outPath string) (string, error) {
	bin := strings.TrimSpace(r.DumpBin)
	if bin == "" {
		bin = "pg_dump"
	}
	cmd := exec.CommandContext(ctx, bin, "-Fc", "-f", outPath, dsn)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("backup: pg_dump failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	verOut, err := exec.CommandContext(ctx, bin, "--version").Output()
	if err != nil {
		return "unknown", nil
	}
	return strings.TrimSpace(string(verOut)), nil
}

// Restore executes pg_restore --clean --if-exists --no-owner --dbname=<dsn> <inPath>.
func (r ExecRunner) Restore(ctx context.Context, dsn, inPath string) error {
	bin := strings.TrimSpace(r.RestoreBin)
	if bin == "" {
		bin = "pg_restore"
	}
	cmd := exec.CommandContext(ctx, bin, "--clean", "--if-exists", "--no-owner", "--dbname="+dsn, inPath)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("backup: pg_restore failed: %w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// BackupJobArgs defines the River job payload for asynchronous backup execution.
type BackupJobArgs struct {
	RunID      uuid.UUID `json:"run_id"`
	ScheduleID uuid.UUID `json:"schedule_id,omitempty"`
	TraceID    string    `json:"trace_id,omitempty"`
}

// Kind implements river.JobArgs.
func (BackupJobArgs) Kind() string {
	return JobKindBackupRun
}

// ServiceConfig configures PostgreSQL backup & restore orchestration.
type ServiceConfig struct {
	TxManager *txmanager.TxManager
	Storage   storage.StorageDriver
	Jobs      *jobs.Service
	Cedar     *iam.CedarEngine
	Runner    Runner
	DSN       string
	JobQueue  string
	Logger    *slog.Logger
	Now       func() time.Time
}

// Service manages backup schedules, manual/scheduled backup runs, SHA-256 verification, and restores.
type Service struct {
	txManager *txmanager.TxManager
	storage   storage.StorageDriver
	jobs      *jobs.Service
	cedar     *iam.CedarEngine
	runner    Runner
	dsn       string
	jobQueue  string
	logger    *slog.Logger
	nowFn     func() time.Time
}

// NewService validates cfg and initializes a Backup Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("backup: txmanager is required")
	}
	if cfg.Storage == nil {
		return nil, errors.New("backup: storage driver is required")
	}
	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("backup: initialize default cedar engine: %w", err)
		}
	}
	runner := cfg.Runner
	if runner == nil {
		runner = ExecRunner{}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Service{
		txManager: cfg.TxManager,
		storage:   cfg.Storage,
		jobs:      cfg.Jobs,
		cedar:     cedarEng,
		runner:    runner,
		dsn:       strings.TrimSpace(cfg.DSN),
		jobQueue:  strings.TrimSpace(cfg.JobQueue),
		logger:    logger,
		nowFn:     nowFn,
	}, nil
}

// RegisterWorkers registers the asynchronous backup worker with River.
func (s *Service) RegisterWorkers(jobSvc *jobs.Service) error {
	if jobSvc == nil {
		return nil
	}
	return jobs.RegisterWorker(jobSvc, &backupWorker{svc: s})
}

// UpsertSchedule creates or updates a backup schedule.
func (s *Service) UpsertSchedule(ctx context.Context, traceID string, actorID uuid.UUID, name, cronExpr string, retentionCount int32, prefix string, includeGlobals, isActive bool) (db.CoreBackupSchedule, error) {
	if strings.TrimSpace(name) == "" || strings.TrimSpace(cronExpr) == "" {
		return db.CoreBackupSchedule{}, errcontract.ValidationFailed("err.validation.failed")
	}
	if retentionCount < 1 {
		retentionCount = defaultRetentionCount
	}
	cleanPrefix := strings.Trim(strings.TrimSpace(prefix), "/")
	if cleanPrefix == "" {
		cleanPrefix = defaultPrefix
	}
	if err := storage.ValidateObjectKey(cleanPrefix + "/schedule.dump"); err != nil {
		return db.CoreBackupSchedule{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "storage_prefix", Code: "INVALID_STORAGE_PREFIX", I18NKey: "err.backup.invalid_storage_prefix",
		})
	}
	if actorID == uuid.Nil {
		actorID = systemActorID
	}

	var out db.CoreBackupSchedule
	err := s.txManager.WithinSystemTx(ctx, traceID, actorID, func(tx pgx.Tx) error {
		id, idErr := uuid.NewV7()
		if idErr != nil {
			return idErr
		}
		row, qErr := db.New(tx).UpsertBackupSchedule(ctx, db.UpsertBackupScheduleParams{
			ID:             id,
			Name:           strings.TrimSpace(name),
			CronExpr:       strings.TrimSpace(cronExpr),
			RetentionCount: retentionCount,
			StoragePrefix:  cleanPrefix,
			IncludeGlobals: includeGlobals,
			IsActive:       isActive,
			ActorID:        uuid.NullUUID{UUID: actorID, Valid: true},
		})
		if qErr != nil {
			return qErr
		}
		out = row
		return nil
	})
	return out, err
}

// ListSchedules lists active backup schedules.
func (s *Service) ListSchedules(ctx context.Context, traceID string, actorID uuid.UUID) ([]db.CoreBackupSchedule, error) {
	if actorID == uuid.Nil {
		actorID = systemActorID
	}
	var out []db.CoreBackupSchedule
	err := s.txManager.WithinSystemTx(ctx, traceID, actorID, func(tx pgx.Tx) error {
		rows, qErr := db.New(tx).ListBackupSchedules(ctx)
		if qErr != nil {
			return qErr
		}
		out = rows
		return nil
	})
	return out, err
}

// TriggerBackup queues a manual or scheduled backup run and enqueues its River job.
func (s *Service) TriggerBackup(ctx context.Context, traceID string, actorID, scheduleID uuid.UUID) (db.CoreBackupRun, error) {
	if actorID == uuid.Nil {
		actorID = systemActorID
	}
	triggerKind := "manual"
	if scheduleID != uuid.Nil {
		triggerKind = "scheduled"
	}

	var out db.CoreBackupRun
	err := s.txManager.WithinSystemTx(ctx, traceID, actorID, func(tx pgx.Tx) error {
		runID, idErr := uuid.NewV7()
		if idErr != nil {
			return idErr
		}
		row, qErr := db.New(tx).CreateBackupRun(ctx, db.CreateBackupRunParams{
			ID:          runID,
			ScheduleID:  uuid.NullUUID{UUID: scheduleID, Valid: scheduleID != uuid.Nil},
			TriggerKind: triggerKind,
			ObjectKey:   "",
			TriggeredBy: uuid.NullUUID{UUID: actorID, Valid: true},
		})
		if qErr != nil {
			return qErr
		}
		out = row

		if s.jobs != nil {
			queue := s.jobQueue
			if queue == "" {
				queue = river.QueueDefault
			}
			if _, jErr := s.jobs.EnqueueTx(ctx, tx, BackupJobArgs{
				RunID:      row.ID,
				ScheduleID: scheduleID,
				TraceID:    traceID,
			}, &river.InsertOpts{Queue: queue}); jErr != nil {
				return jErr
			}
		}
		return nil
	})
	return out, err
}

// ListRuns lists recent backup runs.
func (s *Service) ListRuns(ctx context.Context, traceID string, actorID uuid.UUID, status string, limit int32) ([]db.CoreBackupRun, error) {
	if actorID == uuid.Nil {
		actorID = systemActorID
	}
	if limit <= 0 {
		limit = defaultListLimit
	}
	var out []db.CoreBackupRun
	err := s.txManager.WithinSystemTx(ctx, traceID, actorID, func(tx pgx.Tx) error {
		rows, qErr := db.New(tx).ListBackupRuns(ctx, db.ListBackupRunsParams{
			StatusFilter: strings.TrimSpace(status),
			RowLimit:     limit,
		})
		if qErr != nil {
			return qErr
		}
		out = rows
		return nil
	})
	return out, err
}

// ExecuteRun performs a backup dump, computes SHA-256, uploads to StorageDriver,
// marks the run completed, and prunes runs beyond retentionCount.
func (s *Service) ExecuteRun(ctx context.Context, traceID string, runID, scheduleID uuid.UUID) (db.CoreBackupRun, error) {
	if s.dsn == "" {
		return db.CoreBackupRun{}, errors.New("backup: database DSN is not configured")
	}

	prefix := defaultPrefix
	retention := defaultRetentionCount

	if err := s.txManager.WithinSystemTx(ctx, traceID, systemActorID, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, mErr := q.MarkBackupRunRunning(ctx, runID); mErr != nil {
			return mErr
		}
		if scheduleID != uuid.Nil {
			if sched, sErr := q.GetBackupScheduleByID(ctx, scheduleID); sErr == nil {
				if p := strings.Trim(strings.TrimSpace(sched.StoragePrefix), "/"); p != "" {
					prefix = p
				}
				if sched.RetentionCount > 0 {
					retention = sched.RetentionCount
				}
			}
		}
		return nil
	}); err != nil {
		return db.CoreBackupRun{}, err
	}

	tmpDir, err := os.MkdirTemp("", "ygg-backup-*")
	if err != nil {
		return db.CoreBackupRun{}, err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	dumpPath := filepath.Join(tmpDir, runID.String()+".dump")
	pgVersion, dumpErr := s.runner.Dump(ctx, s.dsn, dumpPath)
	if dumpErr != nil {
		_ = s.failRun(ctx, traceID, runID, dumpErr.Error())
		return db.CoreBackupRun{}, dumpErr
	}

	sumHex, sizeBytes, hashErr := hashFileSHA256(dumpPath)
	if hashErr != nil {
		_ = s.failRun(ctx, traceID, runID, hashErr.Error())
		return db.CoreBackupRun{}, hashErr
	}

	objectKey := fmt.Sprintf("%s/%s-%s.dump", prefix, s.nowFn().UTC().Format("20060102-150405"), runID.String())
	if err := storage.ValidateObjectKey(objectKey); err != nil {
		_ = s.failRun(ctx, traceID, runID, err.Error())
		return db.CoreBackupRun{}, err
	}

	f, err := os.Open(dumpPath)
	if err != nil {
		_ = s.failRun(ctx, traceID, runID, err.Error())
		return db.CoreBackupRun{}, err
	}
	_, putErr := s.storage.Put(ctx, objectKey, f)
	_ = f.Close()
	if putErr != nil {
		_ = s.failRun(ctx, traceID, runID, putErr.Error())
		return db.CoreBackupRun{}, putErr
	}

	var completed db.CoreBackupRun
	if err := s.txManager.WithinSystemTx(ctx, traceID, systemActorID, func(tx pgx.Tx) error {
		row, cErr := db.New(tx).CompleteBackupRun(ctx, db.CompleteBackupRunParams{
			ID:             runID,
			ObjectKey:      objectKey,
			SizeBytes:      sizeBytes,
			Sha256Checksum: sumHex,
			PgVersion:      pgVersion,
		})
		if cErr != nil {
			return cErr
		}
		completed = row
		return nil
	}); err != nil {
		return db.CoreBackupRun{}, err
	}

	_ = s.pruneOldRuns(ctx, traceID, retention)
	return completed, nil
}

// RestoreBackup verifies the archive SHA-256 checksum and invokes Runner.Restore.
func (s *Service) RestoreBackup(ctx context.Context, traceID string, actorID, runID uuid.UUID, objectKey, expectedSHA256 string, confirm bool) (string, error) {
	if !confirm {
		return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "confirm", Code: "CONFIRM_REQUIRED", I18NKey: "err.backup.confirm_required",
		})
	}
	if s.dsn == "" {
		return "", errors.New("backup: database DSN is not configured")
	}
	if actorID == uuid.Nil {
		actorID = systemActorID
	}

	resolvedKey := strings.TrimSpace(objectKey)
	resolvedSHA := strings.ToLower(strings.TrimSpace(expectedSHA256))

	if err := s.txManager.WithinSystemTx(ctx, traceID, actorID, func(tx pgx.Tx) error {
		q := db.New(tx)
		if runID != uuid.Nil {
			run, err := q.GetBackupRunByID(ctx, runID)
			if err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					s.logger.WarnContext(ctx, "restore backup run not found", "run_id", runID.String())
					return errcontract.NotFound("err.backup.run_not_found").WithCause(err)
				}
				return err
			}
			if run.Status != "completed" || run.ObjectKey == "" {
				return errcontract.ValidationFailed("err.backup.run_not_completed")
			}
			resolvedKey = run.ObjectKey
			if resolvedSHA == "" {
				resolvedSHA = run.Sha256Checksum
			}
			return nil
		}
		if resolvedKey != "" && resolvedSHA == "" {
			if run, err := q.GetBackupRunByObjectKey(ctx, resolvedKey); err == nil {
				resolvedSHA = run.Sha256Checksum
			}
		}
		if resolvedSHA == "" {
			return errcontract.ValidationFailed("err.backup.checksum_required", &errv1.FieldErrorInfo{
				Field: "expected_sha256", Code: "CHECKSUM_REQUIRED", I18NKey: "err.backup.checksum_required",
			})
		}
		return nil
	}); err != nil {
		return "", err
	}

	if err := storage.ValidateObjectKey(resolvedKey); err != nil {
		return "", err
	}
	rc, err := s.storage.Get(ctx, resolvedKey)
	if err != nil {
		s.logger.WarnContext(ctx, "restore backup archive not found", "run_id", runID.String(), "object_key", resolvedKey, "error", err)
		return "", errcontract.NotFound("err.backup.archive_not_found").WithCause(fmt.Errorf("key=%s: %w", resolvedKey, err))
	}
	defer func() { _ = rc.Close() }()

	tmpDir, err := os.MkdirTemp("", "ygg-restore-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	inPath := filepath.Join(tmpDir, "restore.dump")
	outFile, err := os.Create(inPath)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	_, copyErr := io.Copy(io.MultiWriter(outFile, h), rc)
	closeErr := outFile.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}

	actualSHA := hex.EncodeToString(h.Sum(nil))
	if resolvedSHA != "" && !strings.EqualFold(actualSHA, resolvedSHA) {
		return "", errcontract.ValidationFailed("err.backup.checksum_mismatch", &errv1.FieldErrorInfo{
			Field: "expected_sha256", Code: "CHECKSUM_MISMATCH", I18NKey: "err.backup.checksum_mismatch",
		})
	}

	if err := s.runner.Restore(ctx, s.dsn, inPath); err != nil {
		return "", err
	}
	return actualSHA, nil
}

func (s *Service) pruneOldRuns(ctx context.Context, traceID string, keepCount int32) error {
	var toDelete []db.CoreBackupRun
	if err := s.txManager.WithinSystemTx(ctx, traceID, systemActorID, func(tx pgx.Tx) error {
		rows, err := db.New(tx).ListCompletedBackupRunsOldest(ctx, keepCount)
		if err != nil {
			return err
		}
		toDelete = rows
		return nil
	}); err != nil {
		return err
	}
	for _, r := range toDelete {
		if dErr := s.txManager.WithinSystemTx(ctx, traceID, systemActorID, func(tx pgx.Tx) error {
			return db.New(tx).DeleteBackupRun(ctx, r.ID)
		}); dErr == nil {
			_ = s.storage.Delete(ctx, r.ObjectKey)
		}
	}
	return nil
}

func (s *Service) failRun(ctx context.Context, traceID string, runID uuid.UUID, msg string) error {
	return s.txManager.WithinSystemTx(ctx, traceID, systemActorID, func(tx pgx.Tx) error {
		_, err := db.New(tx).FailBackupRun(ctx, db.FailBackupRunParams{
			ID:           runID,
			ErrorMessage: pgtype.Text{String: msg, Valid: msg != ""},
		})
		return err
	})
}

type backupWorker struct {
	river.WorkerDefaults[BackupJobArgs]
	svc *Service
}

func (w *backupWorker) Work(ctx context.Context, job *river.Job[BackupJobArgs]) error {
	if w == nil || w.svc == nil {
		return errors.New("backup: worker service is nil")
	}
	_, err := w.svc.ExecuteRun(ctx, job.Args.TraceID, job.Args.RunID, job.Args.ScheduleID)
	return err
}

func hashFileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
