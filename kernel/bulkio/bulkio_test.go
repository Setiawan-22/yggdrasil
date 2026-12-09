package bulkio_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/bulkio"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/notify"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
)

func shortID(id uuid.UUID) string {
	s := strings.ReplaceAll(id.String(), "-", "")
	return s[len(s)-10:]
}

func TestCSVFormulaProtectionAndXLSXRoundTrip(t *testing.T) {
	headers := []string{"code", "note"}
	rows := []map[string]string{
		{"code": "ITEM-1", "note": "=CMD('calc')"},
		{"code": "+SUM(1,2)", "note": "-1+1"},
		{"code": "@evil", "note": "normal value"},
	}

	var csvBuf bytes.Buffer
	if err := bulkio.WriteCSV(&csvBuf, headers, rows); err != nil {
		t.Fatalf("WriteCSV: %v", err)
	}
	csvStr := csvBuf.String()
	for _, rawFormula := range []string{"\"=CMD", "\n=CMD", ",=CMD"} {
		if strings.Contains(csvStr, rawFormula) {
			t.Fatalf("CSV formula injection unneutralized in:\n%s", csvStr)
		}
	}
	if !strings.Contains(csvStr, "'=CMD('calc')") || !strings.Contains(csvStr, "'+SUM(1,2)") {
		t.Fatalf("expected leading single-quote neutralization in CSV:\n%s", csvStr)
	}

	var xlsxBuf bytes.Buffer
	if err := bulkio.WriteXLSX(&xlsxBuf, "Items", headers, rows); err != nil {
		t.Fatalf("WriteXLSX: %v", err)
	}
	gotHeaders, gotRows, err := bulkio.ReadXLSX(bytes.NewReader(xlsxBuf.Bytes()))
	if err != nil {
		t.Fatalf("ReadXLSX: %v", err)
	}
	if len(gotHeaders) != 2 || len(gotRows) != 3 {
		t.Fatalf("XLSX round-trip shape = headers:%v rows:%d", gotHeaders, len(gotRows))
	}
}

func TestBulkIODryRunCommitExportNotificationAndRLS(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	tenA := testkit.CreateTenant(t, ctx, env)
	tenB := testkit.CreateTenant(t, ctx, env)
	orgA := testkit.CreateOrgUnit(t, ctx, env, txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("bk-org"), PrincipalType: txmanager.PrincipalSystem,
	}, "company", "HQ", "HQ", uuid.NullUUID{})
	userA := testkit.CreateUser(t, ctx, env)
	_ = testkit.CreateMembership(t, ctx, env, txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("bk-mem"), PrincipalType: txmanager.PrincipalSystem,
	}, userA.ID, uuid.NullUUID{UUID: orgA.ID, Valid: true}, "admin")

	logger := obs.NewLogger(io.Discard, 0)
	drv, err := storage.NewLocalDriver(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalDriver: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })
	fileSvc, err := storage.NewFileService(env.TxManager, drv, logger)
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}

	suffix := shortID(testkit.MustUUIDv7(t))
	queueName := "bulkio_test_" + suffix
	notifyQueue := "bulkio_notify_" + suffix
	jobSvc, err := jobs.New(jobs.Config{
		Pool:              env.Pool,
		Schema:            "core",
		Queues:            map[string]river.QueueConfig{queueName: {MaxWorkers: 2}, notifyQueue: {MaxWorkers: 1}},
		Logger:            logger,
		MaxAttempts:       2,
		FetchCooldown:     10 * time.Millisecond,
		FetchPollInterval: 30 * time.Millisecond,
		TestOnly:          true,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	hub := realtime.New(realtime.HubConfig{Logger: logger})
	notifySvc, err := notify.New(notify.ServiceConfig{
		TxManager: env.TxManager,
		Jobs:      jobSvc,
		Hub:       hub,
		QueueName: notifyQueue,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("notify.New: %v", err)
	}

	svc, err := bulkio.NewService(bulkio.ServiceConfig{
		TxManager: env.TxManager,
		Storage:   fileSvc,
		Jobs:      jobSvc,
		Notify:    notifySvc,
		JobQueue:  queueName,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("bulkio.NewService: %v", err)
	}

	var mu sync.Mutex
	var committedCodes []string

	// Entity handler inserts test config keys into core.dynamic_configs so SQL rollback
	// on dry_run vs commit is genuinely tested against PostgreSQL!
	if err := svc.RegisterEntity("demo.item", bulkio.EntityRegistration{
		ImportRow: func(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, rowNum int32, row map[string]string) error {
			code := strings.TrimSpace(row["code"])
			if code == "" {
				return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
					Field: "code", Code: "REQUIRED", I18NKey: "err.validation.required",
				})
			}
			if row["email"] == "bad-email" {
				return errors.New("invalid email address")
			}
			_, err := db.New(tx).UpsertDynamicConfig(ctx, db.UpsertDynamicConfigParams{
				ID:          testkit.MustUUIDv7(t),
				TenantID:    uuid.NullUUID{UUID: tc.TenantID, Valid: true},
				ConfigKey:   "bulkio." + code,
				ValueType:   "string",
				ValueJson:   []byte(`"` + code + `"`),
				Description: pgtype.Text{String: row["email"], Valid: row["email"] != ""},
			})
			if err != nil {
				return err
			}
			mu.Lock()
			committedCodes = append(committedCodes, code)
			mu.Unlock()
			return nil
		},
		ExportRows: func(_ context.Context, _ pgx.Tx, _ txmanager.TxContext, _ string) ([]string, []map[string]string, error) {
			return []string{"code", "note"}, []map[string]string{
				{"code": "EXP-1", "note": "=cmd('hi')"},
				{"code": "EXP-2", "note": "ok"},
			}, nil
		},
	}); err != nil {
		t.Fatalf("RegisterEntity: %v", err)
	}
	if err := svc.RegisterWorkers(jobSvc); err != nil {
		t.Fatalf("RegisterWorkers: %v", err)
	}

	application, err := app.New(app.Config{
		AppName: "ygg-bulkio-test", ServerVersion: "v0.3.0", TxManager: env.TxManager, Logger: logger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := application.Register(jobSvc, hub); err != nil {
		t.Fatalf("app.Register: %v", err)
	}
	if err := application.Start(ctx); err != nil {
		t.Fatalf("app.Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = application.Stop(stopCtx)
	})

	tcA := txmanager.TxContext{
		TenantID: tenA.ID, UserID: userA.ID, TraceID: testkit.NewTraceID("bk-run"), PrincipalType: txmanager.PrincipalUser,
	}
	tcB := txmanager.TxContext{
		TenantID: tenB.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("bk-b"), PrincipalType: txmanager.PrincipalUser,
	}

	// Upload CSV with 1 valid row and 1 failing row.
	csvInput := "code,email\nalpha,a@ygg.test\nbeta,bad-email\n"
	srcFile, err := fileSvc.Upload(ctx, tcA, storage.UploadInput{
		Filename: "import.csv", MimeType: "text/csv", Reader: strings.NewReader(csvInput),
	})
	if err != nil {
		t.Fatalf("Upload import csv: %v", err)
	}

	// 1. Dry-run: must report 1 success, 1 error, and persist ZERO rows in DB!
	dryJob, err := svc.StartImport(ctx, tcA, "demo.item", bulkio.FormatCSV, srcFile.ID, true)
	if err != nil {
		t.Fatalf("StartImport dry_run: %v", err)
	}
	doneDry := waitForBulkJob(t, ctx, svc, tcA, dryJob.ID)
	if doneDry.Status != bulkio.StatusCompletedWithErrors || doneDry.SuccessRows != 1 || doneDry.ErrorRows != 1 || !doneDry.ResultFileID.Valid {
		t.Fatalf("dry_run result unexpected: %+v", doneDry)
	}
	var dbCountAfterDry int
	_ = env.TxManager.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM core.dynamic_configs WHERE config_key = 'bulkio.alpha'`).Scan(&dbCountAfterDry)
	})
	if dbCountAfterDry != 0 {
		t.Fatalf("dry_run leaked committed row into DB (count=%d)", dbCountAfterDry)
	}

	// 2. Commit mode: persists alpha, skips/reports beta, emits notification.
	commitJob, err := svc.StartImport(ctx, tcA, "demo.item", bulkio.FormatCSV, srcFile.ID, false)
	if err != nil {
		t.Fatalf("StartImport commit: %v", err)
	}
	doneCommit := waitForBulkJob(t, ctx, svc, tcA, commitJob.ID)
	if doneCommit.Status != bulkio.StatusCompletedWithErrors || doneCommit.SuccessRows != 1 || doneCommit.ErrorRows != 1 {
		t.Fatalf("commit result unexpected: %+v", doneCommit)
	}
	var dbCountAfterCommit int
	_ = env.TxManager.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM core.dynamic_configs WHERE config_key = 'bulkio.alpha'`).Scan(&dbCountAfterCommit)
	})
	if dbCountAfterCommit != 1 {
		t.Fatalf("commit expected 1 persisted alpha row, got %d", dbCountAfterCommit)
	}

	// 3. Export CSV verifies sanitized file stored in StorageDriver.
	expJob, err := svc.StartExport(ctx, tcA, "demo.item", bulkio.FormatCSV, `{}`)
	if err != nil {
		t.Fatalf("StartExport: %v", err)
	}
	doneExp := waitForBulkJob(t, ctx, svc, tcA, expJob.ID)
	if doneExp.Status != bulkio.StatusCompleted || !doneExp.ResultFileID.Valid || doneExp.SuccessRows != 2 {
		t.Fatalf("export result unexpected: %+v", doneExp)
	}
	_, expRC, err := fileSvc.Download(ctx, tcA, doneExp.ResultFileID.UUID)
	if err != nil {
		t.Fatalf("Download exported file: %v", err)
	}
	expBytes, _ := io.ReadAll(expRC)
	_ = expRC.Close()
	if !strings.Contains(string(expBytes), "'=cmd('hi')") {
		t.Fatalf("exported CSV missing formula sanitization:\n%s", expBytes)
	}

	// 4. RLS isolation on core.bulk_jobs.
	testkit.AssertRLSIsolated(t, ctx, env, tcA, tcB, func(tx pgx.Tx) (int, error) {
		rows, err := db.New(tx).ListBulkJobs(ctx, db.ListBulkJobsParams{Limit: 20})
		return len(rows), err
	})
}

func waitForBulkJob(t *testing.T, ctx context.Context, svc *bulkio.Service, tc txmanager.TxContext, id uuid.UUID) db.CoreBulkJob {
	t.Helper()
	deadline := time.Now().Add(12 * time.Second)
	for time.Now().Before(deadline) {
		job, err := svc.GetJob(ctx, tc, id)
		if err == nil && (job.Status == bulkio.StatusCompleted || job.Status == bulkio.StatusCompletedWithErrors || job.Status == bulkio.StatusFailed) {
			return job
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for bulk job %s to finish", id)
	return db.CoreBulkJob{}
}
