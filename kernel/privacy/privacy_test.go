package privacy_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	privacyv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/privacy/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/privacy/v1/privacyv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/privacy"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/vault"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

func TestPrivacyEncryptDecryptCryptoShredRLSAndErasureWorkflow(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Second)
	defer cancel()

	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, 0)

	tenA := testkit.CreateTenant(t, ctx, env)
	tenB := testkit.CreateTenant(t, ctx, env)

	sysCtxA := txmanager.TxContext{
		TenantID: tenA.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("priv-a"), PrincipalType: txmanager.PrincipalSystem,
	}
	sysCtxB := txmanager.TxContext{
		TenantID: tenB.ID, UserID: testkit.MustUUIDv7(t), TraceID: testkit.NewTraceID("priv-b"), PrincipalType: txmanager.PrincipalSystem,
	}
	orgA := testkit.CreateOrgUnit(t, ctx, env, sysCtxA, "company", "HQ", "HQ", uuid.NullUUID{})
	orgB := testkit.CreateOrgUnit(t, ctx, env, sysCtxB, "company", "HQB", "HQB", uuid.NullUUID{})

	adminA := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	testkit.CreateMembership(t, ctx, env, sysCtxA, adminA.ID, uuid.NullUUID{UUID: orgA.ID, Valid: true}, "admin")

	memberA := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	testkit.CreateMembership(t, ctx, env, sysCtxA, memberA.ID, uuid.NullUUID{UUID: orgA.ID, Valid: true}, "member")

	adminB := testkit.CreateUser(t, ctx, env, testkit.WithUserPassword("Yggdrasil-T3st!"))
	testkit.CreateMembership(t, ctx, env, sysCtxB, adminB.ID, uuid.NullUUID{UUID: orgB.ID, Valid: true}, "admin")

	kek := make([]byte, 32)
	_, _ = rand.Read(kek)
	keyProv, err := vault.NewEnvKeyProvider(1, map[int32][]byte{1: kek})
	if err != nil {
		t.Fatalf("NewEnvKeyProvider: %v", err)
	}

	jwtSecret := []byte("ygg-privacy-test-jwt-secret-key!")
	queueName := "priv_" + uuid.NewString()[:8]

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

	svc, err := privacy.NewService(privacy.ServiceConfig{
		TxManager:   env.TxManager,
		KeyProvider: keyProv,
		Jobs:        jobSvc,
		JobQueue:    queueName,
		Logger:      logger,
	})
	if err != nil {
		t.Fatalf("privacy.NewService: %v", err)
	}
	if err := svc.RegisterWorkers(jobSvc); err != nil {
		t.Fatalf("RegisterWorkers: %v", err)
	}

	var eraserCalls atomic.Int32
	svc.RegisterEraser("customer", func(_ context.Context, _ pgx.Tx, _ txmanager.TxContext, _ db.CoreErasureRequest) error {
		eraserCalls.Add(1)
		return nil
	})

	rpcHandler, err := privacy.NewRPCHandler(privacy.RPCHandlerConfig{Service: svc, Logger: logger})
	if err != nil {
		t.Fatalf("NewRPCHandler: %v", err)
	}

	authCfg := &iam.AuthConfig{TxManager: env.TxManager, JWTSecret: jwtSecret, Logger: logger}
	authSvc, _ := iam.NewAuthService(iam.AuthServiceConfig{TxManager: env.TxManager, JWTSecret: jwtSecret, Logger: logger})
	application, err := app.New(app.Config{
		AppName:       "ygg-privacy-test",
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
	login := func(email string) string {
		res, lErr := authClient.Login(ctx, &iamv1.LoginRequest{Email: email, Password: "Yggdrasil-T3st!"})
		if lErr != nil {
			t.Fatalf("Login(%s): %v", email, lErr)
		}
		return res.GetAccessToken()
	}
	tokAdminA := login(adminA.Email)
	tokMemberA := login(memberA.Email)
	tokAdminB := login(adminB.Email)

	withBearer := func(tok string) context.Context {
		c, call := connect.NewClientContext(ctx)
		call.RequestHeader().Set("Authorization", "Bearer "+tok)
		return c
	}

	client := privacyv1connect.NewPrivacyServiceClient(connect.NewClient(transport))

	// 1. Encrypt & Decrypt PII for Subject 1 in Tenant A + AAD verification.
	tcA := txmanager.TxContext{TenantID: tenA.ID, UserID: adminA.ID, TraceID: testkit.NewTraceID("priv-tcA"), PrincipalType: txmanager.PrincipalUser}
	tcB := txmanager.TxContext{TenantID: tenB.ID, UserID: adminB.ID, TraceID: testkit.NewTraceID("priv-tcB"), PrincipalType: txmanager.PrincipalUser}
	subject1 := testkit.MustUUIDv7(t)
	plain := []byte("3174010101900001")

	sealed, err := svc.EncryptPII(ctx, tcA, "customer", subject1, "nik", plain)
	if err != nil {
		t.Fatalf("EncryptPII: %v", err)
	}
	if bytes.Contains(sealed, plain) {
		t.Fatal("sealed PII must not contain plaintext")
	}
	got, err := svc.DecryptPII(ctx, tcA, "customer", subject1, "nik", sealed)
	if err != nil {
		t.Fatalf("DecryptPII: %v", err)
	}
	if !bytes.Equal(got, plain) {
		t.Fatalf("DecryptPII = %q, want %q", got, plain)
	}
	if _, err := svc.DecryptPII(ctx, tcA, "customer", subject1, "wrong_field", sealed); err == nil {
		t.Fatal("expected AAD mismatch error on wrong field name")
	}

	// Cross-tenant RLS: Tenant B cannot decrypt Tenant A's subject.
	if _, err := svc.DecryptPII(ctx, tcB, "customer", subject1, "nik", sealed); !errors.Is(err, privacy.ErrSubjectShredded) {
		t.Fatalf("expected ErrSubjectShredded cross-tenant, got %v", err)
	}

	// 2. RBAC & Retention Policy RPC.
	if _, err := client.UpsertRetentionPolicy(withBearer(tokMemberA), &privacyv1.UpsertRetentionPolicyRequest{
		EntityType:    "helpdesk.ticket",
		RetentionDays: 365,
		Action:        "crypto_shred",
		IsActive:      true,
	}); connect.CodeOf(err) != connect.CodePermissionDenied {
		t.Fatalf("expected PermissionDenied for member, got %v", err)
	}

	polResp, err := client.UpsertRetentionPolicy(withBearer(tokAdminA), &privacyv1.UpsertRetentionPolicyRequest{
		EntityType:    "helpdesk.ticket",
		RetentionDays: 365,
		Action:        "crypto_shred",
		IsActive:      true,
	})
	if err != nil || polResp.GetPolicy().GetRetentionDays() != 365 {
		t.Fatalf("UpsertRetentionPolicy: %v", err)
	}

	// 3. Request & Approve Erasure -> River worker executes CryptoShredSubject + EntityEraser.
	reqResp, err := client.RequestErasure(withBearer(tokAdminA), &privacyv1.RequestErasureRequest{
		SubjectType: "customer",
		SubjectId:   subject1.String(),
		Reason:      "UU PDP Article 8 deletion request",
	})
	if err != nil {
		t.Fatalf("RequestErasure: %v", err)
	}
	reqID := reqResp.GetRequest().GetId()

	// Cross-tenant approve must fail (NotFound via RLS).
	if _, err := client.ApproveErasure(withBearer(tokAdminB), &privacyv1.ApproveErasureRequest{Id: reqID}); connect.CodeOf(err) != connect.CodeNotFound {
		t.Fatalf("expected CodeNotFound cross-tenant ApproveErasure, got %v", err)
	}

	if _, err := client.ApproveErasure(withBearer(tokAdminA), &privacyv1.ApproveErasureRequest{Id: reqID}); err != nil {
		t.Fatalf("ApproveErasure: %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	completed := false
	for time.Now().Before(deadline) {
		listResp, lErr := client.ListErasureRequests(withBearer(tokAdminA), &privacyv1.ListErasureRequestsRequest{})
		if lErr == nil && len(listResp.GetItems()) == 1 && listResp.GetItems()[0].GetStatus() == "completed" {
			completed = true
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !completed {
		t.Fatal("erasure request did not complete within 5s")
	}
	if eraserCalls.Load() != 1 {
		t.Fatalf("expected eraser callback count=1, got %d", eraserCalls.Load())
	}

	// 4. After crypto-shredding, DecryptPII and new EncryptPII must fail permanently.
	if _, err := svc.DecryptPII(ctx, tcA, "customer", subject1, "nik", sealed); !errors.Is(err, privacy.ErrSubjectShredded) {
		t.Fatalf("expected ErrSubjectShredded after erasure, got %v", err)
	}
	if _, err := svc.EncryptPII(ctx, tcA, "customer", subject1, "nik", plain); err == nil {
		t.Fatal("expected EncryptPII to fail for shredded subject")
	}

	// 5. Verify audit log redaction on core.pii_key_rings.
	var rawAuditCount int
	if err := env.TxManager.WithinSystemTx(ctx, testkit.NewTraceID("priv-audit"), adminA.ID, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `
			SELECT COUNT(*) FROM core.audit_logs
			WHERE tenant_id = $1 AND table_name = 'pii_key_rings'
			  AND (new_data->>'wrapped_dek_ciphertext' = '[REDACTED]' OR old_data->>'wrapped_dek_ciphertext' = '[REDACTED]')`,
			tenA.ID,
		).Scan(&rawAuditCount)
	}); err != nil {
		t.Fatalf("query audit_logs: %v", err)
	}
	if rawAuditCount == 0 {
		t.Fatal("expected redacted wrapped_dek_ciphertext in core.audit_logs")
	}
}
