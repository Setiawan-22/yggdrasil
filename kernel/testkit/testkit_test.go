package testkit_test

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestEnvAndTraceHelpers(t *testing.T) {
	var logBuf bytes.Buffer
	logger := obs.NewLogger(&logBuf, slog.LevelDebug)

	env := testkit.NewEnv(t,
		testkit.WithMaxConns(2),
		testkit.WithLogger(logger),
	)
	if env.Pool == nil || env.TxManager == nil || env.Logger == nil || env.DSN == "" {
		t.Fatalf("expected initialized Env fields, got %+v", env)
	}
	if err := env.TxManager.Ping(context.Background()); err != nil {
		t.Fatalf("TxManager.Ping: %v", err)
	}

	envWithDSN := testkit.NewEnv(t, testkit.WithDSN(env.DSN), testkit.WithMaxConns(1))
	if envWithDSN.DSN != env.DSN {
		t.Fatalf("expected DSN %q, got %q", env.DSN, envWithDSN.DSN)
	}
	if err := envWithDSN.TxManager.Ping(context.Background()); err != nil {
		t.Fatalf("envWithDSN.TxManager.Ping: %v", err)
	}

	id1 := testkit.MustUUIDv7(t)
	id2 := testkit.MustUUIDv7(t)
	if id1.Version() != 7 || id2.Version() != 7 {
		t.Fatalf("expected UUIDv7 versions, got v%d and v%d", id1.Version(), id2.Version())
	}
	if id1 == id2 {
		t.Fatalf("expected distinct UUIDv7s, got %s", id1)
	}

	seen := make(map[string]struct{})
	prefixes := []string{
		"",
		"   ",
		"test prefix with spaces\tand\nnewlines",
		"non-ascii-é-prefix",
		strings.Repeat("x", 90),
		"valid-prefix",
	}
	for _, p := range prefixes {
		tr := testkit.NewTraceID(p)
		if !obs.IsSafeTraceID(tr) {
			t.Fatalf("NewTraceID(%q) = %q failed obs.IsSafeTraceID", p, tr)
		}
		if err := txmanager.ValidateTraceID(tr); err != nil {
			t.Fatalf("NewTraceID(%q) = %q failed txmanager.ValidateTraceID: %v", p, tr, err)
		}
		if _, dup := seen[tr]; dup {
			t.Fatalf("duplicate trace ID generated: %q", tr)
		}
		seen[tr] = struct{}{}
	}
}

func TestFixtureBuildersAndSecurityAssertions(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)

	// 1. CreateUser hashes password via iam.HashPassword and emits redacted audit log.
	userTrace := testkit.NewTraceID("usr-create")
	const rawPass = "S3cure-Ygg-Pass!"
	user := testkit.CreateUser(t, ctx, env,
		testkit.WithUserPassword(rawPass),
		testkit.WithUserDisplayName("Kit Tester"),
		testkit.WithUserTraceID(userTrace),
	)
	ok, err := iam.VerifyPassword(rawPass, user.PasswordHash)
	if err != nil || !ok {
		t.Fatalf("VerifyPassword failed after CreateUser: ok=%v err=%v", ok, err)
	}
	userAudit := testkit.AssertAuditLogged(t, ctx, env, userTrace, "core", "users", "INSERT", user.ID)
	if userAudit.Action != "INSERT" {
		t.Fatalf("expected INSERT audit action, got %s", userAudit.Action)
	}

	// Update user password hash and confirm AssertAuditLogged checks both old_data and new_data redaction.
	updateTrace := testkit.NewTraceID("usr-upd")
	newHash, err := iam.HashPassword("R0tated-Pass!")
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	if err := env.TxManager.WithinSystemTx(ctx, updateTrace, user.ID, func(tx pgx.Tx) error {
		_, err := db.New(tx).UpdateUserPasswordHash(ctx, db.UpdateUserPasswordHashParams{
			ID:           user.ID,
			PasswordHash: newHash,
			Version:      user.Version,
		})
		return err
	}); err != nil {
		t.Fatalf("UpdateUserPasswordHash: %v", err)
	}
	testkit.AssertAuditLogged(t, ctx, env, updateTrace, "core", "users", "UPDATE", user.ID)

	// 2. SeedTenantBundle provisions Tenant + Company + Branch + User + Membership + TxContext + Principal + AuthContext.
	bundleA := testkit.SeedTenantBundle(t, ctx, env, "Alpha Corp!", "admin", "helpdesk.agent")
	bundleB := testkit.SeedTenantBundle(t, ctx, env, "Beta Corp", "viewer")

	if bundleA.Tenant.ID == bundleB.Tenant.ID {
		t.Fatal("expected distinct tenant IDs")
	}
	if bundleA.Company.Kind != "company" || bundleA.Branch.Kind != "branch" {
		t.Fatalf("unexpected org unit kinds: company=%q branch=%q", bundleA.Company.Kind, bundleA.Branch.Kind)
	}
	if !bundleA.Branch.ParentID.Valid || bundleA.Branch.ParentID.UUID != bundleA.Company.ID {
		t.Fatalf("expected branch parent=%s, got %+v", bundleA.Company.ID, bundleA.Branch.ParentID)
	}
	if !bundleA.Principal.Authenticated || bundleA.Principal.TenantID != bundleA.Tenant.ID {
		t.Fatalf("unexpected principal: %+v", bundleA.Principal)
	}
	if got := iam.PrincipalFromContext(bundleA.AuthContext); !got.Authenticated || got.UserID != bundleA.User.ID {
		t.Fatalf("AuthContext missing Principal: %+v", got)
	}
	if obs.TenantIDFromContext(bundleA.AuthContext) != bundleA.Tenant.ID.String() {
		t.Fatalf("AuthContext missing obs tenant_id")
	}
	if obs.UserIDFromContext(bundleA.AuthContext) != bundleA.User.ID.String() {
		t.Fatalf("AuthContext missing obs user_id")
	}

	eng, err := iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
	if err != nil {
		t.Fatalf("NewCedarEngine: %v", err)
	}
	tUID := cedar.NewEntityUID("Ygg::Tenant", cedar.String(bundleA.Tenant.ID.String()))
	ents := cedar.EntityMap{tUID: iam.NewTenantEntity(bundleA.Tenant.ID, bundleA.Tenant.Status)}
	if err := iam.Authorize(bundleA.AuthContext, eng, "shell.manifest.read", tUID, ents); err != nil {
		t.Fatalf("expected SeedTenantBundle AuthContext to pass Cedar Authorize: %v", err)
	}

	// 3. CreateTenant (no explicit creator), CreateOrgUnit hierarchy, CreateMembership & CreateGroup (empty roles), AssertRLSIsolated + AssertAuditLogged.
	anonTenant := testkit.CreateTenant(t, ctx, env)
	if anonTenant.CreatedBy.Valid {
		t.Fatalf("expected nil CreatedBy for system-created tenant, got %+v", anonTenant.CreatedBy)
	}
	anonMember := testkit.CreateMembership(t, ctx, env, txmanager.TxContext{
		TenantID:      anonTenant.ID,
		UserID:        user.ID,
		TraceID:       testkit.NewTraceID("mem-empty"),
		PrincipalType: txmanager.PrincipalUser,
	}, user.ID, uuid.NullUUID{})
	if len(anonMember.Roles) != 0 {
		t.Fatalf("expected 0 roles, got %v", anonMember.Roles)
	}

	div := testkit.CreateOrgUnit(t, ctx, env, bundleA.TxContext, "division", "ENG", "Engineering", uuid.NullUUID{UUID: bundleA.Branch.ID, Valid: true})
	dept := testkit.CreateOrgUnit(t, ctx, env, bundleA.TxContext, "department", "SEC", "Security", uuid.NullUUID{UUID: div.ID, Valid: true})
	if !strings.HasSuffix(dept.Path, ".eng.sec") {
		t.Fatalf("expected ltree path ending in .eng.sec, got %q", dept.Path)
	}

	groupTrace := testkit.NewTraceID("grp-create")
	tcGroup := bundleA.TxContext
	tcGroup.TraceID = groupTrace
	grp := testkit.CreateGroup(t, ctx, env, tcGroup, uuid.NullUUID{UUID: bundleA.Branch.ID, Valid: true}, "SUP_L1", "Support L1", "agent")
	testkit.AssertAuditLogged(t, ctx, env, groupTrace, "core", "groups", "INSERT", grp.ID)
	emptyGrp := testkit.CreateGroup(t, ctx, env, tcGroup, uuid.NullUUID{}, "SUP_EMPTY", "Support Empty")
	if len(emptyGrp.Roles) != 0 {
		t.Fatalf("expected empty group roles, got %v", emptyGrp.Roles)
	}

	testkit.AssertRLSIsolated(t, ctx, env, bundleA.TxContext, bundleB.TxContext, func(tx pgx.Tx) (int, error) {
		var cnt int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM core.groups WHERE id = $1 AND deleted_at IS NULL`, grp.ID).Scan(&cnt)
		return cnt, err
	})

	// 4. CreateCedarPolicy (both tenant-scoped and global) and assert RLS isolation on tenant policy.
	polTenant := testkit.CreateCedarPolicy(
		t,
		obs.WithTraceID(ctx, testkit.NewTraceID("pol-ten")),
		env,
		uuid.NullUUID{UUID: bundleA.Tenant.ID, Valid: true},
		"tenant.custom."+bundleA.Tenant.Slug,
		"Tenant Custom Policy",
		"permit(principal, action, resource);",
	)
	testkit.AssertRLSIsolated(t, ctx, env, bundleA.TxContext, bundleB.TxContext, func(tx pgx.Tx) (int, error) {
		var cnt int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM core.cedar_policies WHERE id = $1 AND deleted_at IS NULL`, polTenant.ID).Scan(&cnt)
		return cnt, err
	})

	globalTrace := testkit.NewTraceID("pol-glob")
	polGlobal := testkit.CreateCedarPolicy(
		t,
		obs.WithTraceID(ctx, globalTrace),
		env,
		uuid.NullUUID{},
		"global.test."+testkit.MustUUIDv7(t).String(),
		"Global Policy",
		"permit(principal, action, resource);",
	)
	testkit.AssertAuditLogged(t, ctx, env, globalTrace, "core", "cedar_policies", "INSERT", polGlobal.ID)

	// 5. Verify core.api_keys key_hash redaction via AssertAuditLogged.
	keyTrace := testkit.NewTraceID("api-key")
	saID := testkit.MustUUIDv7(t)
	apiKeyID := testkit.MustUUIDv7(t)
	tcKey := bundleA.TxContext
	tcKey.TraceID = keyTrace
	if err := env.TxManager.WithinTx(ctx, tcKey, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateServiceAccount(ctx, db.CreateServiceAccountParams{
			ID:        saID,
			TenantID:  bundleA.Tenant.ID,
			Name:      "sa-" + saID.String(),
			Roles:     []string{"integration_sync"},
			IsActive:  true,
			CreatedBy: uuid.NullUUID{UUID: bundleA.User.ID, Valid: true},
			UpdatedBy: uuid.NullUUID{UUID: bundleA.User.ID, Valid: true},
		}); err != nil {
			return err
		}
		_, err := q.CreateAPIKey(ctx, db.CreateAPIKeyParams{
			ID:               apiKeyID,
			TenantID:         bundleA.Tenant.ID,
			ServiceAccountID: saID,
			Name:             "test-key",
			KeyPrefix:        "ygg_test",
			KeyHash:          "sha256-never-audit-logged-" + apiKeyID.String(),
			Scopes:           []string{"read"},
			CreatedBy:        uuid.NullUUID{UUID: bundleA.User.ID, Valid: true},
		})
		return err
	}); err != nil {
		t.Fatalf("create api key: %v", err)
	}
	testkit.AssertAuditLogged(t, ctx, env, keyTrace, "core", "api_keys", "INSERT", apiKeyID)
}
