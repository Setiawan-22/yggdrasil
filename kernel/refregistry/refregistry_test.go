package refregistry_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/refregistry"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultTestAppDSN = "postgres://ygg_app:ygg_app_dev_password@127.0.0.1:5432/yggdrasil?sslmode=disable"

func testAppDSN() string {
	if dsn := os.Getenv("YGG_TEST_APP_DSN"); dsn != "" {
		return dsn
	}
	return defaultTestAppDSN
}

func mustTxManager(t *testing.T) *txmanager.TxManager {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testAppDSN())
	if err != nil {
		t.Fatalf("parse pool config: %v", err)
	}
	cfg.MaxConns = 4
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect pgxpool: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping postgres: %v", err)
	}
	t.Cleanup(pool.Close)

	tm, err := txmanager.New(pool, obs.NewLogger(nil, 0))
	if err != nil {
		t.Fatalf("txmanager.New: %v", err)
	}
	return tm
}

func mustUUIDv7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func seedTenantContext(t *testing.T, ctx context.Context, tm *txmanager.TxManager, label string) txmanager.TxContext {
	t.Helper()
	userID := mustUUIDv7(t)
	tenantID := mustUUIDv7(t)
	tok := strings.ReplaceAll(tenantID.String(), "-", "")[:10]

	if err := tm.WithinSystemTx(ctx, "ref-u-"+tok, uuid.Nil, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateUser(ctx, db.CreateUserParams{
			ID:           userID,
			Email:        fmt.Sprintf("%s-%s@ygg.test", label, tok),
			PasswordHash: "$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$aGFzaA",
			DisplayName:  label,
			Locale:       "en-US",
			Timezone:     "UTC",
			IsActive:     true,
		})
		return err
	}); err != nil {
		t.Fatalf("create user: %v", err)
	}

	tc := txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "ref-" + tok,
		PrincipalType: txmanager.PrincipalUser,
	}
	if err := tm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantID,
			Slug:        fmt.Sprintf("%s-%s", label, tok),
			Name:        "Ref Tenant " + label,
			Status:      "active",
			ThemeTokens: []byte(`{}`),
		})
		return err
	}); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	return tc
}

func TestReferenceRegistryLifecycleGuardAndRLS(t *testing.T) {
	if _, err := refregistry.New(nil); err == nil {
		t.Fatal("refregistry.New(nil) must fail")
	}

	tm := mustTxManager(t)
	svc, err := refregistry.New(tm)
	if err != nil {
		t.Fatalf("refregistry.New: %v", err)
	}
	ctx := context.Background()

	tcA := seedTenantContext(t, ctx, tm, "refa")
	tcB := seedTenantContext(t, ctx, tm, "refb")

	targetID := mustUUIDv7(t)
	src1 := mustUUIDv7(t)
	src2 := mustUUIDv7(t)

	// 1. Register idempotently + second source
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		r1, err := svc.RegisterTx(ctx, tx, refregistry.Reference{
			TenantID:     tcA.TenantID,
			SourceModule: "helpdesk",
			SourceEntity: "ticket",
			SourceID:     src1,
			TargetEntity: "org_unit",
			TargetID:     targetID,
		})
		if err != nil {
			return fmt.Errorf("register 1: %w", err)
		}
		r1Again, err := svc.RegisterTx(ctx, tx, refregistry.Reference{
			TenantID:     tcA.TenantID,
			SourceModule: "helpdesk_v2",
			SourceEntity: "ticket",
			SourceID:     src1,
			TargetEntity: "org_unit",
			TargetID:     targetID,
		})
		if err != nil {
			return fmt.Errorf("register 1 idempotent: %w", err)
		}
		if r1Again.ID != r1.ID || r1Again.SourceModule != "helpdesk_v2" {
			return fmt.Errorf("idempotent register mismatch: first=%+v second=%+v", r1, r1Again)
		}

		if _, err := svc.RegisterTx(ctx, tx, refregistry.Reference{
			TenantID:     tcA.TenantID,
			SourceModule: "billing",
			SourceEntity: "invoice",
			SourceID:     src2,
			TargetEntity: "org_unit",
			TargetID:     targetID,
		}); err != nil {
			return fmt.Errorf("register 2: %w", err)
		}

		listed, err := svc.ListTargetsTx(ctx, tx, "org_unit", targetID)
		if err != nil {
			return err
		}
		if len(listed) != 2 {
			return fmt.Errorf("expected 2 targets, got %d", len(listed))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("register/list tx: %v", err)
	}

	// 2. GuardDeleteTx blocks with ReferenceInUse and safe params (target_entity, count)
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		return svc.GuardDeleteTx(ctx, tx, "org_unit", targetID)
	})
	var ce *errcontract.Error
	if !errors.As(err, &ce) {
		t.Fatalf("expected *errcontract.Error, got %v", err)
	}
	if ce.Code != "REFERENCE_IN_USE" || ce.ConnectCode != connect.CodeFailedPrecondition || ce.I18nKey != "err.integrity.reference_in_use" {
		t.Fatalf("unexpected ReferenceInUse error: %+v", ce)
	}
	if ce.Params["target_entity"] != "org_unit" || ce.Params["count"] != "2" || len(ce.Params) != 2 {
		t.Fatalf("unexpected ReferenceInUse params: %+v", ce.Params)
	}

	// 3. RLS isolation: Tenant B and SystemTx cannot see Tenant A's references
	err = tm.WithinTx(ctx, tcB, func(tx pgx.Tx) error {
		listed, err := svc.ListTargetsTx(ctx, tx, "org_unit", targetID)
		if err != nil {
			return err
		}
		if len(listed) != 0 {
			return fmt.Errorf("CROSS-TENANT LEAK: Tenant B saw %d refs", len(listed))
		}
		return svc.GuardDeleteTx(ctx, tx, "org_unit", targetID)
	})
	if err != nil {
		t.Fatalf("Tenant B RLS isolation failed: %v", err)
	}

	err = tm.WithinSystemTx(ctx, "ref-sys-failclosed", uuid.Nil, func(tx pgx.Tx) error {
		listed, err := svc.ListTargetsTx(ctx, tx, "org_unit", targetID)
		if err != nil {
			return err
		}
		if len(listed) != 0 {
			return fmt.Errorf("SystemTx saw %d refs, expected fail-closed 0", len(listed))
		}
		return svc.GuardDeleteTx(ctx, tx, "org_unit", targetID)
	})
	if err != nil {
		t.Fatalf("SystemTx fail-closed check failed: %v", err)
	}

	// Cross-tenant RegisterTx spoof fails with RLS 42501
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, err := svc.RegisterTx(ctx, tx, refregistry.Reference{
			TenantID:     tcB.TenantID,
			SourceModule: "evil",
			SourceEntity: "ticket",
			SourceID:     mustUUIDv7(t),
			TargetEntity: "org_unit",
			TargetID:     targetID,
		})
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("expected RLS 42501 on cross-tenant RegisterTx, got %v", err)
	}

	// 4. UnregisterTx removes 1 ref -> count=1 -> UnregisterBySourceTx removes last -> GuardDeleteTx unblocks!
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		n, err := svc.UnregisterTx(ctx, tx, "ticket", src1, "org_unit", targetID)
		if err != nil {
			return err
		}
		if n != 1 {
			return fmt.Errorf("UnregisterTx deleted %d rows, want 1", n)
		}
		gErr := svc.GuardDeleteTx(ctx, tx, "org_unit", targetID)
		var gce *errcontract.Error
		if !errors.As(gErr, &gce) || gce.Params["count"] != "1" {
			return fmt.Errorf("expected count=1 after first unregister, got %v", gErr)
		}

		n2, err := svc.UnregisterBySourceTx(ctx, tx, "invoice", src2)
		if err != nil {
			return err
		}
		if n2 != 1 {
			return fmt.Errorf("UnregisterBySourceTx deleted %d rows, want 1", n2)
		}
		return svc.GuardDeleteTx(ctx, tx, "org_unit", targetID)
	})
	if err != nil {
		t.Fatalf("unregister and unblock failed: %v", err)
	}
}
