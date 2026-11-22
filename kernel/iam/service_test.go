package iam_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"
)

const defaultTestAppDSN = "postgres://ygg_app:ygg_app_dev_password@127.0.0.1:5432/yggdrasil?sslmode=disable"

var integrationJWTSecret = []byte("yggdrasil-integration-jwt-secret-32b!")

func testAppDSN() string {
	if dsn := os.Getenv("YGG_TEST_APP_DSN"); dsn != "" {
		return dsn
	}
	return defaultTestAppDSN
}

func mustTestTxManager(t *testing.T) *txmanager.TxManager {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testAppDSN())
	if err != nil {
		t.Fatalf("parse pool config: %v", err)
	}
	cfg.MaxConns = 8
	cfg.MinConns = 1

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("create pgxpool: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping postgres as ygg_app: %v", err)
	}
	t.Cleanup(pool.Close)

	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	tm, err := txmanager.New(pool, logger)
	if err != nil {
		t.Fatalf("txmanager.New: %v", err)
	}
	return tm
}

func mustV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

type iamFixture struct {
	userID       uuid.UUID
	email        string
	password     string
	tenantAID    uuid.UUID
	tenantASlug  string
	orgUnitA1ID  uuid.UUID
	tenantBID    uuid.UUID
	tenantBSlug  string
	orgUnitB1ID  uuid.UUID
	tenantCID    uuid.UUID
	tenantCSlug  string
	serviceAccID uuid.UUID
	apiKeyRaw    string
	expiredKey   string
	revokedKey   string
}

func seedIAMFixture(t *testing.T, tm *txmanager.TxManager) iamFixture {
	t.Helper()
	ctx := context.Background()
	userID := mustV7(t)
	tenantAID := mustV7(t)
	tenantBID := mustV7(t)
	tenantCID := mustV7(t)
	ouA1 := mustV7(t)
	ouB1 := mustV7(t)
	mA := mustV7(t)
	mB := mustV7(t)
	saID := mustV7(t)

	suffix := strings.ReplaceAll(userID.String()[24:], "-", "")
	email := "alice-" + suffix + "@example.com"
	password := "Yggdrasil-S3cret!"
	pwHash, err := iam.HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}

	trace := "seed-iam-" + suffix

	// Create user in system context (core.users is outside RLS).
	if err := tm.WithinSystemTx(ctx, trace, uuid.Nil, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateUser(ctx, db.CreateUserParams{
			ID:           userID,
			Email:        email,
			PasswordHash: pwHash,
			DisplayName:  "Alice Operator",
			Locale:       "en-US",
			Timezone:     "UTC",
			IsActive:     true,
		})
		return err
	}); err != nil {
		t.Fatalf("seed user: %v", err)
	}

	tenantASlug := "tenant-a-" + suffix
	tenantBSlug := "tenant-b-" + suffix
	tenantCSlug := "tenant-c-" + suffix

	// Create Tenant A, org_unit A1, membership A, and ServiceAccount + API Keys.
	apiRaw, apiPrefix, apiHash, err := iam.NewAPIKey("live")
	if err != nil {
		t.Fatalf("NewAPIKey live: %v", err)
	}
	expRaw, expPrefix, expHash, err := iam.NewAPIKey("exp")
	if err != nil {
		t.Fatalf("NewAPIKey exp: %v", err)
	}
	revRaw, revPrefix, revHash, err := iam.NewAPIKey("rev")
	if err != nil {
		t.Fatalf("NewAPIKey rev: %v", err)
	}

	if err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantAID,
		UserID:        userID,
		TraceID:       trace,
		PrincipalType: txmanager.PrincipalSystem,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantAID,
			Slug:        tenantASlug,
			Name:        "Tenant Alpha",
			Status:      "active",
			ThemeTokens: []byte(`{"--ygg-primary":"#112233"}`),
		}); err != nil {
			return err
		}
		if _, err := q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:       ouA1,
			TenantID: tenantAID,
			Kind:     "company",
			Code:     "HQ_A",
			Name:     "Alpha HQ",
		}); err != nil {
			return err
		}
		if _, err := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:               mA,
			TenantID:         tenantAID,
			UserID:           userID,
			DefaultOrgUnitID: uuid.NullUUID{UUID: ouA1, Valid: true},
			Roles:            []string{"operator"},
			Status:           "active",
		}); err != nil {
			return err
		}
		if _, err := q.CreateServiceAccount(ctx, db.CreateServiceAccountParams{
			ID:       saID,
			TenantID: tenantAID,
			Name:     "svc-sync-" + suffix,
			Roles:    []string{"integration_sync"},
			IsActive: true,
		}); err != nil {
			return err
		}
		if _, err := q.CreateAPIKey(ctx, db.CreateAPIKeyParams{
			ID:               mustV7(t),
			TenantID:         tenantAID,
			ServiceAccountID: saID,
			Name:             "active-key",
			KeyPrefix:        apiPrefix,
			KeyHash:          apiHash,
			Scopes:           []string{"tickets:read", "tickets:write"},
		}); err != nil {
			return err
		}
		if _, err := q.CreateAPIKey(ctx, db.CreateAPIKeyParams{
			ID:               mustV7(t),
			TenantID:         tenantAID,
			ServiceAccountID: saID,
			Name:             "expired-key",
			KeyPrefix:        expPrefix,
			KeyHash:          expHash,
			Scopes:           []string{"tickets:read"},
			ExpiresAt:        pgtype.Timestamptz{Time: time.Now().Add(-time.Hour), Valid: true},
		}); err != nil {
			return err
		}
		revID := mustV7(t)
		if _, err := q.CreateAPIKey(ctx, db.CreateAPIKeyParams{
			ID:               revID,
			TenantID:         tenantAID,
			ServiceAccountID: saID,
			Name:             "revoked-key",
			KeyPrefix:        revPrefix,
			KeyHash:          revHash,
			Scopes:           []string{"tickets:read"},
		}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE core.api_keys SET revoked_at = now() WHERE id = $1`, revID)
		return err
	}); err != nil {
		t.Fatalf("seed tenant A: %v", err)
	}

	// Create Tenant B, org_unit B1, membership B.
	if err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantBID,
		UserID:        userID,
		TraceID:       trace,
		PrincipalType: txmanager.PrincipalSystem,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantBID,
			Slug:        tenantBSlug,
			Name:        "Tenant Beta",
			Status:      "active",
			ThemeTokens: []byte(`{}`),
		}); err != nil {
			return err
		}
		if _, err := q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:       ouB1,
			TenantID: tenantBID,
			Kind:     "branch",
			Code:     "BR_B1",
			Name:     "Beta Branch 1",
		}); err != nil {
			return err
		}
		_, err := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:               mB,
			TenantID:         tenantBID,
			UserID:           userID,
			DefaultOrgUnitID: uuid.NullUUID{UUID: ouB1, Valid: true},
			Roles:            []string{"director"},
			Status:           "active",
		})
		return err
	}); err != nil {
		t.Fatalf("seed tenant B: %v", err)
	}

	// Create Tenant C (Alice has NO membership here).
	if err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantCID,
		UserID:        userID,
		TraceID:       trace,
		PrincipalType: txmanager.PrincipalSystem,
	}, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantCID,
			Slug:        tenantCSlug,
			Name:        "Tenant Gamma",
			Status:      "active",
			ThemeTokens: []byte(`{}`),
		})
		return err
	}); err != nil {
		t.Fatalf("seed tenant C: %v", err)
	}

	return iamFixture{
		userID:       userID,
		email:        email,
		password:     password,
		tenantAID:    tenantAID,
		tenantASlug:  tenantASlug,
		orgUnitA1ID:  ouA1,
		tenantBID:    tenantBID,
		tenantBSlug:  tenantBSlug,
		orgUnitB1ID:  ouB1,
		tenantCID:    tenantCID,
		tenantCSlug:  tenantCSlug,
		serviceAccID: saID,
		apiKeyRaw:    apiRaw,
		expiredKey:   expRaw,
		revokedKey:   revRaw,
	}
}

func startTestAuthServer(t *testing.T, tm *txmanager.TxManager) (string, iamv1connect.AuthServiceClient) {
	t.Helper()
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	cedarEng, err := iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
	if err != nil {
		t.Fatalf("NewCedarEngine: %v", err)
	}
	svc, err := iam.NewAuthService(iam.AuthServiceConfig{
		TxManager: tm,
		Cedar:     cedarEng,
		JWTSecret: integrationJWTSecret,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("NewAuthService: %v", err)
	}

	rpc := connect.NewServer(
		errcontract.NewInterceptor(logger),
		iam.AuthInterceptor(iam.AuthConfig{
			TxManager: tm,
			JWTSecret: integrationJWTSecret,
			Logger:    logger,
		}),
	)
	iamv1connect.RegisterAuthServiceHandler(rpc, svc)

	mux := http.NewServeMux()
	connecthttp.Mount(mux, rpc)

	srv := httptest.NewServer(obs.TraceMiddleware(mux, logger, obs.NewMetrics()))
	t.Cleanup(srv.Close)

	client := iamv1connect.NewAuthServiceClient(connect.NewClient(
		connecthttp.NewTransport(srv.Client(), srv.URL),
	))
	return srv.URL, client
}

func assertConnectErrCode(t *testing.T, err error, wantCode connect.Code, wantDetailCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected connect error %v, got nil", wantCode)
	}
	var cErr *connect.Error
	if !errors.As(err, &cErr) {
		t.Fatalf("expected *connect.Error, got %T (%v)", err, err)
	}
	if cErr.Code() != wantCode {
		t.Fatalf("connect code = %v, want %v (msg=%q)", cErr.Code(), wantCode, cErr.Message())
	}
	if wantDetailCode != "" {
		found := false
		for _, d := range cErr.Details() {
			var ed errv1.ErrorDetail
			if uErr := proto.Unmarshal(d.Value, &ed); uErr == nil && ed.GetCode() == wantDetailCode {
				found = true
				if ed.GetTraceId() == "" {
					t.Fatal("expected non-empty trace_id in ErrorDetail")
				}
				break
			}
		}
		if !found {
			t.Fatalf("expected ErrorDetail code %q in connect details", wantDetailCode)
		}
	}
}

func parseSetCookies(rawHeaders []string) map[string]*http.Cookie {
	resp := &http.Response{Header: http.Header{"Set-Cookie": rawHeaders}}
	out := make(map[string]*http.Cookie)
	for _, c := range resp.Cookies() {
		out[c.Name] = c
	}
	return out
}

func TestAuthService_FullLifecycleAndCSRFIsolation(t *testing.T) {
	tm := mustTestTxManager(t)
	fix := seedIAMFixture(t, tm)
	_, client := startTestAuthServer(t, tm)

	// 1. Validation failure (bad email), invalid credentials, and non-member tenant slug must fail closed.
	_, err := client.Login(context.Background(), &iamv1.LoginRequest{
		Email:    "not-an-email",
		Password: "short",
	})
	assertConnectErrCode(t, err, connect.CodeInvalidArgument, "VALIDATION_FAILED")

	_, err = client.Login(context.Background(), &iamv1.LoginRequest{
		Email:    fix.email,
		Password: "WrongPassword123!",
	})
	assertConnectErrCode(t, err, connect.CodeUnauthenticated, "UNAUTHENTICATED")

	_, err = client.Login(context.Background(), &iamv1.LoginRequest{
		Email:    "unknown-" + fix.email,
		Password: fix.password,
	})
	assertConnectErrCode(t, err, connect.CodeUnauthenticated, "UNAUTHENTICATED")

	_, err = client.Login(context.Background(), &iamv1.LoginRequest{
		Email:      fix.email,
		Password:   fix.password,
		TenantSlug: fix.tenantCSlug,
	})
	assertConnectErrCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// 2. Successful Login targeting Tenant A.
	loginCtx, loginCall := connect.NewClientContext(context.Background())
	loginResp, err := client.Login(loginCtx, &iamv1.LoginRequest{
		Email:      fix.email,
		Password:   fix.password,
		TenantSlug: fix.tenantASlug,
	})
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}
	if loginResp.GetAccessToken() == "" || loginResp.GetRefreshToken() == "" || loginResp.GetCsrfToken() == "" {
		t.Fatal("expected access, refresh, and csrf tokens on LoginResponse")
	}
	if loginResp.GetPrincipal().GetActiveTenantId() != fix.tenantAID.String() {
		t.Fatalf("active tenant = %s, want %s", loginResp.GetPrincipal().GetActiveTenantId(), fix.tenantAID)
	}
	if len(loginResp.GetMemberships()) != 2 {
		t.Fatalf("expected 2 memberships, got %d", len(loginResp.GetMemberships()))
	}

	cookies := parseSetCookies(loginCall.ResponseHeader().Values("Set-Cookie"))
	sessCookie := cookies[iam.SessionCookieName]
	csrfCookie := cookies[iam.CSRFCookieName]
	if sessCookie == nil || !sessCookie.HttpOnly || sessCookie.SameSite != http.SameSiteLaxMode {
		t.Fatalf("missing or insecure ygg_session cookie: %+v", sessCookie)
	}
	if csrfCookie == nil || csrfCookie.Value != loginResp.GetCsrfToken() {
		t.Fatalf("missing or mismatched ygg_csrf cookie: %+v", csrfCookie)
	}

	// 3. Me with Bearer JWT succeeds.
	jwtCtx, jwtCall := connect.NewClientContext(context.Background())
	jwtCall.RequestHeader().Set("Authorization", "Bearer "+loginResp.GetAccessToken())
	meJWT, err := client.Me(jwtCtx, &iamv1.MeRequest{})
	if err != nil {
		t.Fatalf("Me with Bearer JWT failed: %v", err)
	}
	if meJWT.GetPrincipal().GetEmail() != fix.email || meJWT.GetPrincipal().GetActiveTenantId() != fix.tenantAID.String() {
		t.Fatalf("unexpected Me principal: %+v", meJWT.GetPrincipal())
	}

	// 4. Me with opaque ygg_session cookie (read-only RPC without CSRF header) succeeds.
	cookieHeader := sessCookie.Name + "=" + sessCookie.Value + "; " + csrfCookie.Name + "=" + csrfCookie.Value
	cookieMeCtx, cookieMeCall := connect.NewClientContext(context.Background())
	cookieMeCall.RequestHeader().Set("Cookie", cookieHeader)
	meCookie, err := client.Me(cookieMeCtx, &iamv1.MeRequest{})
	if err != nil {
		t.Fatalf("Me with ygg_session cookie failed: %v", err)
	}
	if meCookie.GetPrincipal().GetUserId() != fix.userID.String() {
		t.Fatalf("Me cookie user_id mismatch: %s", meCookie.GetPrincipal().GetUserId())
	}

	// 5. SwitchTenantBranch with cookie WITHOUT X-CSRF-Token or WRONG X-CSRF-Token must fail!
	noCSRFCtx, noCSRFCall := connect.NewClientContext(context.Background())
	noCSRFCall.RequestHeader().Set("Cookie", cookieHeader)
	_, err = client.SwitchTenantBranch(noCSRFCtx, &iamv1.SwitchTenantBranchRequest{
		TenantId:  fix.tenantBID.String(),
		OrgUnitId: fix.orgUnitB1ID.String(),
	})
	assertConnectErrCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	badCSRFCtx, badCSRFCall := connect.NewClientContext(context.Background())
	badCSRFCall.RequestHeader().Set("Cookie", cookieHeader)
	badCSRFCall.RequestHeader().Set(iam.CSRFHeaderName, "wrong-csrf-token")
	_, err = client.SwitchTenantBranch(badCSRFCtx, &iamv1.SwitchTenantBranchRequest{
		TenantId:  fix.tenantBID.String(),
		OrgUnitId: fix.orgUnitB1ID.String(),
	})
	assertConnectErrCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// 6. Cross-tenant org_unit (Tenant B + OrgUnit A1) must be rejected by RLS!
	crossOUCtx, crossOUCall := connect.NewClientContext(context.Background())
	crossOUCall.RequestHeader().Set("Cookie", cookieHeader)
	crossOUCall.RequestHeader().Set(iam.CSRFHeaderName, loginResp.GetCsrfToken())
	_, err = client.SwitchTenantBranch(crossOUCtx, &iamv1.SwitchTenantBranchRequest{
		TenantId:  fix.tenantBID.String(),
		OrgUnitId: fix.orgUnitA1ID.String(),
	})
	assertConnectErrCode(t, err, connect.CodeNotFound, "NOT_FOUND")

	// 7. Switching to non-member Tenant C must fail.
	nonMemberCtx, nonMemberCall := connect.NewClientContext(context.Background())
	nonMemberCall.RequestHeader().Set("Cookie", cookieHeader)
	nonMemberCall.RequestHeader().Set(iam.CSRFHeaderName, loginResp.GetCsrfToken())
	_, err = client.SwitchTenantBranch(nonMemberCtx, &iamv1.SwitchTenantBranchRequest{
		TenantId: fix.tenantCID.String(),
	})
	assertConnectErrCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// 8. Valid SwitchTenantBranch to Tenant B + OrgUnit B1 updates session & JWT.
	switchCtx, switchCall := connect.NewClientContext(context.Background())
	switchCall.RequestHeader().Set("Cookie", cookieHeader)
	switchCall.RequestHeader().Set(iam.CSRFHeaderName, loginResp.GetCsrfToken())
	switchResp, err := client.SwitchTenantBranch(switchCtx, &iamv1.SwitchTenantBranchRequest{
		TenantId:  fix.tenantBID.String(),
		OrgUnitId: fix.orgUnitB1ID.String(),
	})
	if err != nil {
		t.Fatalf("SwitchTenantBranch failed: %v", err)
	}
	if switchResp.GetPrincipal().GetActiveTenantId() != fix.tenantBID.String() ||
		switchResp.GetPrincipal().GetActiveOrgUnitId() != fix.orgUnitB1ID.String() {
		t.Fatalf("unexpected switched principal: %+v", switchResp.GetPrincipal())
	}
	if len(switchResp.GetPrincipal().GetRoles()) != 1 || switchResp.GetPrincipal().GetRoles()[0] != "director" {
		t.Fatalf("expected director role on Tenant B, got %v", switchResp.GetPrincipal().GetRoles())
	}

	// Cookie session must now reflect Tenant B on Me.
	cookieMeCtx2, cookieMeCall2 := connect.NewClientContext(context.Background())
	cookieMeCall2.RequestHeader().Set("Cookie", cookieHeader)
	meAfterSwitch, err := client.Me(cookieMeCtx2, &iamv1.MeRequest{})
	if err != nil {
		t.Fatalf("Me after switch failed: %v", err)
	}
	if meAfterSwitch.GetPrincipal().GetActiveTenantId() != fix.tenantBID.String() {
		t.Fatalf("session did not persist Tenant B switch: %s", meAfterSwitch.GetPrincipal().GetActiveTenantId())
	}

	// 9. Refresh rotates tokens and invalidates the old refresh token.
	refCtx, refCall := connect.NewClientContext(context.Background())
	refResp, err := client.Refresh(refCtx, &iamv1.RefreshRequest{
		RefreshToken: loginResp.GetRefreshToken(),
	})
	if err != nil {
		t.Fatalf("Refresh failed: %v", err)
	}
	if refResp.GetRefreshToken() == loginResp.GetRefreshToken() || refResp.GetCsrfToken() == loginResp.GetCsrfToken() {
		t.Fatal("Refresh must rotate refresh and csrf tokens")
	}
	if refResp.GetPrincipal().GetActiveTenantId() != fix.tenantBID.String() {
		t.Fatalf("refreshed principal should retain Tenant B, got %s", refResp.GetPrincipal().GetActiveTenantId())
	}

	// Reusing old refresh token must fail.
	_, err = client.Refresh(context.Background(), &iamv1.RefreshRequest{
		RefreshToken: loginResp.GetRefreshToken(),
	})
	assertConnectErrCode(t, err, connect.CodeUnauthenticated, "UNAUTHENTICATED")

	// Extract rotated session/csrf cookies for Logout.
	rotCookies := parseSetCookies(refCall.ResponseHeader().Values("Set-Cookie"))
	rotSess := rotCookies[iam.SessionCookieName]
	rotCSRF := rotCookies[iam.CSRFCookieName]
	if rotSess == nil || rotCSRF == nil {
		t.Fatalf("expected rotated cookies on Refresh: %+v", rotCookies)
	}
	rotCookieHeader := rotSess.Name + "=" + rotSess.Value + "; " + rotCSRF.Name + "=" + rotCSRF.Value

	// 10. Logout with rotated cookie + CSRF revokes session and clears cookies.
	logoutCtx, logoutCall := connect.NewClientContext(context.Background())
	logoutCall.RequestHeader().Set("Cookie", rotCookieHeader)
	logoutCall.RequestHeader().Set(iam.CSRFHeaderName, refResp.GetCsrfToken())
	if _, err := client.Logout(logoutCtx, &iamv1.LogoutRequest{}); err != nil {
		t.Fatalf("Logout failed: %v", err)
	}

	cleared := parseSetCookies(logoutCall.ResponseHeader().Values("Set-Cookie"))
	if cleared[iam.SessionCookieName] == nil || cleared[iam.SessionCookieName].MaxAge >= 0 {
		t.Fatalf("expected cleared ygg_session cookie on Logout, got %+v", cleared[iam.SessionCookieName])
	}

	// Revoked session cookie and refresh token must no longer authenticate.
	revokedMeCtx, revokedMeCall := connect.NewClientContext(context.Background())
	revokedMeCall.RequestHeader().Set("Cookie", rotCookieHeader)
	_, err = client.Me(revokedMeCtx, &iamv1.MeRequest{})
	assertConnectErrCode(t, err, connect.CodeUnauthenticated, "UNAUTHENTICATED")

	_, err = client.Refresh(context.Background(), &iamv1.RefreshRequest{
		RefreshToken: refResp.GetRefreshToken(),
	})
	assertConnectErrCode(t, err, connect.CodeUnauthenticated, "UNAUTHENTICATED")
}

func TestAuthService_SpoofedHeadersAndAPIKeys(t *testing.T) {
	tm := mustTestTxManager(t)
	fix := seedIAMFixture(t, tm)
	_, client := startTestAuthServer(t, tm)

	// Spoofed X-Tenant-Id / X-User-Id without valid token must be rejected (H-3).
	spoofCtx, spoofCall := connect.NewClientContext(context.Background())
	spoofCall.RequestHeader().Set("X-Tenant-Id", fix.tenantAID.String())
	spoofCall.RequestHeader().Set("X-User-Id", fix.userID.String())
	_, err := client.Me(spoofCtx, &iamv1.MeRequest{})
	assertConnectErrCode(t, err, connect.CodeUnauthenticated, "UNAUTHENTICATED")

	// Login to get Tenant A JWT, then send spoofed Tenant B / random User headers.
	loginResp, err := client.Login(context.Background(), &iamv1.LoginRequest{
		Email:      fix.email,
		Password:   fix.password,
		TenantSlug: fix.tenantASlug,
	})
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}

	authedSpoofCtx, authedSpoofCall := connect.NewClientContext(context.Background())
	authedSpoofCall.RequestHeader().Set("Authorization", "Bearer "+loginResp.GetAccessToken())
	authedSpoofCall.RequestHeader().Set("X-Tenant-Id", fix.tenantBID.String())
	authedSpoofCall.RequestHeader().Set("X-User-Id", uuid.New().String())
	meResp, err := client.Me(authedSpoofCtx, &iamv1.MeRequest{})
	if err != nil {
		t.Fatalf("Me with JWT failed: %v", err)
	}
	if meResp.GetPrincipal().GetActiveTenantId() != fix.tenantAID.String() ||
		meResp.GetPrincipal().GetUserId() != fix.userID.String() {
		t.Fatalf("spoofed headers leaked into principal: %+v", meResp.GetPrincipal())
	}

	// API Key (Bearer ygg_...) authenticates ServiceAccount.
	apiCtx, apiCall := connect.NewClientContext(context.Background())
	apiCall.RequestHeader().Set("Authorization", "Bearer "+fix.apiKeyRaw)
	meAPI, err := client.Me(apiCtx, &iamv1.MeRequest{})
	if err != nil {
		t.Fatalf("Me with API key failed: %v", err)
	}
	if meAPI.GetPrincipal().GetPrincipalType() != string(txmanager.PrincipalServiceAccount) ||
		meAPI.GetPrincipal().GetActiveTenantId() != fix.tenantAID.String() ||
		meAPI.GetPrincipal().GetUserId() != fix.serviceAccID.String() {
		t.Fatalf("unexpected ServiceAccount principal from API key: %+v", meAPI.GetPrincipal())
	}

	// Verify last_used_at was updated inside tenant-scoped RLS transaction.
	var lastUsed pgtype.Timestamptz
	if err := tm.WithinTx(context.Background(), txmanager.TxContext{
		TenantID:      fix.tenantAID,
		UserID:        fix.serviceAccID,
		TraceID:       "verify-apikey-last-used",
		PrincipalType: txmanager.PrincipalServiceAccount,
	}, func(tx pgx.Tx) error {
		return tx.QueryRow(context.Background(),
			`SELECT last_used_at FROM core.api_keys WHERE key_hash = $1`,
			iam.HashToken(fix.apiKeyRaw),
		).Scan(&lastUsed)
	}); err != nil {
		t.Fatalf("query api_keys.last_used_at: %v", err)
	}
	if !lastUsed.Valid {
		t.Fatal("expected api_keys.last_used_at to be set after API key auth")
	}

	// Cedar forbids ServiceAccount from SwitchTenantBranch even with valid API key.
	apiSwitchCtx, apiSwitchCall := connect.NewClientContext(context.Background())
	apiSwitchCall.RequestHeader().Set("Authorization", "Bearer "+fix.apiKeyRaw)
	_, err = client.SwitchTenantBranch(apiSwitchCtx, &iamv1.SwitchTenantBranchRequest{
		TenantId: fix.tenantBID.String(),
	})
	assertConnectErrCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// Expired and revoked API keys must fail with Unauthenticated.
	for _, badKey := range []string{fix.expiredKey, fix.revokedKey, "ygg_live_nonexistent"} {
		badCtx, badCall := connect.NewClientContext(context.Background())
		badCall.RequestHeader().Set("Authorization", "Bearer "+badKey)
		_, err := client.Me(badCtx, &iamv1.MeRequest{})
		assertConnectErrCode(t, err, connect.CodeUnauthenticated, "UNAUTHENTICATED")
	}
}

func TestAuthMiddleware_HTTPAndCSRF(t *testing.T) {
	tm := mustTestTxManager(t)
	fix := seedIAMFixture(t, tm)
	_, client := startTestAuthServer(t, tm)

	loginCtx, loginCall := connect.NewClientContext(context.Background())
	loginResp, err := client.Login(loginCtx, &iamv1.LoginRequest{
		Email:      fix.email,
		Password:   fix.password,
		TenantSlug: fix.tenantASlug,
	})
	if err != nil {
		t.Fatalf("Login failed: %v", err)
	}
	cookies := parseSetCookies(loginCall.ResponseHeader().Values("Set-Cookie"))
	sessCookie := cookies[iam.SessionCookieName]
	csrfCookie := cookies[iam.CSRFCookieName]

	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	mux := http.NewServeMux()
	mux.HandleFunc("/public", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "public")
	})
	mux.HandleFunc("/protected", func(w http.ResponseWriter, r *http.Request) {
		p := iam.PrincipalFromContext(r.Context())
		_ = json.NewEncoder(w).Encode(map[string]any{
			"authenticated": p.Authenticated,
			"obs_tenant_id": obs.TenantIDFromContext(r.Context()),
			"obs_user_id":   obs.UserIDFromContext(r.Context()),
		})
	})

	handler := obs.TraceMiddleware(
		iam.AuthMiddleware(iam.AuthConfig{
			TxManager:   tm,
			JWTSecret:   integrationJWTSecret,
			Logger:      logger,
			PublicPaths: map[string]bool{"/public": true},
		}, mux),
		logger,
		obs.NewMetrics(),
	)

	// Public route passes without auth.
	req := httptest.NewRequest(http.MethodGet, "/public", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /public status = %d, want 200", rec.Code)
	}

	// Protected route with spoofed headers only -> 401 JSON ErrorDetail.
	req = httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.Header.Set("X-Tenant-Id", fix.tenantAID.String())
	req.Header.Set("X-User-Id", fix.userID.String())
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("GET /protected unauthenticated status = %d, want 401", rec.Code)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("expected application/json error content-type, got %q", rec.Header().Get("Content-Type"))
	}

	// GET /protected with ygg_session cookie (no CSRF) -> 200 and sets obs tenant/user IDs.
	req = httptest.NewRequest(http.MethodGet, "/protected", nil)
	req.AddCookie(sessCookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /protected with cookie status = %d, want 200", rec.Code)
	}
	var payload map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode /protected body: %v", err)
	}
	if payload["obs_tenant_id"] != fix.tenantAID.String() || payload["obs_user_id"] != fix.userID.String() {
		t.Fatalf("obs context IDs missing/mismatched: %+v", payload)
	}

	// POST /protected with cookie and missing CSRF -> 403 Forbidden.
	req = httptest.NewRequest(http.MethodPost, "/protected", nil)
	req.AddCookie(sessCookie)
	req.AddCookie(csrfCookie)
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("POST /protected without CSRF status = %d, want 403", rec.Code)
	}

	// POST /protected with cookie and valid X-CSRF-Token -> 200 OK.
	req = httptest.NewRequest(http.MethodPost, "/protected", nil)
	req.AddCookie(sessCookie)
	req.AddCookie(csrfCookie)
	req.Header.Set(iam.CSRFHeaderName, loginResp.GetCsrfToken())
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /protected with valid CSRF status = %d, want 200", rec.Code)
	}

	// POST /protected with Bearer JWT (no CSRF required) -> 200 OK.
	req = httptest.NewRequest(http.MethodPost, "/protected", nil)
	req.Header.Set("Authorization", "Bearer "+loginResp.GetAccessToken())
	rec = httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /protected with Bearer JWT status = %d, want 200", rec.Code)
	}
}
