package admin_test

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	adminv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/admin/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/admin/v1/adminv1connect"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/admin"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"google.golang.org/protobuf/proto"
)

const defaultTestAppDSN = "postgres://ygg_app:ygg_app_dev_password@127.0.0.1:5432/yggdrasil?sslmode=disable"

var adminTestJWTSecret = []byte("yggdrasil-admin-integration-jwt-secret!")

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

	logger := obs.NewLogger(os.Stderr, slog.LevelError)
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

type adminFixture struct {
	tenantID       uuid.UUID
	tenantSlug     string
	otherTenantID  uuid.UUID
	otherSlug      string
	companyID      uuid.UUID
	branchAID      uuid.UUID
	branchBID      uuid.UUID
	adminID        uuid.UUID
	adminEmail     string
	operatorID     uuid.UUID
	operatorEmail  string
	operatorMemID  uuid.UUID
	otherAdminID   uuid.UUID
	otherAdminMail string
	password       string
	jobTenantID    int64
	jobOtherID     int64
}

func seedAdminFixture(t *testing.T, tm *txmanager.TxManager) adminFixture {
	t.Helper()
	ctx := context.Background()
	tenantID := mustV7(t)
	otherTenantID := mustV7(t)
	companyID := mustV7(t)
	branchAID := mustV7(t)
	branchBID := mustV7(t)
	adminID := mustV7(t)
	operatorID := mustV7(t)
	operatorMemID := mustV7(t)
	otherAdminID := mustV7(t)

	suffix := strings.ReplaceAll(adminID.String()[24:], "-", "")
	adminEmail := "adm-admin-" + suffix + "@example.com"
	operatorEmail := "adm-op-" + suffix + "@example.com"
	otherAdminMail := "adm-other-" + suffix + "@example.com"
	password := "Yggdrasil-Adm-S3cret!"
	pwHash, err := iam.HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	trace := "seed-admin-" + suffix

	if err := tm.WithinSystemTx(ctx, trace, uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		for _, u := range []struct {
			id    uuid.UUID
			email string
			name  string
		}{
			{adminID, adminEmail, "Tenant Admin"},
			{operatorID, operatorEmail, "Branch A Operator"},
			{otherAdminID, otherAdminMail, "Other Tenant Admin"},
		} {
			if _, err := q.CreateUser(ctx, db.CreateUserParams{
				ID:           u.id,
				Email:        u.email,
				PasswordHash: pwHash,
				DisplayName:  u.name,
				Locale:       "en-US",
				Timezone:     "UTC",
				IsActive:     true,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("seed users: %v", err)
	}

	tenantSlug := "adm-t1-" + suffix
	otherSlug := "adm-t2-" + suffix

	if err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        adminID,
		TraceID:       trace,
		PrincipalType: txmanager.PrincipalSystem,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantID,
			Slug:        tenantSlug,
			Name:        "Admin Primary Tenant",
			Status:      "active",
			ThemeTokens: []byte(`{}`),
		}); err != nil {
			return err
		}
		if _, err := q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:       companyID,
			TenantID: tenantID,
			Kind:     "company",
			Code:     "COMP_HQ",
			Name:     "Primary Company HQ",
		}); err != nil {
			return err
		}
		if _, err := q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:       branchAID,
			TenantID: tenantID,
			ParentID: uuid.NullUUID{UUID: companyID, Valid: true},
			Kind:     "branch",
			Code:     "BRANCH_A",
			Name:     "Branch A Jakarta",
		}); err != nil {
			return err
		}
		if _, err := q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:       branchBID,
			TenantID: tenantID,
			ParentID: uuid.NullUUID{UUID: companyID, Valid: true},
			Kind:     "branch",
			Code:     "BRANCH_B",
			Name:     "Branch B Bandung",
		}); err != nil {
			return err
		}
		if _, err := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:               mustV7(t),
			TenantID:         tenantID,
			UserID:           adminID,
			DefaultOrgUnitID: uuid.NullUUID{UUID: branchAID, Valid: true},
			Roles:            []string{"tenant_admin"},
			Status:           "active",
		}); err != nil {
			return err
		}
		if _, err := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:               operatorMemID,
			TenantID:         tenantID,
			UserID:           operatorID,
			DefaultOrgUnitID: uuid.NullUUID{UUID: branchAID, Valid: true},
			Roles:            []string{"operator"},
			Status:           "active",
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed primary tenant: %v", err)
	}

	if err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      otherTenantID,
		UserID:        otherAdminID,
		TraceID:       trace,
		PrincipalType: txmanager.PrincipalSystem,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateTenant(ctx, db.CreateTenantParams{
			ID:          otherTenantID,
			Slug:        otherSlug,
			Name:        "Other Isolated Tenant",
			Status:      "active",
			ThemeTokens: []byte(`{}`),
		}); err != nil {
			return err
		}
		if _, err := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:       mustV7(t),
			TenantID: otherTenantID,
			UserID:   otherAdminID,
			Roles:    []string{"tenant_admin"},
			Status:   "active",
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed other tenant: %v", err)
	}

	var jobTenantID, jobOtherID int64
	if err := tm.WithinSystemTx(ctx, trace, uuid.Nil, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx,
			`INSERT INTO core.river_job (state, kind, queue, args)
			 VALUES ('scheduled', 'notify.dispatch', 'default', jsonb_build_object('tenant_id', $1::text, 'ref', 't1'))
			 RETURNING id`,
			tenantID.String(),
		).Scan(&jobTenantID); err != nil {
			return err
		}
		return tx.QueryRow(ctx,
			`INSERT INTO core.river_job (state, kind, queue, args)
			 VALUES ('scheduled', 'notify.dispatch', 'default', jsonb_build_object('tenant_id', $1::text, 'ref', 't2'))
			 RETURNING id`,
			otherTenantID.String(),
		).Scan(&jobOtherID)
	}); err != nil {
		t.Fatalf("seed river jobs: %v", err)
	}

	return adminFixture{
		tenantID:       tenantID,
		tenantSlug:     tenantSlug,
		otherTenantID:  otherTenantID,
		otherSlug:      otherSlug,
		companyID:      companyID,
		branchAID:      branchAID,
		branchBID:      branchBID,
		adminID:        adminID,
		adminEmail:     adminEmail,
		operatorID:     operatorID,
		operatorEmail:  operatorEmail,
		operatorMemID:  operatorMemID,
		otherAdminID:   otherAdminID,
		otherAdminMail: otherAdminMail,
		password:       password,
		jobTenantID:    jobTenantID,
		jobOtherID:     jobOtherID,
	}
}

func startAdminTestServer(t *testing.T, tm *txmanager.TxManager) (iamv1connect.AuthServiceClient, adminv1connect.AdminServiceClient, *iam.CedarEngine) {
	t.Helper()
	logger := obs.NewLogger(os.Stderr, slog.LevelError)
	cedarEng, err := iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
	if err != nil {
		t.Fatalf("NewCedarEngine: %v", err)
	}
	bus, err := ha.NewBus(ha.BusConfig{
		TxManager: tm,
		ListenDSN: testAppDSN(),
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("ha.NewBus: %v", err)
	}

	authSvc, err := iam.NewAuthService(iam.AuthServiceConfig{
		TxManager: tm,
		Cedar:     cedarEng,
		JWTSecret: adminTestJWTSecret,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("NewAuthService: %v", err)
	}

	adminSvc, err := admin.NewService(admin.Config{
		TxManager: tm,
		Cedar:     cedarEng,
		Bus:       bus,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("admin.NewService: %v", err)
	}
	t.Cleanup(adminSvc.Close)

	adminRPC, err := admin.NewRPCHandler(admin.RPCHandlerConfig{
		Service: adminSvc,
		Logger:  logger,
	})
	if err != nil {
		t.Fatalf("admin.NewRPCHandler: %v", err)
	}

	rpc := connect.NewServer(
		errcontract.NewInterceptor(logger),
		iam.AuthInterceptor(iam.AuthConfig{
			TxManager: tm,
			JWTSecret: adminTestJWTSecret,
			Logger:    logger,
		}),
	)
	iamv1connect.RegisterAuthServiceHandler(rpc, authSvc)
	if err := adminRPC.RegisterRoutes(nil, rpc); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}

	mux := http.NewServeMux()
	connecthttp.Mount(mux, rpc)

	srv := httptest.NewServer(obs.TraceMiddleware(mux, logger, obs.NewMetrics()))
	t.Cleanup(srv.Close)

	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	return iamv1connect.NewAuthServiceClient(connect.NewClient(transport)),
		adminv1connect.NewAdminServiceClient(connect.NewClient(transport)),
		cedarEng
}

func loginToken(t *testing.T, client iamv1connect.AuthServiceClient, email, password, slug string) string {
	t.Helper()
	resp, err := client.Login(context.Background(), &iamv1.LoginRequest{
		Email:      email,
		Password:   password,
		TenantSlug: slug,
	})
	if err != nil {
		t.Fatalf("Login(%s): %v", email, err)
	}
	return resp.GetAccessToken()
}

func bearerCtx(token string) context.Context {
	ctx, call := connect.NewClientContext(context.Background())
	call.RequestHeader().Set("Authorization", "Bearer "+token)
	return ctx
}

func assertConnectErr(t *testing.T, err error, wantCode connect.Code, wantDetailCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected error %v (%s), got nil", wantCode, wantDetailCode)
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
			if proto.Unmarshal(d.Value, &ed) == nil && ed.GetCode() == wantDetailCode {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("expected ErrorDetail code %q in connect details", wantDetailCode)
		}
	}
}

func TestAdminUsersRolesBranchScopeAndDiagnostics(t *testing.T) {
	tm := mustTestTxManager(t)
	fix := seedAdminFixture(t, tm)
	authClient, adminClient, _ := startAdminTestServer(t, tm)

	adminTok := loginToken(t, authClient, fix.adminEmail, fix.password, fix.tenantSlug)
	opTok := loginToken(t, authClient, fix.operatorEmail, fix.password, fix.tenantSlug)
	otherAdminTok := loginToken(t, authClient, fix.otherAdminMail, fix.password, fix.otherSlug)

	// Non-admin operator is blocked across admin endpoints.
	_, err := adminClient.ListMembers(bearerCtx(opTok), &adminv1.ListMembersRequest{})
	assertConnectErr(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	_, err = adminClient.UpsertRole(bearerCtx(opTok), &adminv1.UpsertRoleRequest{
		Code:            "rogue_role",
		Name:            "Rogue",
		PermissionCodes: []string{"core.admin.audit.read"},
		BranchScope:     "all_branches",
	})
	assertConnectErr(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// Admin lists permissions & roles, creates nested department under Branch A.
	permResp, err := adminClient.ListPermissions(bearerCtx(adminTok), &adminv1.ListPermissionsRequest{})
	if err != nil {
		t.Fatalf("ListPermissions: %v", err)
	}
	if len(permResp.GetItems()) < 10 {
		t.Fatalf("expected seeded core permissions, got %d", len(permResp.GetItems()))
	}

	ouCreateResp, err := adminClient.CreateOrgUnit(bearerCtx(adminTok), &adminv1.CreateOrgUnitRequest{
		ParentId: fix.branchAID.String(),
		Kind:     "department",
		Code:     "FIN_OPS",
		Name:     "Finance Ops Branch A",
	})
	if err != nil {
		t.Fatalf("CreateOrgUnit: %v", err)
	}
	if ouCreateResp.GetItem().GetPath() != "comp_hq.branch_a.fin_ops" {
		t.Fatalf("unexpected org_unit ltree path: %q", ouCreateResp.GetItem().GetPath())
	}

	// Create a new member via AdminService and verify login + optimistic update + password reset.
	newEmail := fmt.Sprintf("newstaff-%s@example.com", fix.tenantID.String()[:8])
	createMemResp, err := adminClient.CreateMember(bearerCtx(adminTok), &adminv1.CreateMemberRequest{
		Email:            newEmail,
		DisplayName:      "New Cashier",
		Password:         "CashierPass-123!",
		DefaultOrgUnitId: fix.branchBID.String(),
		JobTitle:         "Cashier",
		Roles:            []string{"operator"},
	})
	if err != nil {
		t.Fatalf("CreateMember: %v", err)
	}
	createdMem := createMemResp.GetItem()
	if createdMem.GetOrgUnitCode() != "BRANCH_B" {
		t.Fatalf("expected org_unit_code BRANCH_B, got %q", createdMem.GetOrgUnitCode())
	}

	// Other tenant admin cannot update or reset password of primary tenant's member (RLS isolation).
	_, err = adminClient.UpdateMember(bearerCtx(otherAdminTok), &adminv1.UpdateMemberRequest{
		MembershipId:    createdMem.GetMembershipId(),
		Status:          "disabled",
		Roles:           []string{"operator"},
		ExpectedVersion: createdMem.GetVersion(),
	})
	assertConnectErr(t, err, connect.CodeNotFound, "NOT_FOUND")

	_, err = adminClient.ResetMemberPassword(bearerCtx(otherAdminTok), &adminv1.ResetMemberPasswordRequest{
		MembershipId: createdMem.GetMembershipId(),
		NewPassword:  "HijackAttempt-123!",
	})
	assertConnectErr(t, err, connect.CodeNotFound, "NOT_FOUND")

	// Reserved system role cannot be overwritten; unknown permission rejected.
	_, err = adminClient.UpsertRole(bearerCtx(adminTok), &adminv1.UpsertRoleRequest{
		Code:            "tenant_admin",
		Name:            "Tampered Admin",
		PermissionCodes: []string{"core.admin.audit.read"},
		BranchScope:     "all_branches",
	})
	assertConnectErr(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	_, err = adminClient.UpsertRole(bearerCtx(adminTok), &adminv1.UpsertRoleRequest{
		Code:            "bad_role",
		Name:            "Bad Role",
		PermissionCodes: []string{"does.not.exist"},
		BranchScope:     "own_branch",
	})
	assertConnectErr(t, err, connect.CodeInvalidArgument, "VALIDATION_FAILED")

	// Create branch_auditor with own_branch and assign to Branch A operator.
	upsertResp, err := adminClient.UpsertRole(bearerCtx(adminTok), &adminv1.UpsertRoleRequest{
		Code:            "branch_auditor",
		Name:            "Branch Auditor",
		Description:     "Read audit logs restricted to default branch",
		PermissionCodes: []string{"core.admin.audit.read"},
		BranchScope:     admin.BranchScopeOwnBranch,
	})
	if err != nil {
		t.Fatalf("UpsertRole own_branch: %v", err)
	}
	if upsertResp.GetItem().GetBranchScope() != admin.BranchScopeOwnBranch {
		t.Fatalf("branch_scope = %q, want own_branch", upsertResp.GetItem().GetBranchScope())
	}

	// Find operator's current membership version cleanly.
	memList, err := adminClient.ListMembers(bearerCtx(adminTok), &adminv1.ListMembersRequest{
		Search: fix.operatorEmail,
	})
	if err != nil || len(memList.GetItems()) != 1 {
		t.Fatalf("ListMembers operator: err=%v len=%d", err, len(memList.GetItems()))
	}
	opMem := memList.GetItems()[0]

	// Stale expected_version rejected.
	_, err = adminClient.UpdateMember(bearerCtx(adminTok), &adminv1.UpdateMemberRequest{
		MembershipId:     opMem.GetMembershipId(),
		DefaultOrgUnitId: fix.branchAID.String(),
		Roles:            []string{"operator", "branch_auditor"},
		Status:           "active",
		ExpectedVersion:  opMem.GetVersion() + 99,
	})
	assertConnectErr(t, err, connect.CodeFailedPrecondition, "VERSION_CONFLICT")

	updatedOp, err := adminClient.UpdateMember(bearerCtx(adminTok), &adminv1.UpdateMemberRequest{
		MembershipId:     opMem.GetMembershipId(),
		DefaultOrgUnitId: fix.branchAID.String(),
		Roles:            []string{"operator", "branch_auditor"},
		Status:           "active",
		ExpectedVersion:  opMem.GetVersion(),
	})
	if err != nil {
		t.Fatalf("UpdateMember operator: %v", err)
	}
	if !slices.Contains(updatedOp.GetItem().GetRoles(), "branch_auditor") {
		t.Fatalf("expected branch_auditor role attached, got %v", updatedOp.GetItem().GetRoles())
	}

	// TestAccess: operator allowed on Branch A, denied due to branch_scope on Branch B!
	testA, err := adminClient.TestAccess(bearerCtx(adminTok), &adminv1.TestAccessRequest{
		TargetUserId:      fix.operatorID.String(),
		PermissionCode:    "core.admin.audit.read",
		ResourceOrgUnitId: fix.branchAID.String(),
	})
	if err != nil {
		t.Fatalf("TestAccess Branch A: %v", err)
	}
	if !testA.GetAllowed() || testA.GetEffectiveBranchScope() != admin.BranchScopeOwnBranch {
		t.Fatalf("expected allowed own_branch on Branch A, got %+v", testA)
	}

	testB, err := adminClient.TestAccess(bearerCtx(adminTok), &adminv1.TestAccessRequest{
		TargetUserId:      fix.operatorID.String(),
		PermissionCode:    "core.admin.audit.read",
		ResourceOrgUnitId: fix.branchBID.String(),
	})
	if err != nil {
		t.Fatalf("TestAccess Branch B: %v", err)
	}
	if testB.GetAllowed() || testB.GetReasonI18NKey() != "admin.roles.test_denied_branch_scope" {
		t.Fatalf("expected denied branch scope on Branch B, got %+v", testB)
	}

	// Live RPC test with refreshed operator token: operator can now read audit logs!
	opTokFresh := loginToken(t, authClient, fix.operatorEmail, fix.password, fix.tenantSlug)
	if _, err := adminClient.ListAuditLogs(bearerCtx(opTokFresh), &adminv1.ListAuditLogsRequest{Limit: 5}); err != nil {
		t.Fatalf("ListAuditLogs with newly assigned branch_auditor role failed: %v", err)
	}

	// Upgrade branch_auditor to all_branches -> Branch B immediately succeeds in TestAccess!
	if _, err := adminClient.UpsertRole(bearerCtx(adminTok), &adminv1.UpsertRoleRequest{
		Code:            "branch_auditor",
		Name:            "All Branch Auditor",
		PermissionCodes: []string{"core.admin.audit.read"},
		BranchScope:     admin.BranchScopeAllBranches,
	}); err != nil {
		t.Fatalf("UpsertRole all_branches: %v", err)
	}

	testBAfter, err := adminClient.TestAccess(bearerCtx(adminTok), &adminv1.TestAccessRequest{
		TargetUserId:      fix.operatorID.String(),
		PermissionCode:    "core.admin.audit.read",
		ResourceOrgUnitId: fix.branchBID.String(),
	})
	if err != nil {
		t.Fatalf("TestAccess Branch B after upgrade: %v", err)
	}
	if !testBAfter.GetAllowed() || testBAfter.GetEffectiveBranchScope() != admin.BranchScopeAllBranches {
		t.Fatalf("expected allowed all_branches on Branch B after upgrade, got %+v", testBAfter)
	}

	// ResetPassword allows login with new password and Admin mutations are blocked during impersonation.
	if _, err := adminClient.ResetMemberPassword(bearerCtx(adminTok), &adminv1.ResetMemberPasswordRequest{
		MembershipId: createdMem.GetMembershipId(),
		NewPassword:  "ResetPass-987!",
	}); err != nil {
		t.Fatalf("ResetMemberPassword: %v", err)
	}
	_ = loginToken(t, authClient, newEmail, "ResetPass-987!", fix.tenantSlug)

	impStart, err := authClient.StartImpersonation(bearerCtx(adminTok), &iamv1.StartImpersonationRequest{
		TargetUserId:    fix.operatorID.String(),
		Reason:          "Admin testing blocked write ops",
		DurationMinutes: 10,
	})
	if err != nil {
		t.Fatalf("StartImpersonation: %v", err)
	}
	_, err = adminClient.UpsertRole(bearerCtx(impStart.GetAccessToken()), &adminv1.UpsertRoleRequest{
		Code:            "blocked_during_imp",
		Name:            "Blocked",
		PermissionCodes: []string{"core.admin.audit.read"},
		BranchScope:     admin.BranchScopeOwnBranch,
	})
	assertConnectErr(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// ListAuditLogs impersonated_only surfaces the impersonation session creation with actor metadata.
	auditResp, err := adminClient.ListAuditLogs(bearerCtx(adminTok), &adminv1.ListAuditLogsRequest{
		TableName:        "sessions",
		ActorUserId:      fix.adminID.String(),
		ImpersonatedOnly: true,
		Limit:            10,
	})
	if err != nil {
		t.Fatalf("ListAuditLogs impersonated_only: %v", err)
	}
	if len(auditResp.GetItems()) == 0 || auditResp.GetItems()[0].GetActorEmail() != fix.adminEmail {
		t.Fatalf("expected impersonation audit log with actor_email=%s, got %+v", fix.adminEmail, auditResp.GetItems())
	}
}

func TestAdminRiverJobsTenantIsolationAndActions(t *testing.T) {
	tm := mustTestTxManager(t)
	fix := seedAdminFixture(t, tm)
	authClient, adminClient, _ := startAdminTestServer(t, tm)

	adminTok := loginToken(t, authClient, fix.adminEmail, fix.password, fix.tenantSlug)
	otherAdminTok := loginToken(t, authClient, fix.otherAdminMail, fix.password, fix.otherSlug)

	// Primary tenant sees ONLY its own job (never otherTenant's job).
	jobsResp, err := adminClient.ListJobs(bearerCtx(adminTok), &adminv1.ListJobsRequest{})
	if err != nil {
		t.Fatalf("ListJobs: %v", err)
	}
	for _, j := range jobsResp.GetItems() {
		if j.GetId() == fix.jobOtherID {
			t.Fatalf("cross-tenant River job %d leaked into tenant %s ListJobs", fix.jobOtherID, fix.tenantID)
		}
	}
	if len(jobsResp.GetItems()) != 1 || jobsResp.GetItems()[0].GetId() != fix.jobTenantID {
		t.Fatalf("expected exactly job %d, got %+v", fix.jobTenantID, jobsResp.GetItems())
	}

	// Cross-tenant CancelJob / RetryJob must fail without affecting the other tenant's row.
	_, err = adminClient.CancelJob(bearerCtx(otherAdminTok), &adminv1.CancelJobRequest{
		JobId: fix.jobTenantID,
	})
	assertConnectErr(t, err, connect.CodeFailedPrecondition, "INVALID_STATE_TRANSITION")

	// Primary tenant cancels then retries its scheduled job.
	cancelResp, err := adminClient.CancelJob(bearerCtx(adminTok), &adminv1.CancelJobRequest{
		JobId: fix.jobTenantID,
	})
	if err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	if cancelResp.GetItem().GetState() != "cancelled" {
		t.Fatalf("state after CancelJob = %q, want cancelled", cancelResp.GetItem().GetState())
	}

	retryResp, err := adminClient.RetryJob(bearerCtx(adminTok), &adminv1.RetryJobRequest{
		JobId: fix.jobTenantID,
	})
	if err != nil {
		t.Fatalf("RetryJob: %v", err)
	}
	if retryResp.GetItem().GetState() != "available" {
		t.Fatalf("state after RetryJob = %q, want available", retryResp.GetItem().GetState())
	}
}
