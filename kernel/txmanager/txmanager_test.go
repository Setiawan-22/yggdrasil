package txmanager_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

const defaultTestAppDSN = "postgres://ygg_app:ygg_app_dev_password@127.0.0.1:5432/yggdrasil?sslmode=disable"

func testAppDSN() string {
	if dsn := os.Getenv("YGG_TEST_APP_DSN"); dsn != "" {
		return dsn
	}
	return defaultTestAppDSN
}

func mustPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(testAppDSN())
	if err != nil {
		t.Fatalf("parse pool config: %v", err)
	}
	cfg.MaxConns = maxConns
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
	return pool
}

func mustTxManager(t *testing.T, pool *pgxpool.Pool, logger *slog.Logger) *txmanager.TxManager {
	t.Helper()
	tm, err := txmanager.New(pool, logger)
	if err != nil {
		t.Fatalf("txmanager.New: %v", err)
	}
	return tm
}

func mustNewV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func shortSlugToken(id uuid.UUID) string {
	return strings.ReplaceAll(id.String(), "-", "")[:12]
}

func seedUser(t *testing.T, ctx context.Context, tm *txmanager.TxManager, label string) db.CoreUser {
	t.Helper()
	userID := mustNewV7(t)
	var created db.CoreUser
	err := tm.WithinSystemTx(ctx, "seed-usr-"+shortSlugToken(userID), uuid.Nil, func(tx pgx.Tx) error {
		var err error
		created, err = db.New(tx).CreateUser(ctx, db.CreateUserParams{
			ID:           userID,
			Email:        fmt.Sprintf("%s-%s@ygg.test", label, userID.String()),
			PasswordHash: "$argon2id$v=19$m=65536,t=3,p=2$c2FsdA$aGFzaA",
			DisplayName:  label,
			Locale:       "id-ID",
			Timezone:     "Asia/Jakarta",
			IsActive:     true,
		})
		return err
	})
	if err != nil {
		t.Fatalf("seed user %s: %v", label, err)
	}
	return created
}

func seedTenantAndOrg(t *testing.T, ctx context.Context, tm *txmanager.TxManager, userID uuid.UUID, prefix string) (uuid.UUID, uuid.UUID) {
	t.Helper()
	tenantID := mustNewV7(t)
	orgUnitID := mustNewV7(t)
	tok := shortSlugToken(tenantID)

	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "seed-ten-" + tok,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantID,
			Slug:        fmt.Sprintf("%s-%s", prefix, tok),
			Name:        fmt.Sprintf("Tenant %s %s", prefix, tok),
			Status:      "active",
			ThemeTokens: []byte(`{}`),
			CreatedBy:   uuid.NullUUID{UUID: userID, Valid: true},
			UpdatedBy:   uuid.NullUUID{UUID: userID, Valid: true},
		}); err != nil {
			return fmt.Errorf("create tenant: %w", err)
		}

		if _, err := q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:        orgUnitID,
			TenantID:  tenantID,
			Kind:      "company",
			Code:      "CO_" + tok,
			Name:      "Company " + tok,
			CreatedBy: uuid.NullUUID{UUID: userID, Valid: true},
			UpdatedBy: uuid.NullUUID{UUID: userID, Valid: true},
		}); err != nil {
			return fmt.Errorf("create org_unit: %w", err)
		}

		if _, err := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:               mustNewV7(t),
			TenantID:         tenantID,
			UserID:           userID,
			DefaultOrgUnitID: uuid.NullUUID{UUID: orgUnitID, Valid: true},
			Roles:            []string{"admin"},
			Status:           "active",
			CreatedBy:        uuid.NullUUID{UUID: userID, Valid: true},
			UpdatedBy:        uuid.NullUUID{UUID: userID, Valid: true},
		}); err != nil {
			return fmt.Errorf("create membership: %w", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("seed tenant %s: %v", prefix, err)
	}
	return tenantID, orgUnitID
}

func assertPgCode(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected SQLSTATE %s, got nil", wantCode)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("expected *pgconn.PgError(%s), got %T: %v", wantCode, err, err)
	}
	if pgErr.Code != wantCode {
		t.Fatalf("expected SQLSTATE %s, got %s (%s)", wantCode, pgErr.Code, pgErr.Message)
	}
}

func TestTxManagerUnitContract(t *testing.T) {
	// Ensure TxManager has no exported Pool() getter (enforcing TxManager boundary).
	tmType := reflect.TypeOf(&txmanager.TxManager{})
	if _, hasPool := tmType.MethodByName("Pool"); hasPool {
		t.Fatal("TxManager must NOT expose a Pool() getter")
	}

	if _, err := txmanager.New(nil, nil); err == nil {
		t.Fatal("New(nil, nil) must return error")
	}

	for _, pt := range []txmanager.PrincipalType{txmanager.PrincipalUser, txmanager.PrincipalServiceAccount, txmanager.PrincipalSystem} {
		if !pt.Valid() {
			t.Errorf("PrincipalType(%q).Valid() = false", pt)
		}
	}
	if txmanager.PrincipalType("Anonymous").Valid() {
		t.Error("PrincipalType(\"Anonymous\").Valid() = true")
	}

	validTraces := []string{"a", "trace-123", strings.Repeat("Z", 64), "!~"}
	for _, tr := range validTraces {
		if err := txmanager.ValidateTraceID(tr); err != nil {
			t.Errorf("ValidateTraceID(%q) unexpected error: %v", tr, err)
		}
	}

	badTraces := []string{"", " ", "bad trace", "bad\ttrace", "bad\ntrace", "bad\x00trace", strings.Repeat("a", 65), "bad\x7f", "bad-é"}
	for _, tr := range badTraces {
		if err := txmanager.ValidateTraceID(tr); err == nil {
			t.Errorf("ValidateTraceID(%q) succeeded, want error", tr)
		}
	}
}

func TestRoleRLSCatalogAndFailClosed(t *testing.T) {
	pool := mustPool(t, 2)
	tm := mustTxManager(t, pool, obs.NewLogger(&bytes.Buffer{}, slog.LevelInfo))
	ctx := context.Background()

	var currentUser string
	var rolSuper, rolBypassRLS bool
	if err := pool.QueryRow(ctx, `SELECT current_user, r.rolsuper, r.rolbypassrls FROM pg_roles r WHERE r.rolname = current_user`).Scan(&currentUser, &rolSuper, &rolBypassRLS); err != nil {
		t.Fatalf("query role metadata: %v", err)
	}
	if currentUser != "ygg_app" || rolSuper || rolBypassRLS {
		t.Fatalf("unexpected role flags: user=%q super=%v bypassrls=%v", currentUser, rolSuper, rolBypassRLS)
	}

	for _, tbl := range []struct {
		name      string
		wantRLS   bool
		wantForce bool
	}{
		{"tenants", true, true},
		{"org_units", true, true},
		{"tenant_memberships", true, true},
		{"files", true, true},
		{"audit_logs", true, true},
		{"users", false, false},
	} {
		var rls, force bool
		err := pool.QueryRow(ctx, `
			SELECT c.relrowsecurity, c.relforcerowsecurity
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = 'core' AND c.relname = $1
		`, tbl.name).Scan(&rls, &force)
		if err != nil {
			t.Fatalf("query pg_class core.%s: %v", tbl.name, err)
		}
		if rls != tbl.wantRLS || force != tbl.wantForce {
			t.Fatalf("core.%s RLS=(%v,%v), want (%v,%v)", tbl.name, rls, force, tbl.wantRLS, tbl.wantForce)
		}
	}

	// Tamper resistance on core.audit_logs
	for _, stmt := range []string{
		`INSERT INTO core.audit_logs (principal_type, schema_name, table_name, action) VALUES ('System', 'core', 'users', 'INSERT')`,
		`UPDATE core.audit_logs SET action = 'DELETE'`,
		`DELETE FROM core.audit_logs`,
		`TRUNCATE TABLE core.audit_logs`,
	} {
		_, err := pool.Exec(ctx, stmt)
		assertPgCode(t, err, "42501")
	}

	// Seed Tenant A file and confirm unset GUC (raw pool) and WithinSystemTx fail closed on tenant tables.
	userA := seedUser(t, ctx, tm, "failclosed-a")
	tenantA, _ := seedTenantAndOrg(t, ctx, tm, userA.ID, "fc")
	fileID := mustNewV7(t)

	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "fc-file-" + shortSlugToken(fileID),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateFile(ctx, db.CreateFileParams{
			ID:            fileID,
			TenantID:      tenantA,
			StorageDriver: "local",
			ObjectKey:     "tenants/" + tenantA.String() + "/" + fileID.String(),
			Filename:      "secret.txt",
			MimeType:      "text/plain",
			SizeBytes:     12,
			Sha256:        strings.Repeat("a", 64),
			CreatedBy:     uuid.NullUUID{UUID: userA.ID, Valid: true},
			UpdatedBy:     uuid.NullUUID{UUID: userA.ID, Valid: true},
		})
		return err
	})
	if err != nil {
		t.Fatalf("create file: %v", err)
	}

	if _, err := db.New(pool).GetFileByID(ctx, fileID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("raw pool GetFileByID without GUCs returned err=%v, want ErrNoRows", err)
	}

	_, err = db.New(pool).CreateFile(ctx, db.CreateFileParams{
		ID:            mustNewV7(t),
		TenantID:      tenantA,
		StorageDriver: "local",
		ObjectKey:     "spoof/raw",
		Filename:      "x.txt",
		MimeType:      "text/plain",
		SizeBytes:     1,
		Sha256:        strings.Repeat("b", 64),
	})
	assertPgCode(t, err, "42501")

	err = tm.WithinSystemTx(ctx, "fc-sys-chk", userA.ID, func(tx pgx.Tx) error {
		q := db.New(tx)
		u, err := q.GetUserByID(ctx, userA.ID)
		if err != nil || u.ID != userA.ID {
			return fmt.Errorf("expected SystemTx to read core.users, got err=%v", err)
		}
		if _, err := q.GetFileByID(ctx, fileID); !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("expected SystemTx GetFileByID to fail closed with ErrNoRows, got %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithinSystemTx check failed: %v", err)
	}
}

func TestCrossTenantSpoofRejection(t *testing.T) {
	pool := mustPool(t, 4)
	tm := mustTxManager(t, pool, obs.NewLogger(&bytes.Buffer{}, slog.LevelInfo))
	ctx := context.Background()

	userA := seedUser(t, ctx, tm, "spoof-a")
	userB := seedUser(t, ctx, tm, "spoof-b")
	tenantA, _ := seedTenantAndOrg(t, ctx, tm, userA.ID, "spfa")
	tenantB, _ := seedTenantAndOrg(t, ctx, tm, userB.ID, "spfb")

	fileB := mustNewV7(t)
	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantB,
		UserID:        userB.ID,
		TraceID:       "spf-seed-b-" + shortSlugToken(fileB),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateFile(ctx, db.CreateFileParams{
			ID:            fileB,
			TenantID:      tenantB,
			StorageDriver: "local",
			ObjectKey:     "spoof/" + tenantB.String() + "/" + fileB.String(),
			Filename:      "b-confidential.txt",
			MimeType:      "text/plain",
			SizeBytes:     64,
			Sha256:        strings.Repeat("f", 64),
		})
		return err
	})
	if err != nil {
		t.Fatalf("seed Tenant B file: %v", err)
	}

	tcA := txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "spf-atk-a-" + shortSlugToken(tenantA),
		PrincipalType: txmanager.PrincipalUser,
	}

	// 1. Spoof INSERT into core.files with Tenant B ID under Tenant A context -> 42501
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateFile(ctx, db.CreateFileParams{
			ID:            mustNewV7(t),
			TenantID:      tenantB,
			StorageDriver: "local",
			ObjectKey:     "spoof/evil",
			Filename:      "evil.txt",
			MimeType:      "text/plain",
			SizeBytes:     1,
			Sha256:        strings.Repeat("0", 64),
		})
		return err
	})
	assertPgCode(t, err, "42501")

	// 2. Spoof INSERT into core.tenant_memberships with Tenant B ID under Tenant A context -> 42501
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:       mustNewV7(t),
			TenantID: tenantB,
			UserID:   userA.ID,
			Roles:    []string{"owner"},
			Status:   "active",
		})
		return err
	})
	assertPgCode(t, err, "42501")

	// 3. Mutate an owned Tenant A file's tenant_id to Tenant B -> 42501
	fileA := mustNewV7(t)
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateFile(ctx, db.CreateFileParams{
			ID:            fileA,
			TenantID:      tenantA,
			StorageDriver: "local",
			ObjectKey:     "owned/" + tenantA.String() + "/" + fileA.String(),
			Filename:      "a-owned.txt",
			MimeType:      "text/plain",
			SizeBytes:     10,
			Sha256:        strings.Repeat("1", 64),
		})
		return err
	})
	if err != nil {
		t.Fatalf("create Tenant A file: %v", err)
	}

	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE core.files SET tenant_id = $1 WHERE id = $2`, tenantB, fileA)
		return err
	})
	assertPgCode(t, err, "42501")

	// 4. Direct SQL SET LOCAL bypassing TxManager still isolates Tenant A from Tenant B.
	rawTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin raw tx: %v", err)
	}
	defer func() { _ = rawTx.Rollback(ctx) }()

	if _, err := rawTx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantA.String()); err != nil {
		t.Fatalf("set_config: %v", err)
	}
	var count int
	if err := rawTx.QueryRow(ctx, `SELECT count(*) FROM core.files WHERE id = $1`, fileB).Scan(&count); err != nil {
		t.Fatalf("query fileB in raw SET LOCAL tx: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 rows for fileB in direct SET LOCAL tx, got %d", count)
	}
}

func TestConcurrent100GoroutinesRLSIsolationAndAudit(t *testing.T) {
	pool := mustPool(t, 5)
	tm := mustTxManager(t, pool, obs.NewLogger(&bytes.Buffer{}, slog.LevelInfo))
	ctx := context.Background()

	userA := seedUser(t, ctx, tm, "conc-a")
	userB := seedUser(t, ctx, tm, "conc-b")
	tenantA, orgA := seedTenantAndOrg(t, ctx, tm, userA.ID, "conca")
	tenantB, orgB := seedTenantAndOrg(t, ctx, tm, userB.ID, "concb")

	seedProbeFile := func(tenantID, userID uuid.UUID, label string) uuid.UUID {
		fid := mustNewV7(t)
		err := tm.WithinTx(ctx, txmanager.TxContext{
			TenantID:      tenantID,
			UserID:        userID,
			TraceID:       "probe-" + shortSlugToken(fid),
			PrincipalType: txmanager.PrincipalUser,
		}, func(tx pgx.Tx) error {
			_, err := db.New(tx).CreateFile(ctx, db.CreateFileParams{
				ID:            fid,
				TenantID:      tenantID,
				StorageDriver: "local",
				ObjectKey:     fmt.Sprintf("probes/%s/%s", tenantID.String(), fid.String()),
				Filename:      label + ".txt",
				MimeType:      "text/plain",
				SizeBytes:     42,
				Sha256:        strings.Repeat("c", 64),
				CreatedBy:     uuid.NullUUID{UUID: userID, Valid: true},
				UpdatedBy:     uuid.NullUUID{UUID: userID, Valid: true},
			})
			return err
		})
		if err != nil {
			t.Fatalf("seed probe file %s: %v", label, err)
		}
		return fid
	}

	probeA := seedProbeFile(tenantA, userA.ID, "probe-a")
	probeB := seedProbeFile(tenantB, userB.ID, "probe-b")

	const workers = 100
	type workerRes struct {
		tenantID      uuid.UUID
		userID        uuid.UUID
		principalType txmanager.PrincipalType
		traceID       string
		fileID        uuid.UUID
		err           error
	}

	indices := make([]int, workers)
	for i := range indices {
		indices[i] = i
	}
	rand.Shuffle(len(indices), func(i, j int) {
		indices[i], indices[j] = indices[j], indices[i]
	})

	results := make([]workerRes, workers)
	var wg sync.WaitGroup
	wg.Add(workers)

	for pos, idx := range indices {
		go func(slot, workerIdx int) {
			defer wg.Done()

			ownTenant, ownOrg, ownUser, otherProbe := tenantA, orgA, userA.ID, probeB
			principal := txmanager.PrincipalUser
			if workerIdx%2 == 1 {
				ownTenant, ownOrg, ownUser, otherProbe = tenantB, orgB, userB.ID, probeA
				principal = txmanager.PrincipalServiceAccount
			}

			fileID, err := uuid.NewV7()
			if err != nil {
				results[slot] = workerRes{err: err}
				return
			}
			traceID := fmt.Sprintf("m2-%03d-%s", workerIdx, shortSlugToken(fileID))
			time.Sleep(time.Duration(rand.IntN(8)) * time.Millisecond)

			err = tm.WithinTx(ctx, txmanager.TxContext{
				TenantID:      ownTenant,
				UserID:        ownUser,
				TraceID:       traceID,
				PrincipalType: principal,
			}, func(tx pgx.Tx) error {
				q := db.New(tx)

				// 1. Verify tenants, org_units, and tenant_memberships visible rows belong strictly to ownTenant.
				tenants, err := tx.Query(ctx, `SELECT id FROM core.tenants WHERE id IN ($1, $2)`, tenantA, tenantB)
				if err != nil {
					return fmt.Errorf("query tenants: %w", err)
				}
				var seenTenants []uuid.UUID
				for tenants.Next() {
					var tid uuid.UUID
					if err := tenants.Scan(&tid); err != nil {
						tenants.Close()
						return err
					}
					seenTenants = append(seenTenants, tid)
				}
				tenants.Close()
				if err := tenants.Err(); err != nil {
					return err
				}
				for _, tid := range seenTenants {
					if tid != ownTenant {
						return fmt.Errorf("CROSS-TENANT LEAK in core.tenants: got %s in %s tx", tid, ownTenant)
					}
				}

				orgs, err := q.ListOrgUnits(ctx)
				if err != nil {
					return fmt.Errorf("list org_units: %w", err)
				}
				foundOwnOrg := false
				for _, o := range orgs {
					if o.TenantID != ownTenant {
						return fmt.Errorf("CROSS-TENANT LEAK in core.org_units: got %s in %s tx", o.TenantID, ownTenant)
					}
					if o.ID == ownOrg {
						foundOwnOrg = true
					}
				}
				if !foundOwnOrg {
					return fmt.Errorf("own org_unit %s missing", ownOrg)
				}

				memberships, err := q.ListTenantMemberships(ctx)
				if err != nil {
					return fmt.Errorf("list memberships: %w", err)
				}
				for _, m := range memberships {
					if m.TenantID != ownTenant {
						return fmt.Errorf("CROSS-TENANT LEAK in core.tenant_memberships: got %s in %s tx", m.TenantID, ownTenant)
					}
				}

				// 2. Insert + Update + Soft-delete core.files row for ownTenant, and probe other tenant's file.
				created, err := q.CreateFile(ctx, db.CreateFileParams{
					ID:            fileID,
					TenantID:      ownTenant,
					StorageDriver: "local",
					ObjectKey:     fmt.Sprintf("conc/%s/%s", ownTenant.String(), fileID.String()),
					Filename:      fmt.Sprintf("file-%d.bin", workerIdx),
					MimeType:      "application/octet-stream",
					SizeBytes:     int64(workerIdx + 10),
					Sha256:        strings.Repeat("d", 64),
					CreatedBy:     uuid.NullUUID{UUID: ownUser, Valid: true},
					UpdatedBy:     uuid.NullUUID{UUID: ownUser, Valid: true},
				})
				if err != nil {
					return fmt.Errorf("create file: %w", err)
				}
				if created.Version != 1 || created.TenantID != ownTenant {
					return fmt.Errorf("unexpected created file: %+v", created)
				}

				if _, err := q.GetFileByID(ctx, otherProbe); !errors.Is(err, pgx.ErrNoRows) {
					return fmt.Errorf("expected ErrNoRows on cross-tenant probe %s, got %v", otherProbe, err)
				}

				var newVer int64
				if err := tx.QueryRow(ctx, `
					UPDATE core.files
					SET filename = $2, updated_by = $3
					WHERE id = $1 AND version = 1 AND deleted_at IS NULL
					RETURNING version
				`, fileID, fmt.Sprintf("file-%d-v2.bin", workerIdx), ownUser).Scan(&newVer); err != nil {
					return fmt.Errorf("update file: %w", err)
				}
				if newVer != 2 {
					return fmt.Errorf("expected version 2, got %d", newVer)
				}
				return nil
			})

			results[slot] = workerRes{
				tenantID:      ownTenant,
				userID:        ownUser,
				principalType: principal,
				traceID:       traceID,
				fileID:        fileID,
				err:           err,
			}
		}(pos, idx)
	}

	wg.Wait()

	if stat := pool.Stat(); stat.AcquiredConns() != 0 {
		t.Fatalf("pool leak detected: AcquiredConns=%d", stat.AcquiredConns())
	}

	var sampleTraceA, sampleTraceB string
	for i, res := range results {
		if res.err != nil {
			t.Fatalf("worker %d failed: %v", i, res.err)
		}
		if res.tenantID == tenantA && sampleTraceA == "" {
			sampleTraceA = res.traceID
		}
		if res.tenantID == tenantB && sampleTraceB == "" {
			sampleTraceB = res.traceID
		}
	}

	// Tenant A context CANNOT read Tenant B's audit logs, while SystemTx reads all 100*2 audit rows.
	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "audit-iso-" + shortSlugToken(mustNewV7(t)),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		leaked, err := q.ListAuditLogsByTraceID(ctx, pgtype.Text{String: sampleTraceB, Valid: true})
		if err != nil {
			return err
		}
		if len(leaked) != 0 {
			return fmt.Errorf("CROSS-TENANT AUDIT LEAK: Tenant A read %d rows for Tenant B trace", len(leaked))
		}
		own, err := q.ListAuditLogsByTraceID(ctx, pgtype.Text{String: sampleTraceA, Valid: true})
		if err != nil {
			return err
		}
		if len(own) != 2 {
			return fmt.Errorf("expected 2 Tenant A audit rows for trace %s, got %d", sampleTraceA, len(own))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("audit isolation check failed: %v", err)
	}

	err = tm.WithinSystemTx(ctx, "audit-all-"+shortSlugToken(mustNewV7(t)), uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		for _, res := range results {
			logs, err := q.ListAuditLogsByTraceID(ctx, pgtype.Text{String: res.traceID, Valid: true})
			if err != nil {
				return fmt.Errorf("list audit logs for %s: %w", res.traceID, err)
			}
			if len(logs) != 2 {
				return fmt.Errorf("trace %s: expected 2 audit logs (INSERT+UPDATE), got %d", res.traceID, len(logs))
			}
			wantActions := []string{"INSERT", "UPDATE"}
			for i, l := range logs {
				if l.Action != wantActions[i] {
					return fmt.Errorf("trace %s log[%d]: action=%s, want %s", res.traceID, i, l.Action, wantActions[i])
				}
				if !l.TenantID.Valid || l.TenantID.UUID != res.tenantID {
					return fmt.Errorf("trace %s log[%d]: tenant_id mismatch", res.traceID, i)
				}
				if !l.UserID.Valid || l.UserID.UUID != res.userID {
					return fmt.Errorf("trace %s log[%d]: user_id mismatch", res.traceID, i)
				}
				if l.PrincipalType != string(res.principalType) {
					return fmt.Errorf("trace %s log[%d]: principal_type=%s want %s", res.traceID, i, l.PrincipalType, res.principalType)
				}
				if l.SchemaName != "core" || l.TableName != "files" {
					return fmt.Errorf("trace %s log[%d]: table=%s.%s", res.traceID, i, l.SchemaName, l.TableName)
				}
				if !l.RecordID.Valid || l.RecordID.UUID != res.fileID {
					return fmt.Errorf("trace %s log[%d]: record_id mismatch", res.traceID, i)
				}
				if l.ID.Version() != 7 {
					return fmt.Errorf("trace %s log[%d]: expected UUIDv7 audit id, got v%d", res.traceID, i, l.ID.Version())
				}
			}
			if logs[0].Seq >= logs[1].Seq {
				return fmt.Errorf("trace %s: expected monotonic seq ordering, got %d >= %d", res.traceID, logs[0].Seq, logs[1].Seq)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("system audit verification failed: %v", err)
	}
}

func TestMaxConns1GUCHygieneAcrossCommitRollbackAndPanic(t *testing.T) {
	pool := mustPool(t, 1)
	var logBuf bytes.Buffer
	tm := mustTxManager(t, pool, obs.NewLogger(&logBuf, slog.LevelInfo))
	ctx := context.Background()

	if err := tm.Ping(ctx); err != nil {
		t.Fatalf("tm.Ping: %v", err)
	}

	userA := seedUser(t, ctx, tm, "hygiene-a")
	tenantA, _ := seedTenantAndOrg(t, ctx, tm, userA.ID, "hyg")

	// Seed one file in Tenant A so GUC leakage would immediately surface rows on raw query.
	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "hyg-seed-" + shortSlugToken(tenantA),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateFile(ctx, db.CreateFileParams{
			ID:            mustNewV7(t),
			TenantID:      tenantA,
			StorageDriver: "local",
			ObjectKey:     "hyg/" + tenantA.String(),
			Filename:      "probe.txt",
			MimeType:      "text/plain",
			SizeBytes:     1,
			Sha256:        strings.Repeat("e", 64),
		})
		return err
	})
	if err != nil {
		t.Fatalf("seed hygiene file: %v", err)
	}

	assertClean := func(phase string, wantPID int32) int32 {
		t.Helper()
		var pid int32
		var gucTenant, gucUser, gucTrace, gucPrincipal pgtype.Text
		var visibleFiles int
		err := pool.QueryRow(ctx, `
			SELECT
				pg_backend_pid(),
				NULLIF(pg_catalog.current_setting('app.tenant_id', true), ''),
				NULLIF(pg_catalog.current_setting('app.user_id', true), ''),
				NULLIF(pg_catalog.current_setting('app.trace_id', true), ''),
				NULLIF(pg_catalog.current_setting('app.principal_type', true), ''),
				(SELECT count(*) FROM core.files)
		`).Scan(&pid, &gucTenant, &gucUser, &gucTrace, &gucPrincipal, &visibleFiles)
		if err != nil {
			t.Fatalf("%s: inspect clean connection: %v", phase, err)
		}
		if wantPID != 0 && pid != wantPID {
			t.Fatalf("%s: expected same pg_backend_pid %d, got %d", phase, wantPID, pid)
		}
		if gucTenant.Valid || gucUser.Valid || gucTrace.Valid || gucPrincipal.Valid {
			t.Fatalf("%s: GUC leaked onto pooled connection: tenant=%+v user=%+v trace=%+v principal=%+v",
				phase, gucTenant, gucUser, gucTrace, gucPrincipal)
		}
		if visibleFiles != 0 {
			t.Fatalf("%s: expected 0 visible core.files rows, got %d", phase, visibleFiles)
		}
		return pid
	}

	// 1. Commit path
	var commitPID int32
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "hyg-commit",
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&commitPID)
	})
	if err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	assertClean("after-commit", commitPID)

	// 2. Error rollback path (also after aborted SQL statement / 25P02 inside tx)
	var rollbackPID int32
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "hyg-err",
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&rollbackPID); err != nil {
			return err
		}
		_, sqlErr := tx.Exec(ctx, `SELECT 1/0`)
		return sqlErr
	})
	if err == nil {
		t.Fatal("expected division-by-zero error")
	}
	assertClean("after-error-rollback", commitPID)

	// 3. Cancelled context rollback path (WithoutCancel must still roll back cleanly)
	cancelCtx, cancel := context.WithCancel(ctx)
	var cancelPID int32
	sentinelErr := errors.New("aborted after cancel")
	err = tm.WithinTx(cancelCtx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "hyg-cancel",
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(cancelCtx, `SELECT pg_backend_pid()`).Scan(&cancelPID); err != nil {
			return err
		}
		cancel()
		return sentinelErr
	})
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("expected sentinelErr, got %v", err)
	}
	assertClean("after-cancelled-ctx-rollback", commitPID)

	// 4. Panic rollback path
	var panicPID int32
	func() {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic to propagate from WithinTx")
			}
		}()
		_ = tm.WithinTx(ctx, txmanager.TxContext{
			TenantID:      tenantA,
			UserID:        userA.ID,
			TraceID:       "hyg-panic",
			PrincipalType: txmanager.PrincipalUser,
		}, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&panicPID); err != nil {
				return err
			}
			panic("intentional tx panic")
		})
	}()
	if panicPID != commitPID {
		t.Fatalf("panicPID=%d != commitPID=%d", panicPID, commitPID)
	}
	assertClean("after-panic-rollback", commitPID)
}

func TestAuditTriggerSecretRedaction(t *testing.T) {
	pool := mustPool(t, 2)
	tm := mustTxManager(t, pool, obs.NewLogger(&bytes.Buffer{}, slog.LevelInfo))
	ctx := context.Background()

	// 1. core.users password_hash redaction on INSERT and UPDATE
	userID := mustNewV7(t)
	secretPasswordHash := "$argon2id$v=19$m=65536,t=3,p=2$SECRET_SALT$SECRET_PASSWORD_HASH_1"
	secretPasswordHash2 := "$argon2id$v=19$m=65536,t=3,p=2$SECRET_SALT$SECRET_PASSWORD_HASH_2"
	userTrace := "redact-usr-" + shortSlugToken(userID)

	err := tm.WithinSystemTx(ctx, userTrace, uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		u, err := q.CreateUser(ctx, db.CreateUserParams{
			ID:           userID,
			Email:        fmt.Sprintf("redact-%s@ygg.test", userID.String()),
			PasswordHash: secretPasswordHash,
			DisplayName:  "Redact User",
			Locale:       "en-US",
			Timezone:     "UTC",
			IsActive:     true,
		})
		if err != nil {
			return err
		}
		_, err = q.UpdateUserPasswordHash(ctx, db.UpdateUserPasswordHashParams{
			ID:           userID,
			PasswordHash: secretPasswordHash2,
			Version:      u.Version,
		})
		return err
	})
	if err != nil {
		t.Fatalf("create/update user for redaction check: %v", err)
	}

	// 2. core.api_keys key_hash redaction + verify core.audit_trigger_func redacts session token keys too.
	tenantID, _ := seedTenantAndOrg(t, ctx, tm, userID, "red")
	saID := mustNewV7(t)
	apiKeyID := mustNewV7(t)
	secretKeyHash := "sha256-super-secret-api-key-hash-" + apiKeyID.String()
	keyTrace := "redact-key-" + shortSlugToken(apiKeyID)

	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       keyTrace,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateServiceAccount(ctx, db.CreateServiceAccountParams{
			ID:        saID,
			TenantID:  tenantID,
			Name:      "sa-" + shortSlugToken(saID),
			Roles:     []string{"integration_sync"},
			IsActive:  true,
			CreatedBy: uuid.NullUUID{UUID: userID, Valid: true},
			UpdatedBy: uuid.NullUUID{UUID: userID, Valid: true},
		}); err != nil {
			return err
		}
		_, err := q.CreateAPIKey(ctx, db.CreateAPIKeyParams{
			ID:               apiKeyID,
			TenantID:         tenantID,
			ServiceAccountID: saID,
			Name:             "ci-key",
			KeyPrefix:        "ygg_test",
			KeyHash:          secretKeyHash,
			Scopes:           []string{"read"},
			CreatedBy:        uuid.NullUUID{UUID: userID, Valid: true},
		})
		return err
	})
	if err != nil {
		t.Fatalf("create service account / api key: %v", err)
	}

	err = tm.WithinSystemTx(ctx, "verify-redaction-"+shortSlugToken(userID), uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)

		userLogs, err := q.ListAuditLogsByRecordID(ctx, uuid.NullUUID{UUID: userID, Valid: true})
		if err != nil {
			return err
		}
		if len(userLogs) != 2 {
			return fmt.Errorf("expected 2 audit logs for core.users, got %d", len(userLogs))
		}
		for i, l := range userLogs {
			for _, raw := range [][]byte{l.OldData, l.NewData} {
				if len(raw) == 0 {
					continue
				}
				if strings.Contains(string(raw), "SECRET_PASSWORD_HASH") {
					return fmt.Errorf("user audit log[%d] leaked password_hash value: %s", i, string(raw))
				}
				var obj map[string]any
				if err := json.Unmarshal(raw, &obj); err != nil {
					return err
				}
				if _, exists := obj["password_hash"]; exists {
					return fmt.Errorf("user audit log[%d] retained password_hash key", i)
				}
			}
		}

		keyLogs, err := q.ListAuditLogsByRecordID(ctx, uuid.NullUUID{UUID: apiKeyID, Valid: true})
		if err != nil {
			return err
		}
		if len(keyLogs) != 1 {
			return fmt.Errorf("expected 1 audit log for core.api_keys, got %d", len(keyLogs))
		}
		if strings.Contains(string(keyLogs[0].NewData), secretKeyHash) {
			return fmt.Errorf("api_key audit log leaked key_hash value")
		}
		var keyObj map[string]any
		if err := json.Unmarshal(keyLogs[0].NewData, &keyObj); err != nil {
			return err
		}
		if _, exists := keyObj["key_hash"]; exists {
			return fmt.Errorf("api_key audit log retained key_hash key")
		}

		// Verify audit_trigger_func redaction list also covers session token columns.
		var fnDef string
		if err := tx.QueryRow(ctx, `SELECT pg_get_functiondef('core.audit_trigger_func()'::regprocedure)`).Scan(&fnDef); err != nil {
			return err
		}
		for _, col := range []string{"password_hash", "token_hash", "refresh_token_hash", "csrf_token_hash", "key_hash"} {
			if !strings.Contains(fnDef, col) {
				return fmt.Errorf("core.audit_trigger_func missing %q in redaction list", col)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("audit redaction verification failed: %v", err)
	}
}

func TestCompositeTenantFKAndOrgUnitsLtreeHierarchy(t *testing.T) {
	pool := mustPool(t, 2)
	logger := obs.NewLogger(&bytes.Buffer{}, slog.LevelInfo)
	tm := mustTxManager(t, pool, logger)
	ctx := context.Background()

	userA := seedUser(t, ctx, tm, "fk-a")
	userB := seedUser(t, ctx, tm, "fk-b")
	tenantA, _ := seedTenantAndOrg(t, ctx, tm, userA.ID, "fka")
	_, orgB := seedTenantAndOrg(t, ctx, tm, userB.ID, "fkb")

	// 1. Composite tenant-safe FK rejection: Tenant A membership referencing Tenant B org_unit MUST fail (23503).
	userCross := seedUser(t, ctx, tm, "fk-cross")
	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "fk-cross-" + shortSlugToken(tenantA),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:               mustNewV7(t),
			TenantID:         tenantA,
			UserID:           userCross.ID,
			DefaultOrgUnitID: uuid.NullUUID{UUID: orgB, Valid: true},
			Roles:            []string{"member"},
			Status:           "active",
		})
		return err
	})
	assertPgCode(t, err, "23503")
	cErr := errcontract.ToConnectError(obs.WithTraceID(ctx, "tr-fk-1"), err, logger)
	if cErr.Code() != connect.CodeFailedPrecondition {
		t.Fatalf("expected FailedPrecondition via errcontract, got %v", cErr.Code())
	}

	// 2. org_units ltree path maintenance, subtree propagation, and cycle rejection.
	var company, branch1, branch2, division, dept db.CoreOrgUnit
	tok := shortSlugToken(tenantA)
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "org-tree-" + tok,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		var err error
		company, err = q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID: mustNewV7(t), TenantID: tenantA, Kind: "company", Code: "HQ_" + tok, Name: "HQ",
		})
		if err != nil {
			return err
		}
		branch1, err = q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID: mustNewV7(t), TenantID: tenantA, ParentID: uuid.NullUUID{UUID: company.ID, Valid: true}, Kind: "branch", Code: "JKT", Name: "Jakarta",
		})
		if err != nil {
			return err
		}
		branch2, err = q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID: mustNewV7(t), TenantID: tenantA, ParentID: uuid.NullUUID{UUID: company.ID, Valid: true}, Kind: "branch", Code: "SBY", Name: "Surabaya",
		})
		if err != nil {
			return err
		}
		division, err = q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID: mustNewV7(t), TenantID: tenantA, ParentID: uuid.NullUUID{UUID: branch1.ID, Valid: true}, Kind: "division", Code: "ENG", Name: "Engineering",
		})
		if err != nil {
			return err
		}
		dept, err = q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID: mustNewV7(t), TenantID: tenantA, ParentID: uuid.NullUUID{UUID: division.ID, Valid: true}, Kind: "department", Code: "SEC", Name: "Security",
		})
		return err
	})
	if err != nil {
		t.Fatalf("create org_units hierarchy: %v", err)
	}

	wantPrefix := "hq_" + tok
	if company.Path != wantPrefix ||
		branch1.Path != wantPrefix+".jkt" ||
		division.Path != wantPrefix+".jkt.eng" ||
		dept.Path != wantPrefix+".jkt.eng.sec" {
		t.Fatalf("unexpected ltree paths: company=%q branch1=%q div=%q dept=%q",
			company.Path, branch1.Path, division.Path, dept.Path)
	}

	// Reparent division ENG from JKT to SBY and verify descendant SEC path propagates automatically.
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "org-move-" + tok,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		movedDiv, err := q.UpdateOrgUnitParent(ctx, db.UpdateOrgUnitParentParams{
			ID:        division.ID,
			Version:   division.Version,
			ParentID:  uuid.NullUUID{UUID: branch2.ID, Valid: true},
			UpdatedBy: uuid.NullUUID{UUID: userA.ID, Valid: true},
		})
		if err != nil {
			return err
		}
		if movedDiv.Path != wantPrefix+".sby.eng" {
			return fmt.Errorf("moved division path=%q, want %q", movedDiv.Path, wantPrefix+".sby.eng")
		}
		updatedDept, err := q.GetOrgUnitByID(ctx, dept.ID)
		if err != nil {
			return err
		}
		if updatedDept.Path != wantPrefix+".sby.eng.sec" {
			return fmt.Errorf("propagated dept path=%q, want %q", updatedDept.Path, wantPrefix+".sby.eng.sec")
		}
		return nil
	})
	if err != nil {
		t.Fatalf("org_unit subtree propagation failed: %v", err)
	}

	// Self-parent rejection (23514 check_violation)
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "org-self-" + tok,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		_, err := db.New(tx).UpdateOrgUnitParent(ctx, db.UpdateOrgUnitParentParams{
			ID:       branch1.ID,
			Version:  branch1.Version,
			ParentID: uuid.NullUUID{UUID: branch1.ID, Valid: true},
		})
		return err
	})
	assertPgCode(t, err, "23514")

	// Direct cycle rejection: moving company under its branch child while changing kind to department
	// bypasses kind_rank check and triggers the explicit cycle detector in org_units_maintain_path().
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA.ID,
		TraceID:       "org-cycle-" + tok,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE core.org_units SET parent_id = $2, kind = 'department' WHERE id = $1`, company.ID, branch1.ID)
		return err
	})
	assertPgCode(t, err, "23514")
	var pgCycle *pgconn.PgError
	if !errors.As(err, &pgCycle) || !strings.Contains(pgCycle.Message, "cycle detected") {
		t.Fatalf("expected explicit cycle detection error message, got: %v", err)
	}
}

func TestActorUserIDAuditPropagation(t *testing.T) {
	pool := mustPool(t, 2)
	tm := mustTxManager(t, pool, obs.NewLogger(&bytes.Buffer{}, slog.LevelInfo))
	ctx := context.Background()

	targetUserID := mustNewV7(t)
	adminUserID := mustNewV7(t)
	tok := shortSlugToken(targetUserID)

	if err := tm.WithinSystemTx(ctx, "actor-seed-"+tok, uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		for _, spec := range []struct {
			id    uuid.UUID
			email string
			name  string
		}{
			{targetUserID, fmt.Sprintf("target-%s@ygg.test", tok), "Target User"},
			{adminUserID, fmt.Sprintf("admin-%s@ygg.test", tok), "Admin Actor"},
		} {
			if _, err := q.CreateUser(ctx, db.CreateUserParams{
				ID:           spec.id,
				Email:        spec.email,
				PasswordHash: "$argon2id$v=19$m=65536,t=3,p=2$SALT$HASH",
				DisplayName:  spec.name,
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

	tenantID, orgUnitID := seedTenantAndOrg(t, ctx, tm, targetUserID, "act")
	impTrace := "imp-trace-" + tok

	var impGroupID uuid.UUID
	if err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        targetUserID,
		ActorUserID:   adminUserID,
		TraceID:       impTrace,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		impGroupID = mustNewV7(t)
		_, err := db.New(tx).CreateGroup(ctx, db.CreateGroupParams{
			ID:        impGroupID,
			TenantID:  tenantID,
			OrgUnitID: uuid.NullUUID{UUID: orgUnitID, Valid: true},
			Code:      "IMP_" + tok,
			Name:      "Impersonated Action Group",
			Roles:     []string{"viewer"},
			CreatedBy: uuid.NullUUID{UUID: targetUserID, Valid: true},
			UpdatedBy: uuid.NullUUID{UUID: targetUserID, Valid: true},
		})
		return err
	}); err != nil {
		t.Fatalf("impersonated group create: %v", err)
	}

	normalTrace := "norm-trace-" + tok
	var normGroupID uuid.UUID
	if err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        targetUserID,
		TraceID:       normalTrace,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		normGroupID = mustNewV7(t)
		_, err := db.New(tx).CreateGroup(ctx, db.CreateGroupParams{
			ID:        normGroupID,
			TenantID:  tenantID,
			OrgUnitID: uuid.NullUUID{UUID: orgUnitID, Valid: true},
			Code:      "NORM_" + tok,
			Name:      "Normal Action Group",
			Roles:     []string{"viewer"},
			CreatedBy: uuid.NullUUID{UUID: targetUserID, Valid: true},
			UpdatedBy: uuid.NullUUID{UUID: targetUserID, Valid: true},
		})
		return err
	}); err != nil {
		t.Fatalf("normal group create: %v", err)
	}

	if err := tm.WithinSystemTx(ctx, "verify-actor-"+tok, uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		impLogs, err := q.ListAuditLogsByRecordID(ctx, uuid.NullUUID{UUID: impGroupID, Valid: true})
		if err != nil {
			return err
		}
		if len(impLogs) != 1 {
			return fmt.Errorf("expected 1 impersonated audit log, got %d", len(impLogs))
		}
		if !impLogs[0].UserID.Valid || impLogs[0].UserID.UUID != targetUserID {
			return fmt.Errorf("expected user_id=%s, got %+v", targetUserID, impLogs[0].UserID)
		}
		if !impLogs[0].ActorUserID.Valid || impLogs[0].ActorUserID.UUID != adminUserID {
			return fmt.Errorf("expected actor_user_id=%s, got %+v", adminUserID, impLogs[0].ActorUserID)
		}

		normLogs, err := q.ListAuditLogsByRecordID(ctx, uuid.NullUUID{UUID: normGroupID, Valid: true})
		if err != nil {
			return err
		}
		if len(normLogs) != 1 {
			return fmt.Errorf("expected 1 normal audit log, got %d", len(normLogs))
		}
		if normLogs[0].ActorUserID.Valid {
			return fmt.Errorf("expected NULL actor_user_id for normal action, got %+v", normLogs[0].ActorUserID)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify actor_user_id audit logs: %v", err)
	}
}
