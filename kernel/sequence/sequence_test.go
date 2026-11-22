package sequence_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/sequence"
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
	cfg.MaxConns = 12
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

func seedTenantAndOrgUnit(t *testing.T, ctx context.Context, tm *txmanager.TxManager, label string) (txmanager.TxContext, uuid.UUID) {
	t.Helper()
	userID := mustUUIDv7(t)
	tenantID := mustUUIDv7(t)
	orgID := mustUUIDv7(t)
	tok := strings.ReplaceAll(tenantID.String(), "-", "")[:10]

	if err := tm.WithinSystemTx(ctx, "seq-u-"+tok, uuid.Nil, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateUser(ctx, db.CreateUserParams{
			ID:           userID,
			Email:        fmt.Sprintf("%s-%s@ygg.test", label, tok),
			PasswordHash: "$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$aGFzaA",
			DisplayName:  label,
			Locale:       "id-ID",
			Timezone:     "Asia/Jakarta",
			IsActive:     true,
		})
		return err
	}); err != nil {
		t.Fatalf("create user: %v", err)
	}

	tc := txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "seq-" + tok,
		PrincipalType: txmanager.PrincipalUser,
	}
	if err := tm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantID,
			Slug:        fmt.Sprintf("%s-%s", label, tok),
			Name:        "Seq Tenant " + label,
			Status:      "active",
			ThemeTokens: []byte(`{}`),
		}); err != nil {
			return err
		}
		if _, err := q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:       orgID,
			TenantID: tenantID,
			Kind:     "company",
			Code:     "CO_" + tok,
			Name:     "Company " + tok,
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("create tenant/org: %v", err)
	}
	return tc, orgID
}

func TestSequenceUnitValidation(t *testing.T) {
	if _, err := sequence.New(nil); err == nil {
		t.Fatal("sequence.New(nil) must fail")
	}
	tm := mustTxManager(t)
	svc, err := sequence.New(tm)
	if err != nil {
		t.Fatalf("sequence.New: %v", err)
	}

	ctx := context.Background()
	tc := txmanager.TxContext{
		TenantID:      mustUUIDv7(t),
		UserID:        mustUUIDv7(t),
		TraceID:       "seq-val-1",
		PrincipalType: txmanager.PrincipalUser,
	}

	for _, bad := range []sequence.NextRequest{
		{TenantID: tc.TenantID, ScopeKey: "   "},
		{TenantID: tc.TenantID, ScopeKey: "tkt", PadLength: -1},
		{TenantID: tc.TenantID, ScopeKey: "tkt", PadLength: 19},
		{TenantID: mustUUIDv7(t), ScopeKey: "tkt", PadLength: 4}, // mismatched TenantID
	} {
		_, err := svc.Next(ctx, tc, bad)
		var ce *errcontract.Error
		if !errors.As(err, &ce) || ce.Code != "VALIDATION_FAILED" {
			t.Fatalf("expected VALIDATION_FAILED for %+v, got %v", bad, err)
		}
	}
}

func TestSequenceFormattingOrgUnitNullAndTenantIsolation(t *testing.T) {
	tm := mustTxManager(t)
	svc, err := sequence.New(tm)
	if err != nil {
		t.Fatalf("sequence.New: %v", err)
	}
	ctx := context.Background()

	tcA, orgA := seedTenantAndOrgUnit(t, ctx, tm, "seqa")
	tcB, _ := seedTenantAndOrgUnit(t, ctx, tm, "seqb")

	// 1. Default PadLength (0 -> 4) with org_unit_id = NULL
	r1, err := svc.Next(ctx, tcA, sequence.NextRequest{
		ScopeKey: "helpdesk.ticket:2026",
		Prefix:   "TKT-2026-",
	})
	if err != nil {
		t.Fatalf("Next NULL #1: %v", err)
	}
	if r1.Value != 1 || r1.Formatted != "TKT-2026-0001" {
		t.Fatalf("unexpected r1: %+v", r1)
	}

	// 2. Second call with org_unit_id = NULL hits same row (NULLS NOT DISTINCT -> Value=2)
	r2, err := svc.Next(ctx, tcA, sequence.NextRequest{
		ScopeKey: "helpdesk.ticket:2026",
		Prefix:   "TKT-2026-",
	})
	if err != nil {
		t.Fatalf("Next NULL #2: %v", err)
	}
	if r2.Value != 2 || r2.Formatted != "TKT-2026-0002" {
		t.Fatalf("unexpected r2 (NULLS NOT DISTINCT check): %+v", r2)
	}

	// 3. Non-null org_unit_id in same tenant & scope_key starts independently at 1, with PadLength=6
	rOrg, err := svc.Next(ctx, tcA, sequence.NextRequest{
		OrgUnitID: uuid.NullUUID{UUID: orgA, Valid: true},
		ScopeKey:  "helpdesk.ticket:2026",
		Prefix:    "BR1-",
		PadLength: 6,
	})
	if err != nil {
		t.Fatalf("Next orgA: %v", err)
	}
	if rOrg.Value != 1 || rOrg.Formatted != "BR1-000001" {
		t.Fatalf("unexpected orgA seq: %+v", rOrg)
	}

	// 4. PadLength=18 formatting
	r18, err := svc.Next(ctx, tcA, sequence.NextRequest{
		ScopeKey:  "long.pad",
		Prefix:    "L-",
		PadLength: 18,
	})
	if err != nil {
		t.Fatalf("Next pad 18: %v", err)
	}
	if r18.Formatted != "L-000000000000000001" {
		t.Fatalf("unexpected pad 18 formatted: %q", r18.Formatted)
	}

	// 5. Tenant B with identical ScopeKey & NULL org_unit_id starts independently at 1
	rB, err := svc.Next(ctx, tcB, sequence.NextRequest{
		ScopeKey: "helpdesk.ticket:2026",
		Prefix:   "TKT-2026-",
	})
	if err != nil {
		t.Fatalf("Next tenant B: %v", err)
	}
	if rB.Value != 1 || rB.Formatted != "TKT-2026-0001" {
		t.Fatalf("unexpected tenant B seq: %+v", rB)
	}

	// 6. Cross-tenant NextTx spoof rejected by RLS (SQLSTATE 42501)
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, err := svc.NextTx(ctx, tx, sequence.NextRequest{
			TenantID: tcB.TenantID,
			ScopeKey: "spoof",
			Prefix:   "X-",
		})
		return err
	})
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Fatalf("expected RLS 42501 for cross-tenant NextTx, got %v", err)
	}

	// 7. Rolled-back transaction must NOT consume a sequence number (gap-free)
	_ = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		if _, err := svc.NextTx(ctx, tx, sequence.NextRequest{
			TenantID: tcA.TenantID,
			ScopeKey: "helpdesk.ticket:2026",
			Prefix:   "TKT-2026-",
		}); err != nil {
			return err
		}
		return errors.New("abort business tx")
	})
	r3, err := svc.Next(ctx, tcA, sequence.NextRequest{
		ScopeKey: "helpdesk.ticket:2026",
		Prefix:   "TKT-2026-",
	})
	if err != nil {
		t.Fatalf("Next after rollback: %v", err)
	}
	if r3.Value != 3 || r3.Formatted != "TKT-2026-0003" {
		t.Fatalf("expected gap-free value 3 after rolled-back tx, got %+v", r3)
	}
}

func TestSequenceConcurrency50GoroutinesNoDuplicatesOrGaps(t *testing.T) {
	tm := mustTxManager(t)
	svc, err := sequence.New(tm)
	if err != nil {
		t.Fatalf("sequence.New: %v", err)
	}
	ctx := context.Background()

	tc, orgID := seedTenantAndOrgUnit(t, ctx, tm, "seqconc")

	const workers = 50
	results := make([]sequence.Result, workers)
	errs := make([]error, workers)

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func(idx int) {
			defer wg.Done()
			workerTC := tc
			workerTC.TraceID = fmt.Sprintf("seq-conc-%02d", idx)
			results[idx], errs[idx] = svc.Next(ctx, workerTC, sequence.NextRequest{
				OrgUnitID: uuid.NullUUID{UUID: orgID, Valid: true},
				ScopeKey:  "conc.invoice:2026",
				Prefix:    "INV-2026-",
				PadLength: 4,
			})
		}(i)
	}
	wg.Wait()

	seen := make(map[int64]bool, workers)
	for i := 0; i < workers; i++ {
		if errs[i] != nil {
			t.Fatalf("worker %d failed: %v", i, errs[i])
		}
		v := results[i].Value
		if v < 1 || v > workers {
			t.Fatalf("worker %d out-of-range value %d", i, v)
		}
		if seen[v] {
			t.Fatalf("duplicate sequence value %d", v)
		}
		seen[v] = true
		wantFmt := fmt.Sprintf("INV-2026-%04d", v)
		if results[i].Formatted != wantFmt {
			t.Fatalf("worker %d formatted=%q, want %q", i, results[i].Formatted, wantFmt)
		}
	}
	if len(seen) != workers {
		t.Fatalf("expected %d unique values 1..%d, got %d", workers, workers, len(seen))
	}
}
