package iam_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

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

func TestAPIKeyLifecycleScopeEnforcementAndRedaction(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	tenA := testkit.CreateTenant(t, ctx, env)
	tenB := testkit.CreateTenant(t, ctx, env)
	orgA := testkit.CreateOrgUnit(t, ctx, env, txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("org-a"), PrincipalType: txmanager.PrincipalSystem,
	}, "company", "HQA", "HQ A", uuid.NullUUID{})
	adminUser := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	_ = testkit.CreateMembership(t, ctx, env, txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("mem-a"), PrincipalType: txmanager.PrincipalSystem,
	}, adminUser.ID, uuid.NullUUID{UUID: orgA.ID, Valid: true}, "admin")

	var logBuf syncBuffer
	logger := obs.NewLogger(&logBuf, 0)
	jwtSecret := []byte("yggdrasil-apikey-test-jwt-secret!!")

	authSvc, err := iam.NewAuthService(iam.AuthServiceConfig{
		TxManager: env.TxManager,
		JWTSecret: jwtSecret,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("iam.NewAuthService: %v", err)
	}
	iamKeySvc, err := iam.NewIAMService(iam.IAMServiceConfig{
		TxManager: env.TxManager,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("iam.NewIAMService: %v", err)
	}

	mux := http.NewServeMux()
	rpc := connect.NewServer(
		errcontract.NewInterceptor(logger),
		iam.AuthInterceptor(iam.AuthConfig{
			TxManager: env.TxManager,
			JWTSecret: jwtSecret,
			Logger:    logger,
		}),
	)
	iamv1connect.RegisterAuthServiceHandler(rpc, authSvc)
	if err := iamKeySvc.RegisterRoutes(mux, rpc); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}
	connecthttp.Mount(mux, rpc)

	srv := httptest.NewServer(obs.TraceMiddleware(mux, logger, obs.NewMetrics()))
	defer srv.Close()

	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	authClient := iamv1connect.NewAuthServiceClient(connect.NewClient(transport))
	iamClient := iamv1connect.NewIAMServiceClient(connect.NewClient(transport))

	loginResp, err := authClient.Login(ctx, &iamv1.LoginRequest{
		Email:      adminUser.Email,
		Password:   "Yggdrasil-T3st!",
		TenantSlug: tenA.Slug,
	})
	if err != nil {
		t.Fatalf("Login adminUser: %v", err)
	}

	adminCtx, adminCallInfo := connect.NewClientContext(ctx)
	adminCallInfo.RequestHeader().Set("Authorization", "Bearer "+loginResp.GetAccessToken())
	adminCallInfo.RequestHeader().Set("X-Trace-Id", testkit.NewTraceID("ak-admin"))

	saResp, err := iamClient.CreateServiceAccount(adminCtx, &iamv1.CreateServiceAccountRequest{
		Name:        "CI Integration Bot",
		Description: "Automated API Key client",
		Roles:       []string{"admin"},
	})
	if err != nil {
		t.Fatalf("CreateServiceAccount: %v", err)
	}
	saID := saResp.GetServiceAccount().GetId()

	// Create API Key scoped ONLY to reading API keys ("core.iam.api_keys.read").
	keyTraceID := testkit.NewTraceID("ak-create")
	createKeyCtx, createKeyInfo := connect.NewClientContext(ctx)
	createKeyInfo.RequestHeader().Set("Authorization", "Bearer "+loginResp.GetAccessToken())
	createKeyInfo.RequestHeader().Set("X-Trace-Id", keyTraceID)

	akResp, err := iamClient.CreateAPIKey(createKeyCtx, &iamv1.CreateAPIKeyRequest{
		ServiceAccountId: saID,
		Name:             "read-only-ci-key",
		Scopes:           []string{"core.iam.api_keys.read"},
		ExpiresInDays:    30,
	})
	if err != nil {
		t.Fatalf("CreateAPIKey: %v", err)
	}
	plaintext := akResp.GetPlaintextKey()
	if !strings.HasPrefix(plaintext, iam.APIKeyPrefix) {
		t.Fatalf("expected API key prefix %q, got %q", iam.APIKeyPrefix, plaintext)
	}
	keyID, err := uuid.Parse(akResp.GetApiKey().GetId())
	if err != nil {
		t.Fatalf("parse api key id: %v", err)
	}

	// Plaintext must NEVER appear in slog output or core.audit_logs.
	if strings.Contains(logBuf.String(), plaintext) {
		t.Fatal("SECURITY VIOLATION: plaintext API key appeared in structured logs")
	}
	_ = testkit.AssertAuditLogged(t, ctx, env, keyTraceID, "core", "api_keys", "INSERT", keyID)

	// DB stores only SHA-256 hash.
	sum := sha256.Sum256([]byte(plaintext))
	expectedHash := hex.EncodeToString(sum[:])
	var storedHash string
	tcA := txmanager.TxContext{TenantID: tenA.ID, UserID: adminUser.ID, TraceID: testkit.NewTraceID("chk-hash"), PrincipalType: txmanager.PrincipalUser}
	if err := env.TxManager.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT key_hash FROM core.api_keys WHERE id = $1`, keyID).Scan(&storedHash)
	}); err != nil {
		t.Fatalf("query stored key_hash: %v", err)
	}
	if storedHash != expectedHash {
		t.Fatalf("stored key_hash mismatch: got %q, want %q", storedHash, expectedHash)
	}

	// Authenticate using Bearer <plaintext> API Key.
	saCtx, saCallInfo := connect.NewClientContext(ctx)
	saCallInfo.RequestHeader().Set("Authorization", "Bearer "+plaintext)

	// Allowed scope ("core.iam.api_keys.read") succeeds!
	listResp, err := iamClient.ListAPIKeys(saCtx, &iamv1.ListAPIKeysRequest{})
	if err != nil {
		t.Fatalf("ListAPIKeys with scoped API key failed: %v", err)
	}
	if len(listResp.GetItems()) != 1 {
		t.Fatalf("expected 1 listed API key, got %d", len(listResp.GetItems()))
	}

	// Denied scope ("core.iam.api_keys.manage" not in scopes[]) fails with PermissionDenied!
	_, err = iamClient.CreateServiceAccount(saCtx, &iamv1.CreateServiceAccountRequest{
		Name: "Unauthorized Escape",
	})
	if err == nil {
		t.Fatal("expected ServiceAccount without core.iam.api_keys.manage scope to be denied")
	}
	if ce := new(connect.Error); !errors.As(err, &ce) || ce.Code() != connect.CodePermissionDenied {
		t.Fatalf("expected CodePermissionDenied for missing scope, got %v", err)
	}

	// RLS isolation between Tenant A and Tenant B.
	tcB := txmanager.TxContext{TenantID: tenB.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("rls-b"), PrincipalType: txmanager.PrincipalUser}
	testkit.AssertRLSIsolated(t, ctx, env, tcA, tcB, func(tx pgx.Tx) (int, error) {
		rows, err := db.New(tx).ListServiceAccounts(ctx)
		return len(rows), err
	})
	testkit.AssertRLSIsolated(t, ctx, env, tcA, tcB, func(tx pgx.Tx) (int, error) {
		rows, err := db.New(tx).ListAPIKeys(ctx, uuid.NullUUID{})
		return len(rows), err
	})

	// Revoke API key and verify subsequent call fails with Unauthenticated.
	revResp, err := iamClient.RevokeAPIKey(adminCtx, &iamv1.RevokeAPIKeyRequest{ApiKeyId: keyID.String()})
	if err != nil {
		t.Fatalf("RevokeAPIKey: %v", err)
	}
	if revResp.GetApiKey().GetRevokedAt() == nil {
		t.Fatal("expected revoked_at to be populated")
	}
	if _, err := iamClient.ListAPIKeys(saCtx, &iamv1.ListAPIKeysRequest{}); err == nil {
		t.Fatal("expected revoked API key to be rejected")
	}
}
