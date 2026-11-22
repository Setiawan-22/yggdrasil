package seeder_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/seeder"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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
	cfg.MaxConns = 8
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

	if err := tm.WithinSystemTx(ctx, "seed-u-"+tok, uuid.Nil, func(tx pgx.Tx) error {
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
		TraceID:       "seed-" + tok,
		PrincipalType: txmanager.PrincipalUser,
	}
	if err := tm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantID,
			Slug:        fmt.Sprintf("%s-%s", label, tok),
			Name:        "Seed Tenant " + label,
			Status:      "active",
			ThemeTokens: []byte(`{}`),
		})
		return err
	}); err != nil {
		t.Fatalf("create tenant: %v", err)
	}
	return tc
}

func TestSeederUnitValidationAndChecksum(t *testing.T) {
	if _, err := seeder.New(nil, nil); err == nil {
		t.Fatal("seeder.New(nil, nil) must fail")
	}

	got := seeder.ChecksumBytes([]byte("abc"), []byte("123"))
	sum := sha256.Sum256([]byte("abc123"))
	want := hex.EncodeToString(sum[:])
	if got != want {
		t.Fatalf("ChecksumBytes = %q, want %q", got, want)
	}

	tm := mustTxManager(t)
	runner, err := seeder.New(tm, nil)
	if err != nil {
		t.Fatalf("seeder.New: %v", err)
	}
	ctx := context.Background()

	// RunGlobal rejects TenantScoped=true
	err = runner.RunGlobal(ctx, "seed-val-1", seeder.Seed{
		Key:          "k1",
		TenantScoped: true,
		Checksum:     got,
		Run:          func(context.Context, pgx.Tx) error { return nil },
	})
	if err == nil {
		t.Fatal("RunGlobal must reject TenantScoped=true")
	}

	// RunForTenant rejects TenantScoped=false
	tc := txmanager.TxContext{
		TenantID:      mustUUIDv7(t),
		UserID:        mustUUIDv7(t),
		TraceID:       "seed-val-2",
		PrincipalType: txmanager.PrincipalUser,
	}
	err = runner.RunForTenant(ctx, tc, seeder.Seed{
		Key:          "k2",
		TenantScoped: false,
		Checksum:     got,
		Run:          func(context.Context, pgx.Tx) error { return nil },
	})
	if err == nil {
		t.Fatal("RunForTenant must reject TenantScoped=false")
	}

	// Empty key / checksum / nil Run rejected
	for _, bad := range []seeder.Seed{
		{Key: "", TenantScoped: false, Checksum: got, Run: func(context.Context, pgx.Tx) error { return nil }},
		{Key: "k", TenantScoped: false, Checksum: "", Run: func(context.Context, pgx.Tx) error { return nil }},
		{Key: "k", TenantScoped: false, Checksum: got, Run: nil},
	} {
		if err := runner.RunGlobal(ctx, "seed-val-3", bad); err == nil {
			t.Fatalf("expected error for invalid seed %+v", bad)
		}
	}
}

func TestSeederGlobalAndTenantIdempotencyChecksumAndRollback(t *testing.T) {
	tm := mustTxManager(t)
	runner, err := seeder.New(tm, obs.NewLogger(nil, 0))
	if err != nil {
		t.Fatalf("seeder.New: %v", err)
	}
	ctx := context.Background()
	tok := strings.ReplaceAll(mustUUIDv7(t).String(), "-", "")[:10]

	tcA := seedTenantContext(t, ctx, tm, "sda")
	tcB := seedTenantContext(t, ctx, tm, "sdb")

	sharedKey := "shared.role.defaults." + tok

	// 1. Global seed: initial run -> skip on same checksum -> re-run on checksum change
	var globalRuns int
	roleCodeGlobal := "sys_role_" + tok
	err = runner.RunGlobal(ctx, "seed-g1-"+tok, seeder.Seed{
		Key:          sharedKey,
		TenantScoped: false,
		Checksum:     seeder.ChecksumBytes([]byte("v1")),
		Run: func(ctx context.Context, tx pgx.Tx) error {
			globalRuns++
			_, err := db.New(tx).CreateRole(ctx, db.CreateRoleParams{
				ID:              mustUUIDv7(t),
				Code:            roleCodeGlobal,
				Name:            "System Role v1",
				IsSystem:        true,
				PermissionCodes: []string{"core.read"},
			})
			return err
		},
	})
	if err != nil {
		t.Fatalf("global seed v1: %v", err)
	}
	if globalRuns != 1 {
		t.Fatalf("globalRuns = %d, want 1", globalRuns)
	}

	// Repeat with same checksum -> skipped
	err = runner.RunGlobal(ctx, "seed-g2-"+tok, seeder.Seed{
		Key:          sharedKey,
		TenantScoped: false,
		Checksum:     seeder.ChecksumBytes([]byte("v1")),
		Run: func(context.Context, pgx.Tx) error {
			globalRuns++
			return nil
		},
	})
	if err != nil {
		t.Fatalf("global seed repeat: %v", err)
	}
	if globalRuns != 1 {
		t.Fatalf("expected global seed skip on unchanged checksum, got runs=%d", globalRuns)
	}

	// Changed checksum -> re-executes and updates history
	err = runner.RunGlobal(ctx, "seed-g3-"+tok, seeder.Seed{
		Key:          sharedKey,
		TenantScoped: false,
		Checksum:     seeder.ChecksumBytes([]byte("v2")),
		Run: func(ctx context.Context, tx pgx.Tx) error {
			globalRuns++
			_, err := tx.Exec(ctx, `UPDATE core.roles SET name = $1 WHERE tenant_id IS NULL AND code = $2`, "System Role v2", roleCodeGlobal)
			return err
		},
	})
	if err != nil {
		t.Fatalf("global seed v2: %v", err)
	}
	if globalRuns != 2 {
		t.Fatalf("expected globalRuns=2 after checksum change, got %d", globalRuns)
	}

	// 2. Tenant-scoped seed with the SAME key does NOT collide with global seed and isolates Tenant A vs Tenant B
	var runsA, runsB int
	tenantRoleCode := "tenant_role_" + tok
	seedTenantA := seeder.Seed{
		Key:          sharedKey,
		TenantScoped: true,
		Checksum:     seeder.ChecksumBytes([]byte("tenant-v1")),
		Run: func(ctx context.Context, tx pgx.Tx) error {
			runsA++
			_, err := db.New(tx).CreateRole(ctx, db.CreateRoleParams{
				ID:              mustUUIDv7(t),
				TenantID:        uuid.NullUUID{UUID: tcA.TenantID, Valid: true},
				Code:            tenantRoleCode,
				Name:            "Tenant A Role",
				IsSystem:        false,
				PermissionCodes: []string{"ticket.read"},
			})
			return err
		},
	}
	if err := runner.RunForTenant(ctx, tcA, seedTenantA); err != nil {
		t.Fatalf("RunForTenant A #1: %v", err)
	}
	if err := runner.RunForTenant(ctx, tcA, seedTenantA); err != nil {
		t.Fatalf("RunForTenant A #2: %v", err)
	}
	if runsA != 1 {
		t.Fatalf("runsA = %d, want 1 (idempotent)", runsA)
	}

	// Tenant B with same key & checksum must still execute once
	seedTenantB := seeder.Seed{
		Key:          sharedKey,
		TenantScoped: true,
		Checksum:     seeder.ChecksumBytes([]byte("tenant-v1")),
		Run: func(ctx context.Context, tx pgx.Tx) error {
			runsB++
			_, err := db.New(tx).CreateRole(ctx, db.CreateRoleParams{
				ID:              mustUUIDv7(t),
				TenantID:        uuid.NullUUID{UUID: tcB.TenantID, Valid: true},
				Code:            tenantRoleCode,
				Name:            "Tenant B Role",
				IsSystem:        false,
				PermissionCodes: []string{"ticket.read"},
			})
			return err
		},
	}
	if err := runner.RunForTenant(ctx, tcB, seedTenantB); err != nil {
		t.Fatalf("RunForTenant B #1: %v", err)
	}
	if runsB != 1 {
		t.Fatalf("runsB = %d, want 1", runsB)
	}

	// Verify Tenant A's checksum change only re-runs Tenant A, leaving Tenant B skipped
	if err := runner.RunForTenant(ctx, tcA, seeder.Seed{
		Key:          sharedKey,
		TenantScoped: true,
		Checksum:     seeder.ChecksumBytes([]byte("tenant-v2")),
		Run: func(context.Context, pgx.Tx) error {
			runsA++
			return nil
		},
	}); err != nil {
		t.Fatalf("RunForTenant A v2: %v", err)
	}
	if runsA != 2 {
		t.Fatalf("runsA after checksum update = %d, want 2", runsA)
	}
	if err := runner.RunForTenant(ctx, tcB, seedTenantB); err != nil {
		t.Fatalf("RunForTenant B repeat: %v", err)
	}
	if runsB != 1 {
		t.Fatalf("runsB should remain 1, got %d", runsB)
	}

	// 3. Rollback on failure: DB mutation + seeder_history must both roll back atomically
	rollbackKey := "rollback.seed." + tok
	rollbackRoleCode := "rb_role_" + tok
	boom := errors.New("intentional seed failure")

	err = runner.RunForTenant(ctx, tcA, seeder.Seed{
		Key:          rollbackKey,
		TenantScoped: true,
		Checksum:     seeder.ChecksumBytes([]byte("rb-v1")),
		Run: func(ctx context.Context, tx pgx.Tx) error {
			if _, err := db.New(tx).CreateRole(ctx, db.CreateRoleParams{
				ID:              mustUUIDv7(t),
				TenantID:        uuid.NullUUID{UUID: tcA.TenantID, Valid: true},
				Code:            rollbackRoleCode,
				Name:            "Should Rollback",
				IsSystem:        false,
				PermissionCodes: []string{"ticket.create"},
			}); err != nil {
				return err
			}
			return boom
		},
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got %v", err)
	}

	// Confirm neither role nor seeder_history row persisted
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		var roleCount int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM core.roles WHERE code = $1`, rollbackRoleCode).Scan(&roleCount); err != nil {
			return err
		}
		if roleCount != 0 {
			return fmt.Errorf("role leaked despite failed seed: count=%d", roleCount)
		}
		_, err := db.New(tx).GetSeederHistory(ctx, db.GetSeederHistoryParams{
			SeederKey: rollbackKey,
			TenantID:  uuid.NullUUID{UUID: tcA.TenantID, Valid: true},
		})
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("expected ErrNoRows in seeder_history after rollback, got %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("verify rollback failed: %v", err)
	}
}

func TestSeederConcurrentGlobalLocking(t *testing.T) {
	tm := mustTxManager(t)
	runner, err := seeder.New(tm, obs.NewLogger(nil, 0))
	if err != nil {
		t.Fatalf("seeder.New: %v", err)
	}
	ctx := context.Background()
	tok := strings.ReplaceAll(mustUUIDv7(t).String(), "-", "")[:10]
	key := "conc.global." + tok
	checksum := seeder.ChecksumBytes([]byte("conc-v1"))

	var execCount atomic.Int32
	const goroutines = 8
	errs := make([]error, goroutines)
	var wg sync.WaitGroup
	wg.Add(goroutines)

	for i := 0; i < goroutines; i++ {
		go func(idx int) {
			defer wg.Done()
			errs[idx] = runner.RunGlobal(ctx, fmt.Sprintf("seed-conc-%d-%s", idx, tok), seeder.Seed{
				Key:          key,
				TenantScoped: false,
				Checksum:     checksum,
				Run: func(context.Context, pgx.Tx) error {
					execCount.Add(1)
					time.Sleep(10 * time.Millisecond)
					return nil
				},
			})
		}(i)
	}
	wg.Wait()

	for i, e := range errs {
		if e != nil {
			t.Fatalf("goroutine %d failed: %v", i, e)
		}
	}
	if got := execCount.Load(); got != 1 {
		t.Fatalf("expected concurrent RunGlobal to execute Run exactly once, got %d", got)
	}
}
