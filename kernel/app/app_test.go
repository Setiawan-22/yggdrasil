package app_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	shellv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/shell/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/shell/v1/shellv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultTestAppDSN = "postgres://ygg_app:ygg_app_dev_password@127.0.0.1:5432/yggdrasil?sslmode=disable"

var testJWTSecret = []byte("yggdrasil-app-test-jwt-secret-32byte!")

type recordingModule struct {
	name     string
	startErr error
	stopErr  error
	events   *[]string
}

func (m *recordingModule) Name() string { return m.name }

func (m *recordingModule) RegisterRoutes(mux *http.ServeMux, _ *connect.Server) error {
	mux.HandleFunc("GET /mod/"+m.name, func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, m.name)
	})
	return nil
}

func (m *recordingModule) Start(_ context.Context) error {
	*m.events = append(*m.events, "start:"+m.name)
	return m.startErr
}

func (m *recordingModule) Stop(_ context.Context) error {
	*m.events = append(*m.events, "stop:"+m.name)
	return m.stopErr
}

func TestModuleLifecycle_DeterministicStartReverseStopAndRollback(t *testing.T) {
	t.Parallel()

	application, err := app.New(app.Config{
		AppName:       "ygg-test",
		ServerVersion: "v0.1.0",
		Logger:        obs.NewLogger(io.Discard, slog.LevelInfo),
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}

	if err := application.Register(nil); err == nil {
		t.Fatal("expected error registering nil module")
	}

	var events []string
	mA := &recordingModule{name: "alpha", events: &events}
	mB := &recordingModule{name: "beta", events: &events}
	mC := &recordingModule{name: "gamma", events: &events}
	if err := application.Register(mA, mB, mC); err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	if err := application.Register(&recordingModule{name: "alpha", events: &events}); err == nil {
		t.Fatal("expected duplicate module registration error")
	}

	if err := application.Start(context.Background()); err != nil {
		t.Fatalf("Start failed: %v", err)
	}
	if err := application.Stop(context.Background()); err != nil {
		t.Fatalf("Stop failed: %v", err)
	}

	wantOrder := []string{
		"start:alpha", "start:beta", "start:gamma",
		"stop:gamma", "stop:beta", "stop:alpha",
	}
	if !slices.Equal(events, wantOrder) {
		t.Fatalf("lifecycle events = %v, want %v", events, wantOrder)
	}

	// Verify rollback of already-started modules when a later module fails Start.
	app2, err := app.New(app.Config{
		AppName:       "ygg-rollback",
		ServerVersion: "v0.1.0",
		Logger:        obs.NewLogger(io.Discard, slog.LevelInfo),
	})
	if err != nil {
		t.Fatalf("app.New rollback failed: %v", err)
	}
	var rbEvents []string
	boom := errors.New("boom start failure")
	if err := app2.Register(
		&recordingModule{name: "m1", events: &rbEvents},
		&recordingModule{name: "m2", events: &rbEvents},
		&recordingModule{name: "m3", startErr: boom, events: &rbEvents},
		&recordingModule{name: "m4", events: &rbEvents},
	); err != nil {
		t.Fatalf("Register rollback modules failed: %v", err)
	}

	err = app2.Start(context.Background())
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom start failure, got %v", err)
	}
	wantRollback := []string{"start:m1", "start:m2", "start:m3", "stop:m2", "stop:m1"}
	if !slices.Equal(rbEvents, wantRollback) {
		t.Fatalf("rollback events = %v, want %v", rbEvents, wantRollback)
	}
}

func TestShellService_GetManifestCedarFilteringAndDBContext(t *testing.T) {
	dsn := os.Getenv("YGG_TEST_APP_DSN")
	if dsn == "" {
		dsn = defaultTestAppDSN
	}

	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping postgres: %v", err)
	}
	t.Cleanup(pool.Close)

	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	tm, err := txmanager.New(pool, logger)
	if err != nil {
		t.Fatalf("txmanager.New: %v", err)
	}

	userID, _ := uuid.NewV7()
	tenantID, _ := uuid.NewV7()
	orgUnitID, _ := uuid.NewV7()
	membershipID, _ := uuid.NewV7()
	suffix := strings.ReplaceAll(userID.String()[24:], "-", "")
	traceID := "shell-test-" + suffix

	if err := tm.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
		pwHash, err := iam.HashPassword("ShellSecret!99")
		if err != nil {
			return err
		}
		_, err = db.New(tx).CreateUser(ctx, db.CreateUserParams{
			ID:           userID,
			Email:        "shell-" + suffix + "@example.com",
			PasswordHash: pwHash,
			DisplayName:  "Shell User",
			Locale:       "en-US",
			Timezone:     "UTC",
			IsActive:     true,
		})
		return err
	}); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	if err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalSystem,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantID,
			Slug:        "shell-tenant-" + suffix,
			Name:        "Shell Corp",
			Status:      "active",
			ThemeTokens: []byte(`{"--ygg-brand":"#ff00aa"}`),
		}); err != nil {
			return err
		}
		if _, err := q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:       orgUnitID,
			TenantID: tenantID,
			Kind:     "branch",
			Code:     "SBY_01",
			Name:     "Surabaya Branch",
		}); err != nil {
			return err
		}
		_, err := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:               membershipID,
			TenantID:         tenantID,
			UserID:           userID,
			DefaultOrgUnitID: uuid.NullUUID{UUID: orgUnitID, Valid: true},
			Roles:            []string{"operator"},
			Status:           "active",
		})
		return err
	}); err != nil {
		t.Fatalf("seed tenant/org_unit: %v", err)
	}

	customPolicies := append(append([]byte(nil), iam.DefaultCorePolicies()...), []byte(`
permit (
    principal is Ygg::User in Ygg::Role::"operator",
    action == Ygg::Action::"tickets.view",
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id
};

permit (
    principal is Ygg::User in Ygg::Role::"operator",
    action == Ygg::Action::"tickets.export",
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id
};

permit (
    principal is Ygg::User in Ygg::Role::"admin",
    action == Ygg::Action::"admin.audit.read",
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id
};
`)...)

	cedarEng, err := iam.NewCedarEngine(customPolicies)
	if err != nil {
		t.Fatalf("NewCedarEngine: %v", err)
	}

	application, err := app.New(app.Config{
		AppName:          "Yggdrasil Helpdesk",
		ServerVersion:    "v0.1.0",
		MinClientVersion: "v0.2.0",
		AllowedOrigins:   []string{"https://app.yggdrasil.local"},
		TxManager:        tm,
		Cedar:            cedarEng,
		AuthConfig: &iam.AuthConfig{
			TxManager: tm,
			JWTSecret: testJWTSecret,
			Logger:    logger,
		},
		Logger:       logger,
		ActionProbes: []string{"tickets.export", "admin.audit.read"},
		NavItems: []*shellv1.NavItem{
			{
				Id:              "tickets",
				Label:           "Tickets",
				Route:           "/tickets",
				Order:           10,
				RequiredActions: []string{"tickets.view"},
				Children: []*shellv1.NavItem{
					{
						Id:              "tickets-list",
						Label:           "All Tickets",
						Route:           "/tickets/list",
						Order:           1,
						RequiredActions: []string{"tickets.view"},
					},
					{
						Id:              "tickets-audit",
						Label:           "Audit View",
						Route:           "/tickets/audit",
						Order:           2,
						RequiredActions: []string{"admin.audit.read"},
					},
				},
			},
			{
				Id:              "admin-audit",
				Label:           "Audit Logs",
				Route:           "/admin/audit",
				Order:           20,
				RequiredActions: []string{"admin.audit.read"},
			},
		},
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}

	handler, err := application.Handler()
	if err != nil {
		t.Fatalf("application.Handler failed: %v", err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	client := shellv1connect.NewShellServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL),
	))

	// Unauthenticated request must fail closed.
	_, err = client.GetManifest(context.Background(), &shellv1.GetManifestRequest{})
	var cErr *connect.Error
	if !errors.As(err, &cErr) || cErr.Code() != connect.CodeUnauthenticated {
		t.Fatalf("expected CodeUnauthenticated, got %v", err)
	}

	now := time.Now().UTC()
	jwtTok, err := iam.SignJWT(iam.JWTClaims{
		Sub:   userID.String(),
		Tid:   tenantID.String(),
		Oid:   orgUnitID.String(),
		Mid:   membershipID.String(),
		Pt:    string(txmanager.PrincipalUser),
		Roles: []string{"operator"},
		Jti:   mustAppV7(t).String(),
		Iat:   now.Unix(),
		Exp:   now.Add(10 * time.Minute).Unix(),
	}, testJWTSecret)
	if err != nil {
		t.Fatalf("SignJWT: %v", err)
	}

	callCtx, callInfo := connect.NewClientContext(context.Background())
	callInfo.RequestHeader().Set("Authorization", "Bearer "+jwtTok)
	resp, err := client.GetManifest(callCtx, &shellv1.GetManifestRequest{
		ClientVersion: "0.1.5",
	})
	if err != nil {
		t.Fatalf("GetManifest failed: %v", err)
	}

	if !resp.GetForceUpdate() {
		t.Fatal("expected ForceUpdate=true when client_version 0.1.5 < min_client_version v0.2.0")
	}
	if resp.GetEtag() == "" {
		t.Fatal("expected non-empty ETag")
	}
	if resp.GetActiveTenant() == nil ||
		resp.GetActiveTenant().GetTenantSlug() != "shell-tenant-"+suffix ||
		resp.GetActiveTenant().GetOrgUnitCode() != "SBY_01" ||
		resp.GetActiveTenant().GetThemeTokens()["--ygg-brand"] != "#ff00aa" {
		t.Fatalf("unexpected active tenant context: %+v", resp.GetActiveTenant())
	}

	// Only "tickets" nav item (and "tickets-list" child) should remain; "admin-audit" and "tickets-audit" filtered out.
	if len(resp.GetNavigation()) != 1 || resp.GetNavigation()[0].GetId() != "tickets" {
		t.Fatalf("unexpected filtered navigation: %+v", resp.GetNavigation())
	}
	children := resp.GetNavigation()[0].GetChildren()
	if len(children) != 1 || children[0].GetId() != "tickets-list" {
		t.Fatalf("unexpected filtered children: %+v", children)
	}
	if slices.Contains(resp.GetGrantedPermissions(), "admin.audit.read") ||
		!slices.Contains(resp.GetGrantedPermissions(), "tickets.view") ||
		!slices.Contains(resp.GetGrantedPermissions(), "tickets.export") {
		t.Fatalf("unexpected granted permissions: %v", resp.GetGrantedPermissions())
	}
}

func TestShellService_SingleTenantAndPublicConfig(t *testing.T) {
	dsn := os.Getenv("YGG_TEST_APP_DSN")
	if dsn == "" {
		dsn = defaultTestAppDSN
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("parse dsn: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig: %v", err)
	}
	t.Cleanup(pool.Close)

	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	tm, err := txmanager.New(pool, logger)
	if err != nil {
		t.Fatalf("txmanager.New: %v", err)
	}

	jwtSecret := []byte("single-tenant-test-jwt-secret-key!!")
	a, err := app.New(app.Config{
		AppName:       "single-tenant-app",
		ServerVersion: "v1.0.0-alpha.1",
		SingleTenant:  true,
		TxManager:     tm,
		AuthConfig: &iam.AuthConfig{
			JWTSecret: jwtSecret,
			TxManager: tm,
		},
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	handler, err := a.Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	client := shellv1connect.NewShellServiceClient(
		connect.NewClient(connecthttp.NewTransport(srv.Client(), srv.URL)),
	)

	// GetPublicConfig must be accessible without authentication and return SingleTenant=true.
	pubResp, err := client.GetPublicConfig(ctx, &shellv1.GetPublicConfigRequest{})
	if err != nil {
		t.Fatalf("GetPublicConfig failed: %v", err)
	}
	if !pubResp.GetSingleTenant() || pubResp.GetAppName() != "single-tenant-app" {
		t.Fatalf("unexpected GetPublicConfigResponse: %+v", pubResp)
	}

	// GetManifest also exposes SingleTenant=true.
	uid := mustAppV7(t)
	tid := mustAppV7(t)
	if err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tid,
		UserID:        uid,
		TraceID:       "st-test-" + tid.String()[24:],
		PrincipalType: txmanager.PrincipalSystem,
	}, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateTenant(ctx, db.CreateTenantParams{
			ID:          tid,
			Slug:        "single-" + tid.String()[24:],
			Name:        "Single Tenant",
			Status:      "active",
			ThemeTokens: []byte("{}"),
		})
		return err
	}); err != nil {
		t.Fatalf("seed tenant: %v", err)
	}
	now := time.Now().UTC()
	token, err := iam.SignJWT(iam.JWTClaims{
		Sub:   uid.String(),
		Tid:   tid.String(),
		Pt:    string(txmanager.PrincipalUser),
		Roles: []string{"admin"},
		Jti:   mustAppV7(t).String(),
		Iat:   now.Unix(),
		Exp:   now.Add(5 * time.Minute).Unix(),
	}, jwtSecret)
	if err != nil {
		t.Fatalf("SignJWT: %v", err)
	}
	callCtx, call := connect.NewClientContext(ctx)
	call.RequestHeader().Set("Authorization", "Bearer "+token)
	manifestResp, err := client.GetManifest(callCtx, &shellv1.GetManifestRequest{})
	if err != nil {
		t.Fatalf("GetManifest failed: %v", err)
	}
	if !manifestResp.GetSingleTenant() {
		t.Fatalf("expected GetManifestResponse.SingleTenant=true, got false")
	}
}

func TestCORSMiddleware_StrictAllowlist(t *testing.T) {
	t.Parallel()

	cors := app.CORSMiddleware([]string{"https://app.yggdrasil.local", "*"}, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	// Allowed origin gets full CORS headers + preflight 204.
	req := httptest.NewRequest(http.MethodOptions, "/ygg.iam.v1.AuthService/Login", nil)
	req.Header.Set("Origin", "https://app.yggdrasil.local")
	rec := httptest.NewRecorder()
	cors.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent {
		t.Fatalf("allowed OPTIONS status = %d, want 204", rec.Code)
	}
	if got := rec.Header().Get("Access-Control-Allow-Origin"); got != "https://app.yggdrasil.local" {
		t.Fatalf("Allow-Origin = %q", got)
	}
	if got := rec.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("Allow-Credentials = %q", got)
	}
	allowHeaders := rec.Header().Get("Access-Control-Allow-Headers")
	for _, want := range []string{
		"Authorization",
		"Content-Type",
		"Connect-Protocol-Version",
		"Connect-Timeout-Ms",
		"X-Trace-ID",
		"X-CSRF-Token",
		"X-Ygg-Client-Version",
		"If-None-Match",
	} {
		if !strings.Contains(allowHeaders, want) {
			t.Fatalf("Allow-Headers %q missing %q", allowHeaders, want)
		}
	}
	exposeHeaders := rec.Header().Get("Access-Control-Expose-Headers")
	for _, want := range []string{"X-Trace-ID", "traceparent", "Connect-Protocol-Version", "Connect-Error-Code", "Connect-Timeout-Ms", "ETag"} {
		if !strings.Contains(exposeHeaders, want) {
			t.Fatalf("Expose-Headers %q missing %q", exposeHeaders, want)
		}
	}

	// Disallowed origin gets ZERO Access-Control-Allow-* headers on GET and 403 on OPTIONS (H-6).
	for _, method := range []string{http.MethodGet, http.MethodOptions} {
		badReq := httptest.NewRequest(method, "/healthz", nil)
		badReq.Header.Set("Origin", "https://evil.example.com")
		badRec := httptest.NewRecorder()
		cors.ServeHTTP(badRec, badReq)

		if method == http.MethodOptions && badRec.Code != http.StatusForbidden {
			t.Fatalf("disallowed OPTIONS status = %d, want 403", badRec.Code)
		}
		for hdr := range badRec.Header() {
			if strings.HasPrefix(strings.ToLower(hdr), "access-control-allow-") {
				t.Fatalf("disallowed origin received forbidden header %s=%v", hdr, badRec.Header().Values(hdr))
			}
		}
	}
}

func TestHTTPServerTimeoutsAndGracefulShutdown(t *testing.T) {
	t.Parallel()

	srv := app.NewHTTPServer(":0", http.NewServeMux())
	if srv.ReadHeaderTimeout != 5*time.Second ||
		srv.ReadTimeout != 10*time.Second ||
		srv.WriteTimeout != 15*time.Second ||
		srv.IdleTimeout != 60*time.Second ||
		srv.MaxHeaderBytes != 1<<20 {
		t.Fatalf("unexpected HTTP server timeouts/limits: %+v", srv)
	}
	if !srv.Protocols.HTTP1() || !srv.Protocols.UnencryptedHTTP2() {
		t.Fatal("expected HTTP/1.1 and unencrypted HTTP/2 (h2c) enabled")
	}

	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	application, err := app.New(app.Config{
		AppName:       "ygg-run-test",
		ServerVersion: "v0.1.0",
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}

	var events []string
	if err := application.Register(
		&recordingModule{name: "mod-1", events: &events},
		&recordingModule{name: "mod-2", events: &events},
	); err != nil {
		t.Fatalf("Register failed: %v", err)
	}

	// Verify /healthz, /readyz, /metrics endpoints on the built handler.
	h, err := application.Handler()
	if err != nil {
		t.Fatalf("application.Handler failed: %v", err)
	}
	for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d, want 200", path, rec.Code)
		}
	}

	runCtx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- app.Run(runCtx, app.RunConfig{
			Addr:         "127.0.0.1:0",
			PIDFile:      filepath.Join(t.TempDir(), "ygg.pid"),
			Version:      "v0.1.0-test",
			DrainTimeout: 2 * time.Second,
			Logger:       logger,
			App:          application,
		})
	}()

	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case runErr := <-errCh:
		if runErr != nil {
			t.Fatalf("app.Run returned unexpected error: %v", runErr)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for app.Run graceful shutdown")
	}

	want := []string{"start:mod-1", "start:mod-2", "stop:mod-2", "stop:mod-1"}
	if !slices.Equal(events, want) {
		t.Fatalf("Run lifecycle events = %v, want %v", events, want)
	}
}

func mustAppV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func TestApp_RegisterSchemaAuthCedarAndETag(t *testing.T) {
	t.Parallel()

	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	application, err := app.New(app.Config{
		AppName:       "ygg-schema-test",
		ServerVersion: "v0.1.0",
		AuthConfig: &iam.AuthConfig{
			JWTSecret: testJWTSecret,
			Logger:    logger,
		},
		Logger: logger,
	})
	if err != nil {
		t.Fatalf("app.New failed: %v", err)
	}

	navDesc := (&shellv1.NavItem{}).ProtoReflect().Descriptor()
	if err := application.RegisterSchema("ygg.shell.v1.NavItem", navDesc, ""); err != nil {
		t.Fatalf("RegisterSchema(NavItem): %v", err)
	}
	if err := application.RegisterSchema("ygg.shell.v1.Restricted", navDesc, "admin.schema.read"); err != nil {
		t.Fatalf("RegisterSchema(Restricted): %v", err)
	}

	handler, err := application.Handler()
	if err != nil {
		t.Fatalf("Handler failed: %v", err)
	}

	// Unauthenticated request blocked by AuthMiddleware -> 401.
	rec401 := httptest.NewRecorder()
	handler.ServeHTTP(rec401, httptest.NewRequest(http.MethodGet, "/api/ui/schemas/ygg.shell.v1.NavItem", nil))
	if rec401.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated schema status = %d, want 401", rec401.Code)
	}

	now := time.Now().UTC()
	jwtTok, err := iam.SignJWT(iam.JWTClaims{
		Sub:   mustAppV7(t).String(),
		Tid:   mustAppV7(t).String(),
		Pt:    string(txmanager.PrincipalUser),
		Roles: []string{"operator"},
		Jti:   mustAppV7(t).String(),
		Iat:   now.Unix(),
		Exp:   now.Add(10 * time.Minute).Unix(),
	}, testJWTSecret)
	if err != nil {
		t.Fatalf("SignJWT: %v", err)
	}

	// Cedar deny on custom action -> 403.
	rec403 := httptest.NewRecorder()
	req403 := httptest.NewRequest(http.MethodGet, "/api/ui/schemas/ygg.shell.v1.Restricted", nil)
	req403.Header.Set("Authorization", "Bearer "+jwtTok)
	handler.ServeHTTP(rec403, req403)
	if rec403.Code != http.StatusForbidden {
		t.Fatalf("restricted schema status = %d, want 403", rec403.Code)
	}

	// Unknown schema -> 404.
	rec404 := httptest.NewRecorder()
	req404 := httptest.NewRequest(http.MethodGet, "/api/ui/schemas/ygg.shell.v1.Missing", nil)
	req404.Header.Set("Authorization", "Bearer "+jwtTok)
	handler.ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("unknown schema status = %d, want 404", rec404.Code)
	}

	// Authorized schema -> 200 with bundle JSON + ETag.
	rec200 := httptest.NewRecorder()
	req200 := httptest.NewRequest(http.MethodGet, "/api/ui/schemas/ygg.shell.v1.NavItem", nil)
	req200.Header.Set("Authorization", "Bearer "+jwtTok)
	handler.ServeHTTP(rec200, req200)
	if rec200.Code != http.StatusOK {
		t.Fatalf("authorized schema status = %d, want 200 (%s)", rec200.Code, rec200.Body.String())
	}
	etag := rec200.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected ETag header on schema response")
	}
	var payload map[string]any
	if err := json.Unmarshal(rec200.Body.Bytes(), &payload); err != nil {
		t.Fatalf("unmarshal schema bundle: %v", err)
	}
	if payload["name"] != "ygg.shell.v1.NavItem" || payload["etag"] != etag {
		t.Fatalf("unexpected bundle payload: %v", payload)
	}

	// Conditional ETag -> 304 Not Modified.
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/api/ui/schemas/ygg.shell.v1.NavItem", nil)
	req304.Header.Set("Authorization", "Bearer "+jwtTok)
	req304.Header.Set("If-None-Match", etag)
	handler.ServeHTTP(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match status = %d, want 304", rec304.Code)
	}
}

func TestSPAHandler_CacheFallbackNonFallback404AndTraversal(t *testing.T) {
	t.Parallel()

	uiFS := fstest.MapFS{
		"index.html":                        {Data: []byte("<!doctype html><html><body>SPA</body></html>")},
		"_app/immutable/entry/app.abc12.js": {Data: []byte("console.log('immutable');")},
		"favicon.svg":                       {Data: []byte("<svg></svg>")},
	}

	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	application, err := app.New(app.Config{
		AppName:       "ygg-spa-test",
		ServerVersion: "v0.1.0",
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	application.SetUIFS(uiFS)

	h, err := application.Handler()
	if err != nil {
		t.Fatalf("Handler: %v", err)
	}

	// 1. Root index.html -> no-cache + nosniff.
	recRoot := httptest.NewRecorder()
	h.ServeHTTP(recRoot, httptest.NewRequest(http.MethodGet, "/", nil))
	if recRoot.Code != http.StatusOK || !strings.Contains(recRoot.Body.String(), "SPA") {
		t.Fatalf("GET / = %d %q", recRoot.Code, recRoot.Body.String())
	}
	if got := recRoot.Header().Get("Cache-Control"); got != "no-cache" {
		t.Fatalf("index Cache-Control = %q, want no-cache", got)
	}
	if got := recRoot.Header().Get("X-Content-Type-Options"); got != "nosniff" {
		t.Fatalf("X-Content-Type-Options = %q, want nosniff", got)
	}

	// 2. Immutable SvelteKit asset -> long-lived immutable cache.
	recImm := httptest.NewRecorder()
	h.ServeHTTP(recImm, httptest.NewRequest(http.MethodGet, "/_app/immutable/entry/app.abc12.js", nil))
	if recImm.Code != http.StatusOK || !strings.Contains(recImm.Body.String(), "immutable") {
		t.Fatalf("GET immutable asset = %d %q", recImm.Code, recImm.Body.String())
	}
	if got := recImm.Header().Get("Cache-Control"); got != "public, max-age=31536000, immutable" {
		t.Fatalf("immutable Cache-Control = %q", got)
	}

	// 3. SPA route fallback (including dotted schema view slug).
	for _, route := range []string{"/login", "/tickets/123", "/view/helpdesk.v1.Ticket"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, route, nil))
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "SPA") {
			t.Fatalf("SPA fallback %s = %d %q", route, rec.Code, rec.Body.String())
		}
		if got := rec.Header().Get("Cache-Control"); got != "no-cache" {
			t.Fatalf("SPA fallback %s Cache-Control = %q, want no-cache", route, got)
		}
	}

	// 4. Reserved API/probe prefixes and missing asset extensions MUST return 404, never index.html.
	nonFallback404Paths := []string{
		"/api/",
		"/api/unknown",
		"/ygg.unknown.v1.Service/Method",
		"/healthz/sub",
		"/readyz/sub",
		"/metrics/sub",
		"/missing.js",
		"/missing.css",
		"/missing.png",
		"/missing.svg",
		"/missing.js.map",
		"/missing.json",
		"/missing.wasm",
		"/favicon.ico",
		"/_app/immutable/missing",
	}
	for _, p := range nonFallback404Paths {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusNotFound {
			t.Fatalf("GET %s status = %d, want 404 (body=%q)", p, rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "SPA") {
			t.Fatalf("GET %s must not return index.html", p)
		}
	}

	// 5. Direct SPAHandler traversal rejection (dot-dot, encoded dot-dot, backslash, null byte).
	spa := app.SPAHandler(uiFS)
	for _, bad := range []string{"/../secret", "/_app/../../etc/passwd", "/%2e%2e/secret", "/foo\\bar", "/index.html\x00.js"} {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.URL.Path = bad
		req.URL.RawPath = bad

		rec := httptest.NewRecorder()
		spa.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("traversal path %q status = %d, want 400", bad, rec.Code)
		}
	}
}
