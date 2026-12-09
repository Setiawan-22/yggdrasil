package tenant_test

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	tenantv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/tenant/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/tenant/v1/tenantv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/seeder"
	"github.com/Setiawan-22/yggdrasil/kernel/tenant"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/proto"
)

func shortID(id uuid.UUID) string {
	s := strings.ReplaceAll(id.String(), "-", "")
	return s[len(s)-10:]
}

func TestTenantQuotaAndUsageRLSIsolation(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	tA := testkit.CreateTenant(t, ctx, env)
	tB := testkit.CreateTenant(t, ctx, env)

	svc, err := tenant.NewService(tenant.ServiceConfig{
		TxManager: env.TxManager,
		Logger:    obs.NewLogger(io.Discard, 0),
	})
	if err != nil {
		t.Fatalf("tenant.NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	tcA := txmanager.TxContext{
		TenantID:      tA.ID,
		UserID:        testkit.MustUUIDv7(t),
		TraceID:       testkit.NewTraceID("rls-a"),
		PrincipalType: txmanager.PrincipalUser,
	}
	tcB := txmanager.TxContext{
		TenantID:      tB.ID,
		UserID:        testkit.MustUUIDv7(t),
		TraceID:       testkit.NewTraceID("rls-b"),
		PrincipalType: txmanager.PrincipalUser,
	}

	if _, err := svc.UpsertQuota(ctx, tcA, tenant.MetricAPIRequests, 50, 100, tenant.PeriodMonthly); err != nil {
		t.Fatalf("UpsertQuota A: %v", err)
	}
	if err := svc.RecordUsage(ctx, tcA, tenant.MetricAPIRequests, 3); err != nil {
		t.Fatalf("RecordUsage A: %v", err)
	}

	testkit.AssertRLSIsolated(t, ctx, env, tcA, tcB, func(tx pgx.Tx) (int, error) {
		rows, err := db.New(tx).ListTenantQuotas(ctx)
		return len(rows), err
	})
	testkit.AssertRLSIsolated(t, ctx, env, tcA, tcB, func(tx pgx.Tx) (int, error) {
		var n int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM core.tenant_usage_metrics`).Scan(&n)
		return n, err
	})
}

func TestProvisionTenantAtomicAndRollback(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	seedRunner, err := seeder.New(env.TxManager, obs.NewLogger(io.Discard, 0))
	if err != nil {
		t.Fatalf("seeder.New: %v", err)
	}

	failErr := errors.New("boom seeder failure")
	failingSvc, err := tenant.NewService(tenant.ServiceConfig{
		TxManager: env.TxManager,
		Seeder:    seedRunner,
		TenantSeeds: []seeder.Seed{{
			Key:          "tenant.fail.seed",
			TenantScoped: true,
			Checksum:     seeder.ChecksumBytes([]byte("fail")),
			Run: func(context.Context, pgx.Tx) error {
				return failErr
			},
		}},
		Logger: obs.NewLogger(io.Discard, 0),
	})
	if err != nil {
		t.Fatalf("tenant.NewService(failing): %v", err)
	}
	t.Cleanup(failingSvc.Close)

	superAdmin := iam.Principal{
		UserID:        testkit.MustUUIDv7(t),
		PrincipalType: txmanager.PrincipalUser,
		Roles:         []string{"super_admin"},
		Authenticated: true,
	}

	rollbackSlug := "rb-" + shortID(testkit.MustUUIDv7(t))
	if _, err := failingSvc.ProvisionTenant(ctx, superAdmin, tenant.ProvisionInput{
		Slug:             rollbackSlug,
		Name:             "Rollback Corp",
		AdminEmail:       rollbackSlug + "@ygg.test",
		AdminDisplayName: "Admin RB",
		AdminPassword:    "Yggdrasil-T3st!",
	}); !errors.Is(err, failErr) {
		t.Fatalf("expected failing seeder error %v, got %v", failErr, err)
	}

	// Verify rollback left zero tenant rows in core.tenants.
	var slugCount int
	if err := env.TxManager.WithinSystemTx(ctx, testkit.NewTraceID("chk-rb"), uuid.Nil, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT count(*) FROM core.tenants WHERE slug = $1`, rollbackSlug).Scan(&slugCount)
	}); err != nil {
		t.Fatalf("query core.tenants after rollback: %v", err)
	}
	if slugCount != 0 {
		t.Fatalf("expected 0 tenant rows after rollback, got %d", slugCount)
	}

	// Happy path with tenant seed + admin membership + default quotas + outbox.
	okSeedRan := false
	okSvc, err := tenant.NewService(tenant.ServiceConfig{
		TxManager: env.TxManager,
		Seeder:    seedRunner,
		TenantSeeds: []seeder.Seed{{
			Key:          "tenant.ok.seed." + shortID(testkit.MustUUIDv7(t)),
			TenantScoped: true,
			Checksum:     seeder.ChecksumBytes([]byte("ok")),
			Run: func(context.Context, pgx.Tx) error {
				okSeedRan = true
				return nil
			},
		}},
		Logger: obs.NewLogger(io.Discard, 0),
	})
	if err != nil {
		t.Fatalf("tenant.NewService(ok): %v", err)
	}
	t.Cleanup(okSvc.Close)

	okSlug := "acme-" + shortID(testkit.MustUUIDv7(t))
	adminEmail := "admin-" + okSlug + "@ygg.test"
	res, err := okSvc.ProvisionTenant(ctx, superAdmin, tenant.ProvisionInput{
		Slug:             okSlug,
		Name:             "Acme Corp",
		RootOrgUnitCode:  "MAIN",
		RootOrgUnitName:  "Acme HQ",
		AdminEmail:       adminEmail,
		AdminDisplayName: "Acme Admin",
		AdminPassword:    "Yggdrasil-T3st!",
	})
	if err != nil {
		t.Fatalf("ProvisionTenant happy path: %v", err)
	}
	if !okSeedRan {
		t.Fatal("expected tenant seeder to execute")
	}
	if res.Tenant.ID == uuid.Nil || res.RootOrgUnitID == uuid.Nil || res.AdminUserID == uuid.Nil || res.AdminMembershipID == uuid.Nil {
		t.Fatalf("expected non-nil IDs in ProvisionResult: %+v", res)
	}

	tc := txmanager.TxContext{
		TenantID:      res.Tenant.ID,
		UserID:        res.AdminUserID,
		TraceID:       testkit.NewTraceID("chk-prov"),
		PrincipalType: txmanager.PrincipalUser,
	}
	summary, err := okSvc.GetUsageSummary(ctx, tc, "")
	if err != nil {
		t.Fatalf("GetUsageSummary after provision: %v", err)
	}
	if len(summary.Quotas) != len(tenant.BuiltinDefaultQuotas()) {
		t.Fatalf("expected %d default quotas, got %d", len(tenant.BuiltinDefaultQuotas()), len(summary.Quotas))
	}
}

func TestSuspendResumePurgeAndAuthStatusGuard(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, 0)
	bus, err := ha.NewBus(ha.BusConfig{
		TxManager: env.TxManager,
		ListenDSN: env.DSN,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("ha.NewBus: %v", err)
	}
	if err := bus.Start(ctx); err != nil {
		t.Fatalf("bus.Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer stopCancel()
		_ = bus.Stop(stopCtx)
	})

	svc, err := tenant.NewService(tenant.ServiceConfig{
		TxManager:      env.TxManager,
		HABus:          bus,
		StatusCacheTTL: time.Minute,
		Logger:         logger,
	})
	if err != nil {
		t.Fatalf("tenant.NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	ten := testkit.CreateTenant(t, ctx, env)
	org := testkit.CreateOrgUnit(t, ctx, env, txmanager.TxContext{
		TenantID: ten.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("org"), PrincipalType: txmanager.PrincipalSystem,
	}, "company", "HQ", "HQ", uuid.NullUUID{})
	user := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	_ = testkit.CreateMembership(t, ctx, env, txmanager.TxContext{
		TenantID: ten.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("mem"), PrincipalType: txmanager.PrincipalSystem,
	}, user.ID, uuid.NullUUID{UUID: org.ID, Valid: true}, "admin", "super_admin")

	jwtSecret := []byte("yggdrasil-tenant-guard-jwt-secret!")
	authSvc, err := iam.NewAuthService(iam.AuthServiceConfig{
		TxManager: env.TxManager,
		JWTSecret: jwtSecret,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("iam.NewAuthService: %v", err)
	}
	rpcHandler, err := tenant.NewRPCHandler(tenant.RPCHandlerConfig{
		Service: svc,
		Logger:  logger,
	})
	if err != nil {
		t.Fatalf("tenant.NewRPCHandler: %v", err)
	}

	mux := http.NewServeMux()
	rpc := connect.NewServer(
		errcontract.NewInterceptor(logger),
		iam.AuthInterceptor(iam.AuthConfig{
			TxManager:           env.TxManager,
			JWTSecret:           jwtSecret,
			Logger:              logger,
			TenantStatusChecker: svc.CheckStatus,
		}),
		svc.StatusGuardInterceptor(),
	)
	iamv1connect.RegisterAuthServiceHandler(rpc, authSvc)
	if err := rpcHandler.RegisterRoutes(mux, rpc); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}
	connecthttp.Mount(mux, rpc)

	srv := httptest.NewServer(obs.TraceMiddleware(mux, logger, obs.NewMetrics()))
	defer srv.Close()

	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	authClient := iamv1connect.NewAuthServiceClient(connect.NewClient(transport))
	tenantClient := tenantv1connect.NewTenantServiceClient(connect.NewClient(transport))

	loginResp, err := authClient.Login(ctx, &iamv1.LoginRequest{
		Email:      user.Email,
		Password:   "Yggdrasil-T3st!",
		TenantSlug: ten.Slug,
	})
	if err != nil {
		t.Fatalf("Login active tenant: %v", err)
	}
	bearer := "Bearer " + loginResp.GetAccessToken()

	// Warm up status cache while tenant is active.
	callCtx := iamv1WithAuth(ctx, bearer)
	if _, err := tenantClient.GetUsageSummary(callCtx, &tenantv1.GetUsageSummaryRequest{}); err != nil {
		t.Fatalf("GetUsageSummary on active tenant: %v", err)
	}

	// Purge must reject active tenant.
	superPrincipal := iam.Principal{
		UserID: user.ID, TenantID: ten.ID, Roles: []string{"super_admin"}, Authenticated: true, PrincipalType: txmanager.PrincipalUser,
	}
	if _, err := svc.PurgeTenant(ctx, superPrincipal, ten.ID, ten.Slug, 24); err == nil {
		t.Fatal("expected PurgeTenant to reject active tenant")
	}

	// Suspend tenant and confirm existing JWT is immediately rejected.
	if _, err := svc.SuspendTenant(ctx, superPrincipal, ten.ID, "billing hold"); err != nil {
		t.Fatalf("SuspendTenant: %v", err)
	}
	_, err = tenantClient.GetUsageSummary(callCtx, &tenantv1.GetUsageSummaryRequest{})
	if err == nil {
		t.Fatal("expected suspended tenant request to fail")
	}
	if ce := new(connect.Error); !errors.As(err, &ce) || ce.Code() != connect.CodePermissionDenied {
		t.Fatalf("expected PermissionDenied on suspended tenant, got %v", err)
	}

	// Login must also fail while suspended.
	if _, err := authClient.Login(ctx, &iamv1.LoginRequest{
		Email: user.Email, Password: "Yggdrasil-T3st!", TenantSlug: ten.Slug,
	}); err == nil {
		t.Fatal("expected Login to fail while tenant is suspended")
	}

	// Wrong confirmation slug on PurgeTenant must fail.
	if _, err := svc.PurgeTenant(ctx, superPrincipal, ten.ID, "wrong-slug", 24); err == nil {
		t.Fatal("expected PurgeTenant with wrong confirmation_slug to fail")
	}

	// Resume restores access cleanly.
	if _, err := svc.ResumeTenant(ctx, superPrincipal, ten.ID); err != nil {
		t.Fatalf("ResumeTenant: %v", err)
	}
	if _, err := tenantClient.GetUsageSummary(callCtx, &tenantv1.GetUsageSummaryRequest{}); err != nil {
		t.Fatalf("GetUsageSummary after resume: %v", err)
	}

	// Suspend again and verify PurgeTenant succeeds with matching slug.
	if _, err := svc.SuspendTenant(ctx, superPrincipal, ten.ID, "final offboard"); err != nil {
		t.Fatalf("SuspendTenant before purge: %v", err)
	}
	purged, err := svc.PurgeTenant(ctx, superPrincipal, ten.ID, ten.Slug, 48)
	if err != nil {
		t.Fatalf("PurgeTenant on suspended tenant: %v", err)
	}
	if !purged.PurgeScheduledAt.Valid || !purged.DeletedAt.Valid {
		t.Fatalf("expected purge_scheduled_at and deleted_at to be set: %+v", purged)
	}
}

func TestExportTenantArchiveRedactedZIP(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, 0)
	queueName := "tenant_export_" + shortID(testkit.MustUUIDv7(t))

	jobSvc, err := jobs.New(jobs.Config{
		Pool:              env.Pool,
		Schema:            "core",
		Queues:            map[string]river.QueueConfig{queueName: {MaxWorkers: 1}},
		Logger:            logger,
		MaxAttempts:       2,
		FetchCooldown:     10 * time.Millisecond,
		FetchPollInterval: 30 * time.Millisecond,
		TestOnly:          true,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	type archiveResult struct {
		filename string
		data     []byte
	}
	archiveCh := make(chan archiveResult, 1)

	svc, err := tenant.NewService(tenant.ServiceConfig{
		TxManager: env.TxManager,
		Jobs:      jobSvc,
		JobQueue:  queueName,
		ArchiveSink: func(_ context.Context, _ uuid.UUID, filename string, data []byte) error {
			archiveCh <- archiveResult{filename: filename, data: data}
			return nil
		},
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("tenant.NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	if err := svc.RegisterWorkers(jobSvc); err != nil {
		t.Fatalf("RegisterWorkers: %v", err)
	}

	application, err := app.New(app.Config{
		AppName:       "ygg-tenant-export-test",
		ServerVersion: "v0.3.0",
		TxManager:     env.TxManager,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := application.Register(jobSvc); err != nil {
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

	ten := testkit.CreateTenant(t, ctx, env)
	superPrincipal := iam.Principal{
		UserID: testkit.MustUUIDv7(t), TenantID: ten.ID, Roles: []string{"super_admin"}, Authenticated: true, PrincipalType: txmanager.PrincipalUser,
	}

	jobID, err := svc.ExportTenantArchive(ctx, superPrincipal, ten.ID)
	if err != nil || jobID <= 0 {
		t.Fatalf("ExportTenantArchive failed: jobID=%d err=%v", jobID, err)
	}

	var got archiveResult
	select {
	case got = <-archiveCh:
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for export archive worker")
	}

	if !strings.HasSuffix(got.filename, ".zip") {
		t.Fatalf("expected .zip filename, got %q", got.filename)
	}

	zr, err := zip.NewReader(bytes.NewReader(got.data), int64(len(got.data)))
	if err != nil {
		t.Fatalf("open export zip: %v", err)
	}
	foundManifest := false
	for _, f := range zr.File {
		if f.Name == "manifest.json" {
			foundManifest = true
		}
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open zip entry %s: %v", f.Name, err)
		}
		content, _ := io.ReadAll(rc)
		_ = rc.Close()
		text := string(content)
		if strings.Contains(text, "password_hash") || strings.Contains(text, "encrypted_dek") {
			t.Fatalf("sensitive credential field leaked in %s: %s", f.Name, text)
		}
	}
	if !foundManifest {
		t.Fatal("expected manifest.json in exported archive")
	}
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func TestMeteringSoftAndHardQuotaEnforcement(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	ten := testkit.CreateTenant(t, ctx, env)
	userID := testkit.MustUUIDv7(t)

	var logBuf syncBuffer
	svc, err := tenant.NewService(tenant.ServiceConfig{
		TxManager: env.TxManager,
		Logger:    obs.NewLogger(&logBuf, 0),
	})
	if err != nil {
		t.Fatalf("tenant.NewService: %v", err)
	}
	t.Cleanup(svc.Close)

	tc := txmanager.TxContext{
		TenantID:      ten.ID,
		UserID:        userID,
		TraceID:       testkit.NewTraceID("quota"),
		PrincipalType: txmanager.PrincipalUser,
	}
	if _, err := svc.UpsertQuota(ctx, tc, tenant.MetricAPIRequests, 2, 3, tenant.PeriodMonthly); err != nil {
		t.Fatalf("UpsertQuota: %v", err)
	}

	// 1st and 2nd succeed; 2nd triggers soft limit warning + outbox event.
	for i := range 2 {
		if err := svc.RecordUsage(ctx, tc, tenant.MetricAPIRequests, 1); err != nil {
			t.Fatalf("RecordUsage step %d: %v", i+1, err)
		}
	}
	if !strings.Contains(logBuf.String(), "soft limit reached") {
		t.Fatalf("expected soft limit warning in logs, got %s", logBuf.String())
	}

	// 3rd hits hard limit exactly (allowed: 3 <= 3), 4th exceeds hard limit (4 > 3).
	if err := svc.RecordUsage(ctx, tc, tenant.MetricAPIRequests, 1); err != nil {
		t.Fatalf("RecordUsage step 3: %v", err)
	}
	err = svc.RecordUsage(ctx, tc, tenant.MetricAPIRequests, 1)
	if err == nil {
		t.Fatal("expected hard limit QuotaExceeded error on step 4")
	}
	var ce *errcontract.Error
	if !errors.As(err, &ce) || ce.Code != "QUOTA_EXCEEDED" || ce.ConnectCode != connect.CodeResourceExhausted {
		t.Fatalf("expected QUOTA_EXCEEDED / ResourceExhausted, got %v", err)
	}

	// ConnectRPC interceptor conversion check preserves QUOTA_EXCEEDED ErrorDetail.
	connErr := errcontract.ToConnectError(ctx, err, obs.NewLogger(io.Discard, 0))
	if connErr.Code() != connect.CodeResourceExhausted {
		t.Fatalf("expected CodeResourceExhausted from ToConnectError, got %v", connErr.Code())
	}
	var foundDetail bool
	for _, d := range connErr.Details() {
		var detail errv1.ErrorDetail
		if err := proto.Unmarshal(d.Value, &detail); err == nil && detail.GetCode() == "QUOTA_EXCEEDED" {
			foundDetail = true
		}
	}
	if !foundDetail {
		t.Fatal("expected QUOTA_EXCEEDED ErrorDetail on Connect error")
	}

	// Outbox soft-limit event persisted once.
	var softEventCount int
	if err := env.TxManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx,
			`SELECT count(*) FROM core.outbox_events WHERE topic = $1`,
			tenant.TopicQuotaSoftLimitReached,
		).Scan(&softEventCount)
	}); err != nil {
		t.Fatalf("query outbox soft limit event: %v", err)
	}
	if softEventCount != 1 {
		t.Fatalf("expected 1 soft limit outbox event, got %d", softEventCount)
	}
}

func iamv1WithAuth(ctx context.Context, authHeader string) context.Context {
	reqCtx, callInfo := connect.NewClientContext(ctx)
	callInfo.RequestHeader().Set("Authorization", authHeader)
	return reqCtx
}
