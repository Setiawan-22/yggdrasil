package modgrpc_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	modgrpcv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/modgrpc/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/modgrpc/v1/modgrpcv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/modgrpc"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/vault"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestExternalModuleRegistryHealthAndSSRF(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, 0)

	ten := testkit.CreateTenant(t, ctx, env)
	sysCtx := txmanager.TxContext{
		TenantID: ten.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("mod-sys"), PrincipalType: txmanager.PrincipalSystem,
	}
	org := testkit.CreateOrgUnit(t, ctx, env, sysCtx, "company", "HQ", "HQ", uuid.NullUUID{})

	superAdmin := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	testkit.CreateMembership(t, ctx, env, sysCtx, superAdmin.ID, uuid.NullUUID{UUID: org.ID, Valid: true}, "super_admin")

	tenantAdmin := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	testkit.CreateMembership(t, ctx, env, sysCtx, tenantAdmin.ID, uuid.NullUUID{UUID: org.ID, Valid: true}, "admin")

	var healthyFlag atomic.Bool
	healthyFlag.Store(true)
	sidecar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/healthz" {
			if healthyFlag.Load() {
				w.WriteHeader(http.StatusOK)
				return
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(sidecar.Close)

	// Strictly public registry rejects loopback/private endpoints (SSRF guard).
	strictSvc, err := modgrpc.NewService(modgrpc.ServiceConfig{
		TxManager:             env.TxManager,
		AllowPrivateEndpoints: false,
		Logger:                logger,
	})
	if err != nil {
		t.Fatalf("strict NewService: %v", err)
	}
	if _, err := strictSvc.RegisterModule(ctx, testkit.NewTraceID("ssrf"), superAdmin.ID, "ext.pos", "POS Sidecar", "http://127.0.0.1:9090", nil, ""); err == nil {
		t.Fatal("expected SSRF rejection for 127.0.0.1 when AllowPrivateEndpoints=false")
	}

	kp, err := vault.NewEnvKeyProvider(1, map[int32][]byte{
		1: bytes.Repeat([]byte{0x42}, 32),
	})
	if err != nil {
		t.Fatalf("NewEnvKeyProvider: %v", err)
	}

	// Sidecar-enabled registry allows local sidecar endpoint for testing.
	svc, err := modgrpc.NewService(modgrpc.ServiceConfig{
		TxManager:             env.TxManager,
		KeyProvider:           kp,
		AllowPrivateEndpoints: true,
		Logger:                logger,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	rpcHandler, err := modgrpc.NewRPCHandler(modgrpc.RPCHandlerConfig{Service: svc, Logger: logger})
	if err != nil {
		t.Fatalf("NewRPCHandler: %v", err)
	}

	jwtSecret := []byte("ygg-modgrpc-test-jwt-secret-key!")
	authCfg := &iam.AuthConfig{TxManager: env.TxManager, JWTSecret: jwtSecret, Logger: logger}
	authSvc, _ := iam.NewAuthService(iam.AuthServiceConfig{TxManager: env.TxManager, JWTSecret: jwtSecret, Logger: logger})
	application, err := app.New(app.Config{
		AppName:       "ygg-modgrpc-test",
		ServerVersion: "v0.4.0",
		TxManager:     env.TxManager,
		AuthConfig:    authCfg,
		AuthService:   authSvc,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := application.Register(rpcHandler); err != nil {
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
	modClient := modgrpcv1connect.NewModuleRegistryServiceClient(connect.NewClient(transport))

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

	// 1. Non-super_admin is denied.
	if _, err := modClient.ListExternalModules(withBearer(tokAdmin), &modgrpcv1.ListExternalModulesRequest{}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("expected PermissionDenied for non-super_admin, got %v", err)
	}

	// 2. Register external module + health check (healthy -> unhealthy -> disabled).
	regResp, err := modClient.RegisterExternalModule(withBearer(tokSuper), &modgrpcv1.RegisterExternalModuleRequest{
		ModuleKey:    "ext.billing",
		DisplayName:  "External Billing gRPC",
		EndpointUrl:  sidecar.URL,
		Capabilities: []string{"invoice.calculate"},
		AuthSecret:   "super-secret-sidecar-token",
	})
	if err != nil {
		t.Fatalf("RegisterExternalModule: %v", err)
	}
	modID := regResp.GetModule().GetId()

	h1, err := modClient.CheckModuleHealth(withBearer(tokSuper), &modgrpcv1.CheckModuleHealthRequest{Id: modID})
	if err != nil || !h1.GetHealthy() || h1.GetModule().GetStatus() != "active" {
		t.Fatalf("expected healthy module, got resp=%+v err=%v", h1, err)
	}

	healthyFlag.Store(false)
	h2, err := modClient.CheckModuleHealth(withBearer(tokSuper), &modgrpcv1.CheckModuleHealthRequest{Id: modID})
	if err != nil || h2.GetHealthy() || h2.GetModule().GetStatus() != "unhealthy" {
		t.Fatalf("expected unhealthy module, got resp=%+v err=%v", h2, err)
	}

	disResp, err := modClient.SetModuleStatus(withBearer(tokSuper), &modgrpcv1.SetModuleStatusRequest{
		Id: modID, Status: "disabled",
	})
	if err != nil || disResp.GetModule().GetStatus() != "disabled" {
		t.Fatalf("SetModuleStatus: resp=%+v err=%v", disResp, err)
	}

	// 3. Verify auth_secret_ciphertext is redacted in core.audit_logs.
	var redactedCount int
	if err := env.TxManager.WithinSystemTx(ctx, testkit.NewTraceID("mod-audit"), superAdmin.ID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM core.audit_logs
			WHERE table_name = 'external_modules'
			  AND new_data->>'auth_secret_ciphertext' = '[REDACTED]'`).Scan(&redactedCount)
	}); err != nil {
		t.Fatalf("query audit_logs: %v", err)
	}
	if redactedCount == 0 {
		t.Fatal("expected redacted auth_secret_ciphertext in core.audit_logs")
	}

	// 4. RegisterModule with authSecret must fail closed without KeyProvider and encrypt with KeyProvider.
	noKPSvc, err := modgrpc.NewService(modgrpc.ServiceConfig{
		TxManager:             env.TxManager,
		AllowPrivateEndpoints: true,
		Logger:                logger,
	})
	if err != nil {
		t.Fatalf("noKPSvc NewService: %v", err)
	}
	if _, err := noKPSvc.RegisterModule(ctx, testkit.NewTraceID("mod-nokp"), superAdmin.ID, "ext.secret", "Secret Mod", sidecar.URL, nil, "raw-secret-token"); err == nil {
		t.Fatal("expected RegisterModule with authSecret to fail when KeyProvider is nil")
	}
	encMod, err := svc.RegisterModule(ctx, testkit.NewTraceID("mod-enc"), superAdmin.ID, "ext.secret", "Secret Mod", sidecar.URL, []string{"orders.read"}, "raw-secret-token")
	if err != nil {
		t.Fatalf("RegisterModule with KeyProvider: %v", err)
	}
	if len(encMod.AuthSecretCiphertext) == 0 || bytes.Contains(encMod.AuthSecretCiphertext, []byte("raw-secret-token")) {
		t.Fatalf("expected encrypted auth_secret_ciphertext without plaintext, got %q", string(encMod.AuthSecretCiphertext))
	}
}
