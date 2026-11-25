package config_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/config"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

func TestConfig_HierarchyTypesValidationAndFallback(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)

	svc, err := config.New(config.ServiceConfig{
		TxManager: env.TxManager,
		CacheTTL:  time.Minute,
		Logger:    logger,
	})
	if err != nil {
		t.Fatalf("config.New: %v", err)
	}
	defer svc.Close()

	b1 := testkit.SeedTenantBundle(t, ctx, env, "cfg1", "admin")
	ou2 := testkit.CreateOrgUnit(t, ctx, env, b1.TxContext, "branch", "BR2_"+b1.Tenant.ID.String()[:4], "Branch 2", uuid.NullUUID{})

	tok := testkit.MustUUIDv7(t).String()[:8]
	flagName := "helpdesk.auto_escalate." + tok
	limitName := "helpdesk.max_attachments." + tok
	labelName := "helpdesk.banner_text." + tok
	jsonName := "helpdesk.escalation_rules." + tok

	// Seed global default = false.
	if _, err := svc.SetGlobal(ctx, testkit.NewTraceID("cfg-glob"), uuid.Nil, config.SetRequest{
		Key:           flagName,
		ValueType:     config.TypeBool,
		Value:         false,
		IsFeatureFlag: true,
		Description:   "Global auto escalate default",
	}); err != nil {
		t.Fatalf("SetGlobal(bool): %v", err)
	}
	t.Cleanup(func() {
		_ = svc.DeleteGlobal(context.Background(), testkit.NewTraceID("cfg-clean"), uuid.Nil, flagName)
	})

	// Tenant override = true.
	if _, err := svc.SetTenant(ctx, b1.TxContext, config.SetRequest{
		Key:           flagName,
		ValueType:     config.TypeBool,
		Value:         true,
		IsFeatureFlag: true,
	}); err != nil {
		t.Fatalf("SetTenant(bool): %v", err)
	}

	// OrgUnit 1 override = false.
	if _, err := svc.SetOrgUnit(ctx, b1.TxContext, b1.Branch.ID, config.SetRequest{
		Key:           flagName,
		ValueType:     config.TypeBool,
		Value:         false,
		IsFeatureFlag: true,
	}); err != nil {
		t.Fatalf("SetOrgUnit(bool): %v", err)
	}

	// Verify exact hierarchy:
	// - OrgUnit 1 sees org_unit override (false)
	// - OrgUnit 2 falls back to tenant override (true)
	// - Global caller (empty TenantID) sees global default (false)
	vOU1, err := svc.IsFeatureEnabled(ctx, b1.TxContext, uuid.NullUUID{UUID: b1.Branch.ID, Valid: true}, flagName)
	if err != nil || vOU1 {
		t.Fatalf("OU1 flag = (%v, %v), want (false, nil)", vOU1, err)
	}
	vOU2, err := svc.IsFeatureEnabled(ctx, b1.TxContext, uuid.NullUUID{UUID: ou2.ID, Valid: true}, flagName)
	if err != nil || !vOU2 {
		t.Fatalf("OU2 flag = (%v, %v), want (true, nil)", vOU2, err)
	}
	vGlob, err := svc.IsFeatureEnabled(ctx, txmanager.TxContext{TraceID: testkit.NewTraceID("cfg-r")}, uuid.NullUUID{}, flagName)
	if err != nil || vGlob {
		t.Fatalf("Global flag = (%v, %v), want (false, nil)", vGlob, err)
	}

	// Deleting OrgUnit 1 override automatically falls back to tenant value (true).
	if err := svc.DeleteOrgUnit(ctx, b1.TxContext, b1.Branch.ID, flagName); err != nil {
		t.Fatalf("DeleteOrgUnit: %v", err)
	}
	vOU1After, err := svc.IsFeatureEnabled(ctx, b1.TxContext, uuid.NullUUID{UUID: b1.Branch.ID, Valid: true}, flagName)
	if err != nil || !vOU1After {
		t.Fatalf("OU1 after delete = (%v, %v), want (true, nil)", vOU1After, err)
	}

	// Verify int, string, json types.
	if _, err := svc.SetTenant(ctx, b1.TxContext, config.SetRequest{Key: limitName, ValueType: config.TypeInt, Value: int64(12)}); err != nil {
		t.Fatalf("SetTenant(int): %v", err)
	}
	if _, err := svc.SetTenant(ctx, b1.TxContext, config.SetRequest{Key: labelName, ValueType: config.TypeString, Value: "Urgent Queue"}); err != nil {
		t.Fatalf("SetTenant(string): %v", err)
	}
	if _, err := svc.SetTenant(ctx, b1.TxContext, config.SetRequest{Key: jsonName, ValueType: config.TypeJSON, Value: map[string]any{"levels": 2, "sla_min": 30}}); err != nil {
		t.Fatalf("SetTenant(json): %v", err)
	}

	gotInt, err := svc.GetInt64(ctx, b1.TxContext, uuid.NullUUID{}, limitName, 0)
	if err != nil || gotInt != 12 {
		t.Fatalf("GetInt64 = (%d, %v), want 12", gotInt, err)
	}
	gotStr, err := svc.GetString(ctx, b1.TxContext, uuid.NullUUID{}, labelName, "")
	if err != nil || gotStr != "Urgent Queue" {
		t.Fatalf("GetString = (%q, %v), want 'Urgent Queue'", gotStr, err)
	}
	var gotObj struct {
		Levels int `json:"levels"`
		SLAMin int `json:"sla_min"`
	}
	foundJSON, err := svc.GetJSON(ctx, b1.TxContext, uuid.NullUUID{}, jsonName, &gotObj)
	if err != nil || !foundJSON || gotObj.Levels != 2 || gotObj.SLAMin != 30 {
		t.Fatalf("GetJSON = (found=%v, obj=%+v, err=%v)", foundJSON, gotObj, err)
	}

	// Verify strict validation error on invalid key and wrong value type.
	_, badKeyErr := svc.SetTenant(ctx, b1.TxContext, config.SetRequest{Key: "BAD KEY!", ValueType: config.TypeBool, Value: true})
	var ce *errcontract.Error
	if !errors.As(badKeyErr, &ce) || ce.Code != "VALIDATION_FAILED" {
		t.Fatalf("expected VALIDATION_FAILED for bad key, got %v", badKeyErr)
	}
	_, badTypeErr := svc.SetTenant(ctx, b1.TxContext, config.SetRequest{Key: limitName, ValueType: config.TypeInt, Value: "not-an-int"})
	if !errors.As(badTypeErr, &ce) || ce.Code != "VALIDATION_FAILED" {
		t.Fatalf("expected VALIDATION_FAILED for mismatched value type, got %v", badTypeErr)
	}
}

func TestConfig_RLSIsolationAndAuditLogged(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)
	svc, err := config.New(config.ServiceConfig{TxManager: env.TxManager})
	if err != nil {
		t.Fatalf("config.New: %v", err)
	}
	defer svc.Close()

	bA := testkit.SeedTenantBundle(t, ctx, env, "cfgrlsA", "admin")
	bB := testkit.SeedTenantBundle(t, ctx, env, "cfgrlsB", "admin")

	tenantOnlyKey := "vault.secret.ref." + testkit.MustUUIDv7(t).String()[:8]
	writeTrace := testkit.NewTraceID("cfg-rls")
	tcWrite := bA.TxContext
	tcWrite.TraceID = writeTrace

	saved, err := svc.SetTenant(ctx, tcWrite, config.SetRequest{
		Key:       tenantOnlyKey,
		ValueType: config.TypeString,
		Value:     "tenant-a-only",
	})
	if err != nil {
		t.Fatalf("SetTenant(A): %v", err)
	}

	testkit.AssertRLSIsolated(t, ctx, env, bA.TxContext, bB.TxContext, func(tx pgx.Tx) (int, error) {
		var count int
		err := tx.QueryRow(ctx,
			`SELECT COUNT(*) FROM core.dynamic_configs WHERE config_key = $1 AND deleted_at IS NULL`,
			tenantOnlyKey,
		).Scan(&count)
		return count, err
	})

	// Tenant A mutation recorded in core.audit_logs.
	testkit.AssertAuditLogged(t, ctx, env, writeTrace, "core", "dynamic_configs", "INSERT", saved.ID)

	// Tenant context cannot read Tenant A value from Tenant B Service call.
	_, foundInB, err := svc.Resolve(ctx, bB.TxContext, uuid.NullUUID{}, tenantOnlyKey)
	if err != nil || foundInB {
		t.Fatalf("Tenant B Resolve(tenantA key) = (found=%v, err=%v), want false", foundInB, err)
	}

	// Verify Tenant RLS forbids deleting another tenant's row.
	if err := env.TxManager.WithinTx(ctx, bB.TxContext, func(tx pgx.Tx) error {
		tag, execErr := tx.Exec(ctx, `UPDATE core.dynamic_configs SET description = 'hijacked' WHERE id = $1`, saved.ID)
		if execErr != nil {
			return execErr
		}
		if tag.RowsAffected() != 0 {
			return errors.New("tenant B modified tenant A config row")
		}
		return nil
	}); err != nil {
		t.Fatalf("cross-tenant update check: %v", err)
	}
}

func TestConfig_MultiInstanceCacheInvalidationViaHABus(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	channel := cleanTestChannel("ygg_cfg_ha_" + testkit.MustUUIDv7(t).String()[:8])

	busA, err := ha.NewBus(ha.BusConfig{
		TxManager:  env.TxManager,
		ListenDSN:  env.DSN,
		Channel:    channel,
		InstanceID: "cfg-node-a",
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("NewBus(A): %v", err)
	}
	busB, err := ha.NewBus(ha.BusConfig{
		TxManager:  env.TxManager,
		ListenDSN:  env.DSN,
		Channel:    channel,
		InstanceID: "cfg-node-b",
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("NewBus(B): %v", err)
	}

	if err := busA.Start(ctx); err != nil {
		t.Fatalf("busA.Start: %v", err)
	}
	t.Cleanup(func() { _ = busA.Stop(context.Background()) })

	if err := busB.Start(ctx); err != nil {
		t.Fatalf("busB.Start: %v", err)
	}
	t.Cleanup(func() { _ = busB.Stop(context.Background()) })

	svcA, err := config.New(config.ServiceConfig{TxManager: env.TxManager, Bus: busA, CacheTTL: 10 * time.Minute, Logger: logger})
	if err != nil {
		t.Fatalf("config.New(A): %v", err)
	}
	defer svcA.Close()

	svcB, err := config.New(config.ServiceConfig{TxManager: env.TxManager, Bus: busB, CacheTTL: 10 * time.Minute, Logger: logger})
	if err != nil {
		t.Fatalf("config.New(B): %v", err)
	}
	defer svcB.Close()

	bundle := testkit.SeedTenantBundle(t, ctx, env, "cfgha", "admin")
	flag := "feature.live_ha_" + testkit.MustUUIDv7(t).String()[:8]

	// Initial state = false; warm Instance B's long-TTL cache.
	if _, err := svcA.SetTenant(ctx, bundle.TxContext, config.SetRequest{
		Key:           flag,
		ValueType:     config.TypeBool,
		Value:         false,
		IsFeatureFlag: true,
	}); err != nil {
		t.Fatalf("SetTenant(initial false): %v", err)
	}
	vB1, err := svcB.IsFeatureEnabled(ctx, bundle.TxContext, uuid.NullUUID{}, flag)
	if err != nil || vB1 {
		t.Fatalf("Instance B initial cache warm = (%v, %v), want false", vB1, err)
	}

	// Mutate via Instance A -> Instance B must evict via LISTEN/NOTIFY and observe true well before 10m TTL.
	if _, err := svcA.SetTenant(ctx, bundle.TxContext, config.SetRequest{
		Key:           flag,
		ValueType:     config.TypeBool,
		Value:         true,
		IsFeatureFlag: true,
	}); err != nil {
		t.Fatalf("SetTenant(update true): %v", err)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		vB2, err := svcB.IsFeatureEnabled(ctx, bundle.TxContext, uuid.NullUUID{}, flag)
		if err == nil && vB2 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("Instance B cache did not invalidate via HA LISTEN/NOTIFY within 5s (got=%v err=%v)", vB2, err)
		}
		time.Sleep(25 * time.Millisecond)
	}
}

func cleanTestChannel(raw string) string {
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}
