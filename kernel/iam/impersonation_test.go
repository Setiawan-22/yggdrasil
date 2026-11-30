package iam_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type impersonationFixture struct {
	tenantID    uuid.UUID
	tenantSlug  string
	otherTenant uuid.UUID
	otherSlug   string
	orgUnitID   uuid.UUID
	adminID     uuid.UUID
	adminEmail  string
	targetID    uuid.UUID
	targetEmail string
	password    string
}

func seedImpersonationFixture(t *testing.T, tm *txmanager.TxManager) impersonationFixture {
	t.Helper()
	ctx := context.Background()
	tenantID := mustV7(t)
	otherTenantID := mustV7(t)
	orgUnitID := mustV7(t)
	adminID := mustV7(t)
	targetID := mustV7(t)

	suffix := strings.ReplaceAll(adminID.String()[24:], "-", "")
	adminEmail := "imp-admin-" + suffix + "@example.com"
	targetEmail := "imp-target-" + suffix + "@example.com"
	password := "Yggdrasil-Imp-S3cret!"
	pwHash, err := iam.HashPassword(password)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	trace := "seed-imp-" + suffix

	if err := tm.WithinSystemTx(ctx, trace, uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateUser(ctx, db.CreateUserParams{
			ID:           adminID,
			Email:        adminEmail,
			PasswordHash: pwHash,
			DisplayName:  "Admin Operator",
			Locale:       "en-US",
			Timezone:     "UTC",
			IsActive:     true,
		}); err != nil {
			return err
		}
		if _, err := q.CreateUser(ctx, db.CreateUserParams{
			ID:           targetID,
			Email:        targetEmail,
			PasswordHash: pwHash,
			DisplayName:  "Target Cashier",
			Locale:       "en-US",
			Timezone:     "UTC",
			IsActive:     true,
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed users: %v", err)
	}

	tenantSlug := "imp-tenant-" + suffix
	otherSlug := "imp-other-" + suffix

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
			Name:        "Impersonation Primary Tenant",
			Status:      "active",
			ThemeTokens: []byte(`{}`),
		}); err != nil {
			return err
		}
		if _, err := q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:       orgUnitID,
			TenantID: tenantID,
			Kind:     "branch",
			Code:     "IMP_HQ",
			Name:     "Impersonation Branch",
		}); err != nil {
			return err
		}
		if _, err := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:               mustV7(t),
			TenantID:         tenantID,
			UserID:           adminID,
			DefaultOrgUnitID: uuid.NullUUID{UUID: orgUnitID, Valid: true},
			Roles:            []string{"tenant_admin"},
			Status:           "active",
		}); err != nil {
			return err
		}
		if _, err := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:               mustV7(t),
			TenantID:         tenantID,
			UserID:           targetID,
			DefaultOrgUnitID: uuid.NullUUID{UUID: orgUnitID, Valid: true},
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
		UserID:        adminID,
		TraceID:       trace,
		PrincipalType: txmanager.PrincipalSystem,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateTenant(ctx, db.CreateTenantParams{
			ID:          otherTenantID,
			Slug:        otherSlug,
			Name:        "Other Tenant",
			Status:      "active",
			ThemeTokens: []byte(`{}`),
		}); err != nil {
			return err
		}
		if _, err := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:       mustV7(t),
			TenantID: otherTenantID,
			UserID:   adminID,
			Roles:    []string{"tenant_admin"},
			Status:   "active",
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed other tenant: %v", err)
	}

	return impersonationFixture{
		tenantID:    tenantID,
		tenantSlug:  tenantSlug,
		otherTenant: otherTenantID,
		otherSlug:   otherSlug,
		orgUnitID:   orgUnitID,
		adminID:     adminID,
		adminEmail:  adminEmail,
		targetID:    targetID,
		targetEmail: targetEmail,
		password:    password,
	}
}

func loginWithBearer(t *testing.T, client iamv1connect.AuthServiceClient, email, password, tenantSlug string) string {
	t.Helper()
	resp, err := client.Login(context.Background(), &iamv1.LoginRequest{
		Email:      email,
		Password:   password,
		TenantSlug: tenantSlug,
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

func TestImpersonationLifecycleSecurityAndAudit(t *testing.T) {
	tm := mustTestTxManager(t)
	fix := seedImpersonationFixture(t, tm)
	_, client := startTestAuthServer(t, tm)

	cedarEng, err := iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
	if err != nil {
		t.Fatalf("NewCedarEngine: %v", err)
	}

	adminTok := loginWithBearer(t, client, fix.adminEmail, fix.password, fix.tenantSlug)
	targetTok := loginWithBearer(t, client, fix.targetEmail, fix.password, fix.tenantSlug)

	// 1. Non-admin operator cannot start impersonation.
	_, err = client.StartImpersonation(bearerCtx(targetTok), &iamv1.StartImpersonationRequest{
		TargetUserId:    fix.adminID.String(),
		Reason:          "Attempt privilege escalation",
		DurationMinutes: 10,
	})
	assertConnectErrCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// 2. Reason shorter than 5 chars or self-impersonation rejected.
	_, err = client.StartImpersonation(bearerCtx(adminTok), &iamv1.StartImpersonationRequest{
		TargetUserId:    fix.targetID.String(),
		Reason:          "ab",
		DurationMinutes: 10,
	})
	assertConnectErrCode(t, err, connect.CodeInvalidArgument, "VALIDATION_FAILED")

	_, err = client.StartImpersonation(bearerCtx(adminTok), &iamv1.StartImpersonationRequest{
		TargetUserId:    fix.adminID.String(),
		Reason:          "Investigating self session",
		DurationMinutes: 10,
	})
	assertConnectErrCode(t, err, connect.CodeInvalidArgument, "VALIDATION_FAILED")

	// 3. Admin starts impersonation (duration requested at max 30m -> <= 30m).
	beforeStart := time.Now().UTC()
	startResp, err := client.StartImpersonation(bearerCtx(adminTok), &iamv1.StartImpersonationRequest{
		TargetUserId:    fix.targetID.String(),
		Reason:          "Support ticket #4021 triage",
		DurationMinutes: 30,
	})
	if err != nil {
		t.Fatalf("StartImpersonation: %v", err)
	}

	impTok := startResp.GetAccessToken()
	impPrincipal := startResp.GetPrincipal()
	if impPrincipal.GetUserId() != fix.targetID.String() {
		t.Fatalf("impersonated user_id = %s, want %s", impPrincipal.GetUserId(), fix.targetID.String())
	}
	if impPrincipal.GetImpersonatedByUserId() != fix.adminID.String() {
		t.Fatalf("impersonated_by_user_id = %s, want %s", impPrincipal.GetImpersonatedByUserId(), fix.adminID.String())
	}
	if impPrincipal.GetImpersonationReason() != "Support ticket #4021 triage" {
		t.Fatalf("impersonation_reason = %q", impPrincipal.GetImpersonationReason())
	}
	if len(impPrincipal.GetRoles()) != 1 || impPrincipal.GetRoles()[0] != "operator" {
		t.Fatalf("expected target roles [operator], got %v", impPrincipal.GetRoles())
	}
	exp := impPrincipal.GetImpersonationExpiresAt().AsTime()
	if exp.Sub(beforeStart) > 31*time.Minute {
		t.Fatalf("impersonation TTL exceeded 30m cap: %v", exp.Sub(beforeStart))
	}

	// Verify DB session & audit_core_sessions recorded dual trail (user_id = target, actor_user_id = admin).
	var auditFound bool
	if err := tm.WithinTx(context.Background(), txmanager.TxContext{
		TenantID:      fix.tenantID,
		UserID:        fix.adminID,
		TraceID:       "verify-imp-audit",
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		rows, qErr := db.New(tx).ListAuditLogsFiltered(context.Background(), db.ListAuditLogsFilteredParams{
			TableName:        pgtype.Text{String: "sessions", Valid: true},
			ActorUserID:      uuid.NullUUID{UUID: fix.adminID, Valid: true},
			ImpersonatedOnly: true,
			Limit:            10,
		})
		if qErr != nil {
			return qErr
		}
		for _, r := range rows {
			if r.Action == "INSERT" && r.UserID.Valid && r.UserID.UUID == fix.targetID && r.ActorUserID.Valid && r.ActorUserID.UUID == fix.adminID {
				auditFound = true
				break
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("query audit_logs for impersonation session: %v", err)
	}
	if !auditFound {
		t.Fatal("expected core.audit_logs INSERT entry for core.sessions with user_id=target and actor_user_id=admin")
	}

	// 4. Verify Me reflects impersonation and blocks privileged/chained actions.
	meResp, err := client.Me(bearerCtx(impTok), &iamv1.MeRequest{})
	if err != nil {
		t.Fatalf("Me under impersonation: %v", err)
	}
	if meResp.GetPrincipal().GetImpersonatedByUserId() != fix.adminID.String() {
		t.Fatalf("Me missing impersonated_by_user_id: %+v", meResp.GetPrincipal())
	}

	// Chained impersonation blocked.
	_, err = client.StartImpersonation(bearerCtx(impTok), &iamv1.StartImpersonationRequest{
		TargetUserId:    fix.adminID.String(),
		Reason:          "Chained attempt",
		DurationMinutes: 10,
	})
	assertConnectErrCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// Password change blocked during impersonation.
	_, err = client.ChangePassword(bearerCtx(impTok), &iamv1.ChangePasswordRequest{
		CurrentPassword: fix.password,
		NewPassword:     "NewPassword-123!",
	})
	assertConnectErrCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// Cross-tenant switch blocked during impersonation.
	_, err = client.SwitchTenantBranch(bearerCtx(impTok), &iamv1.SwitchTenantBranchRequest{
		TenantId: fix.otherTenant.String(),
	})
	assertConnectErrCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// Cedar explicitly forbids admin actions even if target were somehow checked while principal.impersonated == true.
	verifiedImpCtx := iam.WithPrincipal(context.Background(), iam.Principal{
		Authenticated:        true,
		PrincipalType:        txmanager.PrincipalUser,
		UserID:               fix.targetID,
		TenantID:             fix.tenantID,
		Roles:                []string{"tenant_admin"},
		ImpersonatedByUserID: fix.adminID,
	})
	tenantUID := cedar.NewEntityUID("Ygg::Tenant", cedar.String(fix.tenantID.String()))
	tenantEnts := cedar.EntityMap{tenantUID: iam.NewTenantEntity(fix.tenantID, "active")}
	for _, blockedAction := range []string{"core.iam.impersonate", "core.admin.users.manage", "core.admin.roles.manage", "core.iam.sessions.manage"} {
		if aErr := iam.Authorize(verifiedImpCtx, cedarEng, blockedAction, tenantUID, tenantEnts); aErr == nil {
			t.Fatalf("expected Cedar forbid for %s while impersonating", blockedAction)
		}
	}

	// 5. Mutations using impersonated Principal.ToTxContext record dual user_id + actor_user_id.
	roleCode := "imp_audit_probe"
	if err := tm.WithinTx(context.Background(), (iam.Principal{
		Authenticated:        true,
		PrincipalType:        txmanager.PrincipalUser,
		UserID:               fix.targetID,
		TenantID:             fix.tenantID,
		ImpersonatedByUserID: fix.adminID,
	}).ToTxContext("probe-trace-imp"), func(tx pgx.Tx) error {
		_, rErr := db.New(tx).UpsertTenantRole(context.Background(), db.UpsertTenantRoleParams{
			ID:              mustV7(t),
			TenantID:        uuid.NullUUID{UUID: fix.tenantID, Valid: true},
			Code:            roleCode,
			Name:            "Audit Probe Role",
			PermissionCodes: []string{"core.admin.audit.read"},
			BranchScope:     "own_branch",
			Description:     pgtype.Text{String: "Created to verify dual audit trail", Valid: true},
		})
		return rErr
	}); err != nil {
		t.Fatalf("probe role insert: %v", err)
	}

	var dualRoleAudit bool
	if err := tm.WithinTx(context.Background(), txmanager.TxContext{
		TenantID:      fix.tenantID,
		UserID:        fix.adminID,
		TraceID:       "verify-dual-role-audit",
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		rows, qErr := db.New(tx).ListAuditLogsFiltered(context.Background(), db.ListAuditLogsFilteredParams{
			TableName:        pgtype.Text{String: "roles", Valid: true},
			ImpersonatedOnly: true,
			Limit:            10,
		})
		if qErr != nil {
			return qErr
		}
		for _, r := range rows {
			var newData map[string]any
			if len(r.NewData) > 0 {
				_ = json.Unmarshal(r.NewData, &newData)
			}
			if newData["code"] == roleCode && r.UserID.Valid && r.UserID.UUID == fix.targetID && r.ActorUserID.Valid && r.ActorUserID.UUID == fix.adminID {
				dualRoleAudit = true
				break
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("query dual role audit: %v", err)
	}
	if !dualRoleAudit {
		t.Fatal("expected core.audit_logs entry for core.roles with user_id=target AND actor_user_id=admin")
	}

	// 6. StopImpersonation restores clean admin session and revokes the impersonation session.
	stopResp, err := client.StopImpersonation(bearerCtx(impTok), &iamv1.StopImpersonationRequest{})
	if err != nil {
		t.Fatalf("StopImpersonation: %v", err)
	}
	if stopResp.GetPrincipal().GetUserId() != fix.adminID.String() {
		t.Fatalf("restored principal user_id = %s, want %s", stopResp.GetPrincipal().GetUserId(), fix.adminID.String())
	}
	if stopResp.GetPrincipal().GetImpersonatedByUserId() != "" {
		t.Fatalf("expected clean restored admin principal without impersonation metadata, got %+v", stopResp.GetPrincipal())
	}

	// Calling Me with old impersonation JWT now fails because session was revoked.
	_, err = client.Me(bearerCtx(impTok), &iamv1.MeRequest{})
	assertConnectErrCode(t, err, connect.CodeUnauthenticated, "UNAUTHENTICATED")

	// Calling StopImpersonation when not impersonating returns FailedPrecondition.
	_, err = client.StopImpersonation(bearerCtx(stopResp.GetAccessToken()), &iamv1.StopImpersonationRequest{})
	assertConnectErrCode(t, err, connect.CodeFailedPrecondition, "INVALID_STATE_TRANSITION")
}

func TestSessionManagementTenantAndSelf(t *testing.T) {
	tm := mustTestTxManager(t)
	fix := seedImpersonationFixture(t, tm)
	_, client := startTestAuthServer(t, tm)

	adminTok := loginWithBearer(t, client, fix.adminEmail, fix.password, fix.tenantSlug)
	targetTok := loginWithBearer(t, client, fix.targetEmail, fix.password, fix.tenantSlug)
	otherTenantAdminTok := loginWithBearer(t, client, fix.adminEmail, fix.password, fix.otherSlug)

	// Operator cannot list all tenant sessions.
	_, err := client.ListSessions(bearerCtx(targetTok), &iamv1.ListSessionsRequest{
		IncludeTenantSessions: true,
	})
	assertConnectErrCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	// Operator can list own sessions.
	selfList, err := client.ListSessions(bearerCtx(targetTok), &iamv1.ListSessionsRequest{})
	if err != nil {
		t.Fatalf("target ListSessions self: %v", err)
	}
	if len(selfList.GetItems()) == 0 {
		t.Fatal("expected at least 1 active self session for target user")
	}
	targetSessID := selfList.GetItems()[0].GetSessionId()

	// Admin in OTHER tenant cannot revoke target's session in primary tenant.
	_, err = client.RevokeSession(bearerCtx(otherTenantAdminTok), &iamv1.RevokeSessionRequest{
		SessionId: targetSessID,
	})
	assertConnectErrCode(t, err, connect.CodeNotFound, "NOT_FOUND")

	// Admin in primary tenant can list tenant sessions and revoke target's session.
	tenantList, err := client.ListSessions(bearerCtx(adminTok), &iamv1.ListSessionsRequest{
		IncludeTenantSessions: true,
	})
	if err != nil {
		t.Fatalf("admin ListSessions tenant: %v", err)
	}
	if len(tenantList.GetItems()) < 2 {
		t.Fatalf("expected >= 2 tenant sessions, got %d", len(tenantList.GetItems()))
	}

	if _, err := client.RevokeSession(bearerCtx(adminTok), &iamv1.RevokeSessionRequest{
		SessionId: targetSessID,
	}); err != nil {
		t.Fatalf("admin RevokeSession target: %v", err)
	}

	// Target's token should now fail because its backing session was revoked.
	_, err = client.Me(bearerCtx(targetTok), &iamv1.MeRequest{})
	assertConnectErrCode(t, err, connect.CodeUnauthenticated, "UNAUTHENTICATED")
}
