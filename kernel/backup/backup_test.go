package backup_test

import (
	"context"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	backupv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/backup/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/backup/v1/backupv1connect"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/backup"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/riverqueue/river"
)

type fakeRunner struct {
	dumpCalls    atomic.Int32
	restoreCalls atomic.Int32
}

func (f *fakeRunner) Dump(_ context.Context, _ string, outPath string) (string, error) {
	n := f.dumpCalls.Add(1)
	if err := os.WriteFile(outPath, []byte("PGDMP-TEST-"+string(rune('0'+n))), 0o600); err != nil {
		return "", err
	}
	return "pg_dump (PostgreSQL) 17.0", nil
}

func (f *fakeRunner) Restore(_ context.Context, _ string, inPath string) error {
	if _, err := os.ReadFile(inPath); err != nil {
		return err
	}
	f.restoreCalls.Add(1)
	return nil
}

func TestBackupScheduleRunChecksumRetentionRestoreAndRBAC(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	logger := obs.NewLogger(os.Stderr, slog.LevelWarn)
	_ = io.Discard

	ten := testkit.CreateTenant(t, ctx, env)
	sysCtx := txmanager.TxContext{
		TenantID: ten.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("bkp-sys"), PrincipalType: txmanager.PrincipalSystem,
	}
	org := testkit.CreateOrgUnit(t, ctx, env, sysCtx, "company", "HQ", "HQ", uuid.NullUUID{})

	superAdmin := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	testkit.CreateMembership(t, ctx, env, sysCtx, superAdmin.ID, uuid.NullUUID{UUID: org.ID, Valid: true}, "super_admin")

	tenantAdmin := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	testkit.CreateMembership(t, ctx, env, sysCtx, tenantAdmin.ID, uuid.NullUUID{UUID: org.ID, Valid: true}, "admin")

	drv, err := storage.NewLocalDriver(t.TempDir())
	if err != nil {
		t.Fatalf("NewLocalDriver: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })

	queueName := "bkp_" + uuid.NewString()[:8]
	jobSvc, err := jobs.New(jobs.Config{
		Pool: env.Pool,
		Queues: map[string]river.QueueConfig{
			queueName: {MaxWorkers: 2},
		},
		Logger:            logger,
		FetchCooldown:     10 * time.Millisecond,
		FetchPollInterval: 20 * time.Millisecond,
		TestOnly:          true,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	runner := &fakeRunner{}
	svc, err := backup.NewService(backup.ServiceConfig{
		TxManager: env.TxManager,
		Storage:   drv,
		Jobs:      jobSvc,
		Runner:    runner,
		DSN:       env.DSN,
		JobQueue:  queueName,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("backup.NewService: %v", err)
	}
	if err := svc.RegisterWorkers(jobSvc); err != nil {
		t.Fatalf("RegisterWorkers: %v", err)
	}

	rpcHandler, err := backup.NewRPCHandler(backup.RPCHandlerConfig{Service: svc, Logger: logger})
	if err != nil {
		t.Fatalf("NewRPCHandler: %v", err)
	}

	jwtSecret := []byte("ygg-backup-test-jwt-secret-key!!")
	authCfg := &iam.AuthConfig{TxManager: env.TxManager, JWTSecret: jwtSecret, Logger: logger}
	authSvc, _ := iam.NewAuthService(iam.AuthServiceConfig{TxManager: env.TxManager, JWTSecret: jwtSecret, Logger: logger})
	application, err := app.New(app.Config{
		AppName:       "ygg-backup-test",
		ServerVersion: "v0.4.0",
		TxManager:     env.TxManager,
		AuthConfig:    authCfg,
		AuthService:   authSvc,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := application.Register(jobSvc, rpcHandler); err != nil {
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

	h, err := application.Handler()
	if err != nil {
		t.Fatalf("application.Handler: %v", err)
	}
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)

	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	authClient := iamv1connect.NewAuthServiceClient(connect.NewClient(transport))
	bkpClient := backupv1connect.NewBackupServiceClient(connect.NewClient(transport))

	login := func(email string) string {
		res, lErr := authClient.Login(ctx, &iamv1.LoginRequest{Email: email, Password: "Yggdrasil-T3st!"})
		if lErr != nil {
			t.Fatalf("Login(%s): %v", email, lErr)
		}
		return res.GetAccessToken()
	}
	tokSuper := login(superAdmin.Email)
	tokAdmin := login(tenantAdmin.Email)

	withBearer := func(tok string) context.Context {
		c, call := connect.NewClientContext(ctx)
		call.RequestHeader().Set("Authorization", "Bearer "+tok)
		return c
	}

	// 1. Tenant admin (non-super_admin) must be denied.
	if _, err := bkpClient.ListBackupSchedules(withBearer(tokAdmin), &backupv1.ListBackupSchedulesRequest{}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("expected PermissionDenied for non-super_admin, got %v", err)
	}

	// 2. Super admin creates a schedule (retention=1) and triggers 2 backups -> prunes oldest.
	schedResp, err := bkpClient.UpsertBackupSchedule(withBearer(tokSuper), &backupv1.UpsertBackupScheduleRequest{
		Name:           "nightly-core",
		CronExpr:       "0 2 * * *",
		RetentionCount: 1,
		StoragePrefix:  "backups/nightly",
		IsActive:       true,
	})
	if err != nil {
		t.Fatalf("UpsertBackupSchedule: %v", err)
	}
	schedID := schedResp.GetSchedule().GetId()

	var latestRun *backupv1.BackupRun
	for i := 0; i < 2; i++ {
		trig, tErr := bkpClient.TriggerBackup(withBearer(tokSuper), &backupv1.TriggerBackupRequest{ScheduleId: schedID})
		if tErr != nil {
			t.Fatalf("TriggerBackup #%d: %v", i, tErr)
		}
		runID := trig.GetRun().GetId()

		deadline := time.Now().Add(5 * time.Second)
		completed := false
		for time.Now().Before(deadline) {
			runsResp, rErr := bkpClient.ListBackupRuns(withBearer(tokSuper), &backupv1.ListBackupRunsRequest{})
			if rErr == nil {
				for _, r := range runsResp.GetItems() {
					if r.GetId() == runID && r.GetStatus() == "completed" {
						latestRun = r
						completed = true
						break
					}
				}
			}
			if completed {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
		if !completed {
			t.Fatalf("backup run #%d did not complete within 5s", i)
		}
	}

	if latestRun.GetSha256Checksum() == "" || !strings.HasPrefix(latestRun.GetObjectKey(), "backups/nightly/") {
		t.Fatalf("unexpected completed run metadata: %+v", latestRun)
	}

	// Wait for retention pruning to keep only 1 run and re-read latestRun.
	pruneDeadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(pruneDeadline) {
		runsResp, rErr := bkpClient.ListBackupRuns(withBearer(tokSuper), &backupv1.ListBackupRunsRequest{})
		if rErr == nil && len(runsResp.GetItems()) == 1 {
			latestRun = runsResp.GetItems()[0]
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 3. RestoreBackup: requires confirm=true, rejects bad checksum, succeeds with matching checksum.
	if _, err := bkpClient.RestoreBackup(withBearer(tokSuper), &backupv1.RestoreBackupRequest{
		RunId:   latestRun.GetId(),
		Confirm: false,
	}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("expected InvalidArgument when confirm=false, got %v", err)
	}

	if _, err := bkpClient.RestoreBackup(withBearer(tokSuper), &backupv1.RestoreBackupRequest{
		RunId:          latestRun.GetId(),
		ExpectedSha256: strings.Repeat("0", 64),
		Confirm:        true,
	}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("expected InvalidArgument on checksum mismatch, got %v", err)
	}

	restResp, err := bkpClient.RestoreBackup(withBearer(tokSuper), &backupv1.RestoreBackupRequest{
		RunId:   latestRun.GetId(),
		Confirm: true,
	})
	if err != nil || !restResp.GetRestored() || restResp.GetVerifiedSha256() != latestRun.GetSha256Checksum() {
		t.Fatalf("RestoreBackup: resp=%+v err=%v", restResp, err)
	}
	if runner.restoreCalls.Load() != 1 {
		t.Fatalf("expected restoreCalls=1, got %d", runner.restoreCalls.Load())
	}

	// 4. Reject path-traversal storage_prefix and unverified object_key restore without expected_sha256.
	if _, err := bkpClient.UpsertBackupSchedule(withBearer(tokSuper), &backupv1.UpsertBackupScheduleRequest{
		Name:          "bad-prefix",
		CronExpr:      "0 2 * * *",
		StoragePrefix: "../../escape",
		IsActive:      true,
	}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("expected InvalidArgument for traversal storage_prefix, got %v", err)
	}

	if _, err := bkpClient.RestoreBackup(withBearer(tokSuper), &backupv1.RestoreBackupRequest{
		ObjectKey: "backups/untracked.dump",
		Confirm:   true,
	}); connect.CodeOf(err) != connect.CodeInvalidArgument {
		t.Fatalf("expected InvalidArgument when object_key has no recorded checksum and expected_sha256 is empty, got %v", err)
	}
}
