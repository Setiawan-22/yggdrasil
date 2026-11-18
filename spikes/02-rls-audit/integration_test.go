package rlsaudit_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"yggdrasil/spikes/02-rls-audit/db"
	"yggdrasil/spikes/02-rls-audit/txmanager"
)

const defaultAppDSN = "postgres://ygg_app:ygg_app_dev_password@localhost:5432/ygg_spike02?sslmode=disable"

func appDSN() string {
	if dsn := os.Getenv("SPIKE02_APP_DSN"); dsn != "" {
		return dsn
	}
	return defaultAppDSN
}

func mustPool(t *testing.T, maxConns int32) *pgxpool.Pool {
	t.Helper()
	cfg, err := pgxpool.ParseConfig(appDSN())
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

func mustNewV7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func mustTxManager(t *testing.T, pool *pgxpool.Pool) *txmanager.TxManager {
	t.Helper()
	tm, err := txmanager.New(pool)
	if err != nil {
		t.Fatalf("txmanager.New: %v", err)
	}
	return tm
}

func seedUser(t *testing.T, ctx context.Context, tm *txmanager.TxManager, label string) uuid.UUID {
	t.Helper()
	userID := mustNewV7(t)
	err := tm.WithinSystemTx(ctx, "seed-user-"+userID.String(), uuid.Nil, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateUser(ctx, db.CreateUserParams{
			ID:          userID,
			Email:       fmt.Sprintf("%s-%s@ygg.test", label, userID.String()),
			DisplayName: label,
		})
		return err
	})
	if err != nil {
		t.Fatalf("seed user %s: %v", label, err)
	}
	return userID
}

func assertPgCode(t *testing.T, err error, wantCode string) {
	t.Helper()
	if err == nil {
		t.Fatalf("expected SQLSTATE %s, got nil", wantCode)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("expected *pgconn.PgError with code %s, got %T: %v", wantCode, err, err)
	}
	if pgErr.Code != wantCode {
		t.Fatalf("expected SQLSTATE %s, got %s (%s)", wantCode, pgErr.Code, pgErr.Message)
	}
}

func TestRoleAndRLSCatalog(t *testing.T) {
	pool := mustPool(t, 2)
	ctx := context.Background()

	var currentUser string
	var rolSuper, rolBypassRLS bool
	err := pool.QueryRow(ctx, `
		SELECT current_user, r.rolsuper, r.rolbypassrls
		FROM pg_roles r
		WHERE r.rolname = current_user
	`).Scan(&currentUser, &rolSuper, &rolBypassRLS)
	if err != nil {
		t.Fatalf("query role metadata: %v", err)
	}
	if currentUser != "ygg_app" {
		t.Fatalf("expected current_user=ygg_app, got %q", currentUser)
	}
	if rolSuper || rolBypassRLS {
		t.Fatalf("ygg_app must have rolsuper=false and rolbypassrls=false; got super=%v bypassrls=%v", rolSuper, rolBypassRLS)
	}

	type rlsFlags struct {
		rls   bool
		force bool
	}
	checkTable := func(schema, table string, wantRLS, wantForce bool) {
		t.Helper()
		var got rlsFlags
		err := pool.QueryRow(ctx, `
			SELECT c.relrowsecurity, c.relforcerowsecurity
			FROM pg_class c
			JOIN pg_namespace n ON n.oid = c.relnamespace
			WHERE n.nspname = $1 AND c.relname = $2
		`, schema, table).Scan(&got.rls, &got.force)
		if err != nil {
			t.Fatalf("query pg_class for %s.%s: %v", schema, table, err)
		}
		if got.rls != wantRLS || got.force != wantForce {
			t.Fatalf("%s.%s RLS flags: got (rls=%v, force=%v), want (rls=%v, force=%v)",
				schema, table, got.rls, got.force, wantRLS, wantForce)
		}
	}

	checkTable("app_demo", "tickets", true, true)
	checkTable("core", "tenant_memberships", true, true)
	checkTable("core", "audit_logs", true, true)
	checkTable("core", "users", false, false)

	var hasTemp bool
	if err := pool.QueryRow(ctx, `SELECT has_database_privilege('ygg_app', current_database(), 'TEMP')`).Scan(&hasTemp); err != nil {
		t.Fatalf("query TEMP privilege: %v", err)
	}
	if hasTemp {
		t.Fatal("ygg_app must not have TEMP privilege on database")
	}
}

func TestUnsetAndEmptyTenantIDFailClosed(t *testing.T) {
	pool := mustPool(t, 2)
	tm := mustTxManager(t, pool)
	ctx := context.Background()

	tenantA := mustNewV7(t)
	userA := seedUser(t, ctx, tm, "failclosed-a")

	var ticketID uuid.UUID
	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA,
		TraceID:       "seed-failclosed-" + mustNewV7(t).String(),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		tkt, err := db.New(tx).CreateTicket(ctx, db.CreateTicketParams{
			ID:        mustNewV7(t),
			TenantID:  tenantA,
			Title:     "Tenant A Secret Ticket",
			Status:    "open",
			CreatedBy: userA,
		})
		if err != nil {
			return err
		}
		ticketID = tkt.ID
		return nil
	})
	if err != nil {
		t.Fatalf("seed ticket: %v", err)
	}

	// 1. Raw connection bypassing TxManager (app.tenant_id unset).
	rows, err := db.New(pool).ListActiveTickets(ctx)
	if err != nil {
		t.Fatalf("raw SELECT without app.tenant_id failed unexpectedly: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("expected 0 rows on raw SELECT without app.tenant_id, got %d", len(rows))
	}

	tag, err := pool.Exec(ctx, `UPDATE app_demo.tickets SET title = 'hijacked' WHERE id = $1`, ticketID)
	if err != nil {
		t.Fatalf("raw UPDATE without app.tenant_id failed unexpectedly: %v", err)
	}
	if tag.RowsAffected() != 0 {
		t.Fatalf("expected 0 rows affected on raw UPDATE without app.tenant_id, got %d", tag.RowsAffected())
	}

	deleted, err := db.New(pool).HardDeleteTicket(ctx, ticketID)
	if err != nil {
		t.Fatalf("raw DELETE without app.tenant_id failed unexpectedly: %v", err)
	}
	if deleted != 0 {
		t.Fatalf("expected 0 rows deleted on raw DELETE without app.tenant_id, got %d", deleted)
	}

	_, err = db.New(pool).CreateTicket(ctx, db.CreateTicketParams{
		ID:        mustNewV7(t),
		TenantID:  tenantA,
		Title:     "Unauthorized Insert",
		Status:    "open",
		CreatedBy: userA,
	})
	assertPgCode(t, err, "42501")

	// 2. WithinSystemTx sets app.tenant_id = '' : core.users is readable, RLS tables fail closed.
	err = tm.WithinSystemTx(ctx, "sys-check-read-"+mustNewV7(t).String(), userA, func(tx pgx.Tx) error {
		q := db.New(tx)
		u, err := q.GetUserByID(ctx, userA)
		if err != nil {
			return fmt.Errorf("read core.users in system tx: %w", err)
		}
		if u.ID != userA {
			return fmt.Errorf("unexpected user id %s", u.ID)
		}

		sysTickets, err := q.ListActiveTickets(ctx)
		if err != nil {
			return fmt.Errorf("select tickets in system tx: %w", err)
		}
		if len(sysTickets) != 0 {
			return fmt.Errorf("expected 0 tickets in system tx, got %d", len(sysTickets))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithinSystemTx read verification failed: %v", err)
	}

	err = tm.WithinSystemTx(ctx, "sys-check-write-"+mustNewV7(t).String(), userA, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateTicket(ctx, db.CreateTicketParams{
			ID:        mustNewV7(t),
			TenantID:  tenantA,
			Title:     "Should Fail In System Tx",
			Status:    "open",
			CreatedBy: userA,
		})
		return err
	})
	assertPgCode(t, err, "42501")
}

func TestCrossTenantSpoofRejection(t *testing.T) {
	pool := mustPool(t, 4)
	tm := mustTxManager(t, pool)
	ctx := context.Background()

	tenantA := mustNewV7(t)
	tenantB := mustNewV7(t)
	userA := seedUser(t, ctx, tm, "spoof-a")
	userB := seedUser(t, ctx, tm, "spoof-b")

	var ticketB uuid.UUID
	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantB,
		UserID:        userB,
		TraceID:       "seed-b-" + mustNewV7(t).String(),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		if _, err := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:       mustNewV7(t),
			TenantID: tenantB,
			UserID:   userB,
			Role:     "admin",
		}); err != nil {
			return err
		}
		tkt, err := q.CreateTicket(ctx, db.CreateTicketParams{
			ID:        mustNewV7(t),
			TenantID:  tenantB,
			Title:     "Tenant B Confidential",
			Status:    "open",
			CreatedBy: userB,
		})
		if err != nil {
			return err
		}
		ticketB = tkt.ID
		return nil
	})
	if err != nil {
		t.Fatalf("seed Tenant B data: %v", err)
	}

	// Under Tenant A context, test all cross-tenant spoof/read/mutation paths.
	tcA := txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA,
		TraceID:       "spoof-a-" + mustNewV7(t).String(),
		PrincipalType: txmanager.PrincipalUser,
	}

	// Spoof INSERT on app_demo.tickets for Tenant B.
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateTicket(ctx, db.CreateTicketParams{
			ID:        mustNewV7(t),
			TenantID:  tenantB,
			Title:     "Spoofed Ticket",
			Status:    "open",
			CreatedBy: userA,
		})
		return err
	})
	assertPgCode(t, err, "42501")

	// Spoof INSERT on core.tenant_memberships for Tenant B.
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:       mustNewV7(t),
			TenantID: tenantB,
			UserID:   userA,
			Role:     "owner",
		})
		return err
	})
	assertPgCode(t, err, "42501")

	// Read/Update/SoftDelete/HardDelete Tenant B's ID from Tenant A context -> 0 rows / ErrNoRows.
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		q := db.New(tx)

		if _, err := q.GetTicketByID(ctx, ticketB); !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("expected ErrNoRows on GetTicketByID(ticketB), got %v", err)
		}
		if _, err := q.UpdateTicket(ctx, db.UpdateTicketParams{
			ID:      ticketB,
			Version: 1,
			Title:   "Cross-tenant overwrite",
			Status:  "closed",
		}); !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("expected ErrNoRows on UpdateTicket(ticketB), got %v", err)
		}
		if _, err := q.SoftDeleteTicket(ctx, db.SoftDeleteTicketParams{
			ID:      ticketB,
			Version: 1,
		}); !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("expected ErrNoRows on SoftDeleteTicket(ticketB), got %v", err)
		}
		rows, err := q.HardDeleteTicket(ctx, ticketB)
		if err != nil {
			return err
		}
		if rows != 0 {
			return fmt.Errorf("expected 0 deleted rows for ticketB, got %d", rows)
		}

		memberships, err := q.ListTenantMemberships(ctx)
		if err != nil {
			return err
		}
		for _, m := range memberships {
			if m.TenantID != tenantA {
				return fmt.Errorf("leaked membership for tenant %s", m.TenantID)
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("Tenant A isolation check failed: %v", err)
	}

	// Attempt to mutate an owned Tenant A ticket's tenant_id to Tenant B -> 42501.
	var ticketA uuid.UUID
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		tkt, err := db.New(tx).CreateTicket(ctx, db.CreateTicketParams{
			ID:        mustNewV7(t),
			TenantID:  tenantA,
			Title:     "Tenant A Owned",
			Status:    "open",
			CreatedBy: userA,
		})
		if err != nil {
			return err
		}
		ticketA = tkt.ID
		return nil
	})
	if err != nil {
		t.Fatalf("create Tenant A ticket: %v", err)
	}

	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE app_demo.tickets SET tenant_id = $1 WHERE id = $2`, tenantB, ticketA)
		return err
	})
	assertPgCode(t, err, "42501")

	// Direct SQL SET LOCAL proof bypassing TxManager still isolates Tenant A from Tenant B.
	rawTx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin raw tx: %v", err)
	}
	defer func() { _ = rawTx.Rollback(ctx) }()

	if _, err := rawTx.Exec(ctx, `SELECT set_config('app.tenant_id', $1, true)`, tenantA.String()); err != nil {
		t.Fatalf("set_config raw tx: %v", err)
	}
	var count int
	if err := rawTx.QueryRow(ctx, `SELECT count(*) FROM app_demo.tickets WHERE id = $1`, ticketB).Scan(&count); err != nil {
		t.Fatalf("query ticketB in raw SET LOCAL tx: %v", err)
	}
	if count != 0 {
		t.Fatalf("expected 0 rows for ticketB in direct SQL SET LOCAL tx, got %d", count)
	}
}

func TestConcurrent100GoroutinesIsolationAndAudit(t *testing.T) {
	pool := mustPool(t, 5)
	tm := mustTxManager(t, pool)
	ctx := context.Background()

	tenantA := mustNewV7(t)
	tenantB := mustNewV7(t)
	userA := seedUser(t, ctx, tm, "conc-a")
	userB := seedUser(t, ctx, tm, "conc-b")

	// Seed one probe ticket per tenant so cross-tenant queries actively attempt hitting the other's ID.
	seedProbe := func(tenantID, userID uuid.UUID, title string) uuid.UUID {
		var id uuid.UUID
		err := tm.WithinTx(ctx, txmanager.TxContext{
			TenantID:      tenantID,
			UserID:        userID,
			TraceID:       "probe-" + mustNewV7(t).String(),
			PrincipalType: txmanager.PrincipalUser,
		}, func(tx pgx.Tx) error {
			tkt, err := db.New(tx).CreateTicket(ctx, db.CreateTicketParams{
				ID:        mustNewV7(t),
				TenantID:  tenantID,
				Title:     title,
				Status:    "open",
				CreatedBy: userID,
			})
			if err != nil {
				return err
			}
			id = tkt.ID
			return nil
		})
		if err != nil {
			t.Fatalf("seed probe %s: %v", title, err)
		}
		return id
	}

	probeA := seedProbe(tenantA, userA, "Probe Tenant A")
	probeB := seedProbe(tenantB, userB, "Probe Tenant B")

	const workers = 100
	type workerResult struct {
		tenantID      uuid.UUID
		userID        uuid.UUID
		principalType txmanager.PrincipalType
		traceID       string
		ticketID      uuid.UUID
		hardDeleted   bool
		err           error
	}

	// Build 50 Tenant A + 50 Tenant B tasks and shuffle order to maximize connection interleaving.
	indices := make([]int, workers)
	for i := range indices {
		indices[i] = i
	}
	rand.Shuffle(len(indices), func(i, j int) {
		indices[i], indices[j] = indices[j], indices[i]
	})

	results := make([]workerResult, workers)
	var wg sync.WaitGroup
	wg.Add(workers)

	for pos, taskIdx := range indices {
		go func(slot, idx int) {
			defer wg.Done()

			isTenantA := idx%2 == 0
			ownTenant, otherProbe, ownUser := tenantA, probeB, userA
			principal := txmanager.PrincipalUser
			if !isTenantA {
				ownTenant, otherProbe, ownUser = tenantB, probeA, userB
				principal = txmanager.PrincipalServiceAccount
			}

			traceID := fmt.Sprintf("conc-%03d-%s", idx, uuid.NewString())
			ticketID, err := uuid.NewV7()
			if err != nil {
				results[slot] = workerResult{err: err}
				return
			}
			hardDelete := idx%3 == 0

			// Random jitter to churn connections across tenants on the 5-conn pool.
			time.Sleep(time.Duration(rand.IntN(10)) * time.Millisecond)

			err = tm.WithinTx(ctx, txmanager.TxContext{
				TenantID:      ownTenant,
				UserID:        ownUser,
				TraceID:       traceID,
				PrincipalType: principal,
			}, func(tx pgx.Tx) error {
				q := db.New(tx)

				created, err := q.CreateTicket(ctx, db.CreateTicketParams{
					ID:        ticketID,
					TenantID:  ownTenant,
					Title:     fmt.Sprintf("Worker %d", idx),
					Status:    "open",
					CreatedBy: ownUser,
				})
				if err != nil {
					return fmt.Errorf("create: %w", err)
				}
				if created.TenantID != ownTenant || created.Version != 1 {
					return fmt.Errorf("unexpected created ticket: %+v", created)
				}

				list, err := q.ListActiveTickets(ctx)
				if err != nil {
					return fmt.Errorf("list: %w", err)
				}
				for _, item := range list {
					if item.TenantID != ownTenant {
						return fmt.Errorf("CROSS-TENANT LEAK: got %s in %s tx", item.TenantID, ownTenant)
					}
				}

				if _, err := q.GetTicketByID(ctx, otherProbe); !errors.Is(err, pgx.ErrNoRows) {
					return fmt.Errorf("expected ErrNoRows on otherProbe, got %v", err)
				}

				updated, err := q.UpdateTicket(ctx, db.UpdateTicketParams{
					ID:      ticketID,
					Version: 1,
					Title:   fmt.Sprintf("Worker %d Updated", idx),
					Status:  "in_progress",
				})
				if err != nil {
					return fmt.Errorf("update: %w", err)
				}
				if updated.Version != 2 {
					return fmt.Errorf("expected version 2, got %d", updated.Version)
				}

				if hardDelete {
					n, err := q.HardDeleteTicket(ctx, ticketID)
					if err != nil {
						return fmt.Errorf("hard delete: %w", err)
					}
					if n != 1 {
						return fmt.Errorf("expected 1 hard-deleted row, got %d", n)
					}
				} else {
					sd, err := q.SoftDeleteTicket(ctx, db.SoftDeleteTicketParams{
						ID:      ticketID,
						Version: 2,
					})
					if err != nil {
						return fmt.Errorf("soft delete: %w", err)
					}
					if sd.Version != 3 || !sd.DeletedAt.Valid {
						return fmt.Errorf("invalid soft delete result: %+v", sd)
					}
				}
				return nil
			})

			results[slot] = workerResult{
				tenantID:      ownTenant,
				userID:        ownUser,
				principalType: principal,
				traceID:       traceID,
				ticketID:      ticketID,
				hardDeleted:   hardDelete,
				err:           err,
			}
		}(pos, taskIdx)
	}

	wg.Wait()

	if stat := pool.Stat(); stat.AcquiredConns() != 0 {
		t.Fatalf("pool leak detected: AcquiredConns=%d", stat.AcquiredConns())
	}

	for i, res := range results {
		if res.err != nil {
			t.Fatalf("goroutine slot %d failed: %v", i, res.err)
		}
	}

	// Verify 100% audit log coverage (300 rows across 100 goroutines) via WithinSystemTx.
	err := tm.WithinSystemTx(ctx, "audit-verify-"+mustNewV7(t).String(), uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		for _, res := range results {
			logs, err := q.ListAuditLogsByTraceID(ctx, pgtype.Text{String: res.traceID, Valid: true})
			if err != nil {
				return fmt.Errorf("list audit logs for trace %s: %w", res.traceID, err)
			}
			if len(logs) != 3 {
				return fmt.Errorf("trace %s: expected 3 audit logs, got %d", res.traceID, len(logs))
			}

			wantOps := []string{"INSERT", "UPDATE", "UPDATE"}
			if res.hardDeleted {
				wantOps[2] = "DELETE"
			}

			for i, l := range logs {
				if l.Operation != wantOps[i] {
					return fmt.Errorf("trace %s log[%d]: got op %s, want %s", res.traceID, i, l.Operation, wantOps[i])
				}
				if !l.TenantID.Valid || l.TenantID.UUID != res.tenantID {
					return fmt.Errorf("trace %s log[%d]: tenant_id mismatch %+v vs %s", res.traceID, i, l.TenantID, res.tenantID)
				}
				if !l.UserID.Valid || l.UserID.UUID != res.userID {
					return fmt.Errorf("trace %s log[%d]: user_id mismatch %+v vs %s", res.traceID, i, l.UserID, res.userID)
				}
				if !l.PrincipalType.Valid || l.PrincipalType.String != string(res.principalType) {
					return fmt.Errorf("trace %s log[%d]: principal_type mismatch %+v vs %s", res.traceID, i, l.PrincipalType, res.principalType)
				}
				if !l.RecordID.Valid || l.RecordID.UUID != res.ticketID {
					return fmt.Errorf("trace %s log[%d]: record_id mismatch %+v vs %s", res.traceID, i, l.RecordID, res.ticketID)
				}
				if l.TableName != "app_demo.tickets" {
					return fmt.Errorf("trace %s log[%d]: table_name=%q", res.traceID, i, l.TableName)
				}
				if l.ID.Version() != 7 {
					return fmt.Errorf("trace %s log[%d]: audit id %s is not UUIDv7 (version=%d)", res.traceID, i, l.ID, l.ID.Version())
				}

				switch l.Operation {
				case "INSERT":
					if len(l.OldData) != 0 || len(l.NewData) == 0 {
						return fmt.Errorf("INSERT log[%d] invalid old/new data", i)
					}
				case "UPDATE":
					if len(l.OldData) == 0 || len(l.NewData) == 0 {
						return fmt.Errorf("UPDATE log[%d] missing old/new data", i)
					}
					var oldObj, newObj map[string]any
					if err := json.Unmarshal(l.OldData, &oldObj); err != nil {
						return fmt.Errorf("unmarshal old_data: %w", err)
					}
					if err := json.Unmarshal(l.NewData, &newObj); err != nil {
						return fmt.Errorf("unmarshal new_data: %w", err)
					}
					if oldObj["version"] == newObj["version"] {
						return fmt.Errorf("UPDATE log[%d] expected version increment, old=%v new=%v", i, oldObj["version"], newObj["version"])
					}
				case "DELETE":
					if len(l.OldData) == 0 || len(l.NewData) != 0 {
						return fmt.Errorf("DELETE log[%d] invalid old/new data", i)
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("audit verification failed: %v", err)
	}
}

func TestGUCHygieneAcrossCommitRollbackAndPanic(t *testing.T) {
	pool := mustPool(t, 1)
	tm := mustTxManager(t, pool)
	ctx := context.Background()

	tenantA := mustNewV7(t)
	userA := seedUser(t, ctx, tm, "guc-hygiene")

	// Seed one ticket so raw SELECT after GUC cleanup has data in table to potentially leak.
	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA,
		TraceID:       "seed-hygiene-" + mustNewV7(t).String(),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		_, err := db.New(tx).CreateTicket(ctx, db.CreateTicketParams{
			ID:        mustNewV7(t),
			TenantID:  tenantA,
			Title:     "Hygiene Probe",
			Status:    "open",
			CreatedBy: userA,
		})
		return err
	})
	if err != nil {
		t.Fatalf("seed hygiene ticket: %v", err)
	}

	assertCleanConnection := func(phase string, expectedPID int32) int32 {
		t.Helper()
		var pid int32
		var gucTenant, gucUser, gucTrace, gucPrincipal pgtype.Text
		var visibleTickets int
		err := pool.QueryRow(ctx, `
			SELECT
				pg_backend_pid(),
				NULLIF(pg_catalog.current_setting('app.tenant_id', true), ''),
				NULLIF(pg_catalog.current_setting('app.user_id', true), ''),
				NULLIF(pg_catalog.current_setting('app.trace_id', true), ''),
				NULLIF(pg_catalog.current_setting('app.principal_type', true), ''),
				(SELECT count(*) FROM app_demo.tickets)
		`).Scan(&pid, &gucTenant, &gucUser, &gucTrace, &gucPrincipal, &visibleTickets)
		if err != nil {
			t.Fatalf("%s: inspect clean connection: %v", phase, err)
		}
		if expectedPID != 0 && pid != expectedPID {
			t.Fatalf("%s: expected same pg_backend_pid %d, got %d", phase, expectedPID, pid)
		}
		if gucTenant.Valid || gucUser.Valid || gucTrace.Valid || gucPrincipal.Valid {
			t.Fatalf("%s: GUC leaked onto pooled connection: tenant=%+v user=%+v trace=%+v principal=%+v",
				phase, gucTenant, gucUser, gucTrace, gucPrincipal)
		}
		if visibleTickets != 0 {
			t.Fatalf("%s: expected 0 visible tickets after tx end, got %d", phase, visibleTickets)
		}
		return pid
	}

	// 1. Commit path.
	var commitPID int32
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA,
		TraceID:       "hygiene-commit-" + mustNewV7(t).String(),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&commitPID)
	})
	if err != nil {
		t.Fatalf("commit tx: %v", err)
	}
	assertCleanConnection("after-commit", commitPID)

	// 2. Error Rollback path.
	sentinelErr := errors.New("intentional rollback error")
	var rollbackPID int32
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA,
		TraceID:       "hygiene-rollback-" + mustNewV7(t).String(),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&rollbackPID); err != nil {
			return err
		}
		return sentinelErr
	})
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("expected sentinelErr, got %v", err)
	}
	if rollbackPID != commitPID {
		t.Fatalf("expected same backend PID %d on rollback tx, got %d", commitPID, rollbackPID)
	}
	assertCleanConnection("after-error-rollback", commitPID)

	// 3. Panic Rollback path.
	var panicPID int32
	func() {
		defer func() {
			r := recover()
			if r == nil {
				t.Fatal("expected panic to propagate from WithinTx")
			}
		}()
		_ = tm.WithinTx(ctx, txmanager.TxContext{
			TenantID:      tenantA,
			UserID:        userA,
			TraceID:       "hygiene-panic-" + mustNewV7(t).String(),
			PrincipalType: txmanager.PrincipalUser,
		}, func(tx pgx.Tx) error {
			if err := tx.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&panicPID); err != nil {
				return err
			}
			panic("boom inside tx")
		})
	}()
	if panicPID != commitPID {
		t.Fatalf("expected same backend PID %d on panic tx, got %d", commitPID, panicPID)
	}
	assertCleanConnection("after-panic-rollback", commitPID)
}

func TestAuditTamperResistanceOptimisticLockAndUUIDv7(t *testing.T) {
	pool := mustPool(t, 2)
	tm := mustTxManager(t, pool)
	ctx := context.Background()

	tenantA := mustNewV7(t)
	userA := seedUser(t, ctx, tm, "tamper-optlock")

	// 1. Tamper resistance: ygg_app has SELECT-only on core.audit_logs.
	tamperQueries := []string{
		`INSERT INTO core.audit_logs (table_name, operation) VALUES ('app_demo.tickets', 'INSERT')`,
		`UPDATE core.audit_logs SET operation = 'TAMPERED'`,
		`DELETE FROM core.audit_logs`,
		`TRUNCATE TABLE core.audit_logs`,
	}
	for _, stmt := range tamperQueries {
		_, err := pool.Exec(ctx, stmt)
		assertPgCode(t, err, "42501")
	}

	// 2. Optimistic lock conflict: stale version returns pgx.ErrNoRows and creates 0 audit rows.
	var ticketID uuid.UUID
	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA,
		TraceID:       "optlock-create-" + mustNewV7(t).String(),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		tkt, err := db.New(tx).CreateTicket(ctx, db.CreateTicketParams{
			ID:        mustNewV7(t),
			TenantID:  tenantA,
			Title:     "Optimistic Lock Ticket",
			Status:    "open",
			CreatedBy: userA,
		})
		if err != nil {
			return err
		}
		ticketID = tkt.ID
		return nil
	})
	if err != nil {
		t.Fatalf("create ticket for optimistic lock: %v", err)
	}

	staleTraceID := "optlock-stale-" + mustNewV7(t).String()
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA,
		TraceID:       staleTraceID,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		_, err := db.New(tx).UpdateTicket(ctx, db.UpdateTicketParams{
			ID:      ticketID,
			Version: 99,
			Title:   "Should Conflict",
			Status:  "closed",
		})
		return err
	})
	if !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("expected pgx.ErrNoRows on stale version update, got %v", err)
	}

	err = tm.WithinSystemTx(ctx, "optlock-audit-check-"+mustNewV7(t).String(), uuid.Nil, func(tx pgx.Tx) error {
		logs, err := db.New(tx).ListAuditLogsByTraceID(ctx, pgtype.Text{String: staleTraceID, Valid: true})
		if err != nil {
			return err
		}
		if len(logs) != 0 {
			return fmt.Errorf("expected 0 audit rows for stale version conflict, got %d", len(logs))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("verify 0 audit rows on stale update: %v", err)
	}

	// 3. Validate core.uuidv7() SQL function produces RFC 9562 version 7 UUIDs.
	var prev uuid.UUID
	for i := 0; i < 5; i++ {
		var generated uuid.UUID
		if err := pool.QueryRow(ctx, `SELECT core.uuidv7()`).Scan(&generated); err != nil {
			t.Fatalf("select core.uuidv7(): %v", err)
		}
		if generated.Version() != 7 {
			t.Fatalf("core.uuidv7() version=%d, want 7 (uuid=%s)", generated.Version(), generated)
		}
		if generated.Variant() != uuid.RFC4122 {
			t.Fatalf("core.uuidv7() variant=%v, want RFC4122 (uuid=%s)", generated.Variant(), generated)
		}
		if i > 0 && generated == prev {
			t.Fatalf("core.uuidv7() produced duplicate UUID %s", generated)
		}
		prev = generated
	}

	// 4. Validate TxManager input validation rejects missing context fields before DB calls.
	badInputs := []txmanager.TxContext{
		{TenantID: uuid.Nil, UserID: userA, TraceID: "t", PrincipalType: txmanager.PrincipalUser},
		{TenantID: tenantA, UserID: uuid.Nil, TraceID: "t", PrincipalType: txmanager.PrincipalUser},
		{TenantID: tenantA, UserID: userA, TraceID: "", PrincipalType: txmanager.PrincipalUser},
		{TenantID: tenantA, UserID: userA, TraceID: "t", PrincipalType: txmanager.PrincipalType("Anonymous")},
	}
	for i, tc := range badInputs {
		if err := tm.WithinTx(ctx, tc, func(tx pgx.Tx) error { return nil }); err == nil {
			t.Fatalf("badInput[%d] unexpectedly succeeded", i)
		}
	}
}

func TestAuditLogsRLSIsolation(t *testing.T) {
	pool := mustPool(t, 4)
	tm := mustTxManager(t, pool)
	ctx := context.Background()

	tenantA := mustNewV7(t)
	tenantB := mustNewV7(t)
	userA := seedUser(t, ctx, tm, "audit-rls-a")
	userB := seedUser(t, ctx, tm, "audit-rls-b")

	traceA := "audit-iso-a-" + mustNewV7(t).String()
	traceB := "audit-iso-b-" + mustNewV7(t).String()

	var ticketA, ticketB uuid.UUID
	err := tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA,
		TraceID:       traceA,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		tkt, err := db.New(tx).CreateTicket(ctx, db.CreateTicketParams{
			ID:        mustNewV7(t),
			TenantID:  tenantA,
			Title:     "Tenant A Secret Audit Payload",
			Status:    "open",
			CreatedBy: userA,
		})
		if err != nil {
			return err
		}
		ticketA = tkt.ID
		return nil
	})
	if err != nil {
		t.Fatalf("seed Tenant A ticket: %v", err)
	}

	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantB,
		UserID:        userB,
		TraceID:       traceB,
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		tkt, err := db.New(tx).CreateTicket(ctx, db.CreateTicketParams{
			ID:        mustNewV7(t),
			TenantID:  tenantB,
			Title:     "Tenant B Top Secret Audit Payload",
			Status:    "open",
			CreatedBy: userB,
		})
		if err != nil {
			return err
		}
		ticketB = tkt.ID
		return nil
	})
	if err != nil {
		t.Fatalf("seed Tenant B ticket: %v", err)
	}

	// 1. WithinTx(TenantA) CANNOT read Tenant B's audit logs, but CAN read its own.
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA,
		TraceID:       "audit-read-a-" + mustNewV7(t).String(),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)

		bByRecord, err := q.ListAuditLogsByRecordID(ctx, uuid.NullUUID{UUID: ticketB, Valid: true})
		if err != nil {
			return fmt.Errorf("ListAuditLogsByRecordID(ticketB): %w", err)
		}
		if len(bByRecord) != 0 {
			return fmt.Errorf("CROSS-TENANT AUDIT LEAK by record_id: got %d rows", len(bByRecord))
		}

		bByTrace, err := q.ListAuditLogsByTraceID(ctx, pgtype.Text{String: traceB, Valid: true})
		if err != nil {
			return fmt.Errorf("ListAuditLogsByTraceID(traceB): %w", err)
		}
		if len(bByTrace) != 0 {
			return fmt.Errorf("CROSS-TENANT AUDIT LEAK by trace_id: got %d rows", len(bByTrace))
		}

		var leakedTitle string
		rawErr := tx.QueryRow(ctx, `SELECT new_data->>'title' FROM core.audit_logs WHERE record_id = $1`, ticketB).Scan(&leakedTitle)
		if !errors.Is(rawErr, pgx.ErrNoRows) {
			return fmt.Errorf("expected ErrNoRows on raw audit_logs SELECT for ticketB, got %v (title=%q)", rawErr, leakedTitle)
		}

		aByRecord, err := q.ListAuditLogsByRecordID(ctx, uuid.NullUUID{UUID: ticketA, Valid: true})
		if err != nil {
			return fmt.Errorf("ListAuditLogsByRecordID(ticketA): %w", err)
		}
		if len(aByRecord) != 1 || !aByRecord[0].TenantID.Valid || aByRecord[0].TenantID.UUID != tenantA {
			return fmt.Errorf("expected 1 Tenant A audit row by record_id, got %+v", aByRecord)
		}

		aByTrace, err := q.ListAuditLogsByTraceID(ctx, pgtype.Text{String: traceA, Valid: true})
		if err != nil {
			return fmt.Errorf("ListAuditLogsByTraceID(traceA): %w", err)
		}
		if len(aByTrace) != 1 || !aByTrace[0].RecordID.Valid || aByTrace[0].RecordID.UUID != ticketA {
			return fmt.Errorf("expected 1 Tenant A audit row by trace_id, got %+v", aByTrace)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithinTx(TenantA) audit_logs isolation failed: %v", err)
	}

	// 2. Unset-GUC raw ygg_app SELECT on core.audit_logs returns 0 rows.
	rawByRecord, err := db.New(pool).ListAuditLogsByRecordID(ctx, uuid.NullUUID{UUID: ticketB, Valid: true})
	if err != nil {
		t.Fatalf("raw ListAuditLogsByRecordID without GUCs failed: %v", err)
	}
	if len(rawByRecord) != 0 {
		t.Fatalf("expected 0 audit rows without GUCs, got %d", len(rawByRecord))
	}
	var rawCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM core.audit_logs`).Scan(&rawCount); err != nil {
		t.Fatalf("raw count(*) on core.audit_logs without GUCs failed: %v", err)
	}
	if rawCount != 0 {
		t.Fatalf("expected 0 total visible audit rows without GUCs, got %d", rawCount)
	}

	// 3. WithinSystemTx (app.tenant_id='', app.principal_type='System') can read both tenants' audit logs.
	err = tm.WithinSystemTx(ctx, "audit-sys-verify-"+mustNewV7(t).String(), uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		logsA, err := q.ListAuditLogsByRecordID(ctx, uuid.NullUUID{UUID: ticketA, Valid: true})
		if err != nil {
			return err
		}
		if len(logsA) != 1 {
			return fmt.Errorf("expected 1 Tenant A audit row in SystemTx, got %d", len(logsA))
		}
		logsB, err := q.ListAuditLogsByRecordID(ctx, uuid.NullUUID{UUID: ticketB, Valid: true})
		if err != nil {
			return err
		}
		if len(logsB) != 1 {
			return fmt.Errorf("expected 1 Tenant B audit row in SystemTx, got %d", len(logsB))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("WithinSystemTx audit verification failed: %v", err)
	}
}

func TestTxManagerInputValidation(t *testing.T) {
	pool := mustPool(t, 1)
	tm := mustTxManager(t, pool)
	ctx := context.Background()

	tenantID := mustNewV7(t)
	userID := mustNewV7(t)

	var nilCtx context.Context
	called := false
	sentinelFn := func(tx pgx.Tx) error {
		called = true
		return nil
	}

	if err := tm.WithinTx(nilCtx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "valid-trace",
		PrincipalType: txmanager.PrincipalUser,
	}, sentinelFn); err == nil {
		t.Fatal("WithinTx(nilCtx) unexpectedly succeeded")
	}

	if err := tm.WithinSystemTx(nilCtx, "valid-trace", uuid.Nil, sentinelFn); err == nil {
		t.Fatal("WithinSystemTx(nilCtx) unexpectedly succeeded")
	}

	badTraces := []string{"", "   ", "\t\n ", "bad\x00trace", "\x00"}
	for _, traceID := range badTraces {
		if err := tm.WithinTx(ctx, txmanager.TxContext{
			TenantID:      tenantID,
			UserID:        userID,
			TraceID:       traceID,
			PrincipalType: txmanager.PrincipalUser,
		}, sentinelFn); err == nil {
			t.Fatalf("WithinTx accepted invalid traceID %q", traceID)
		}
		if err := tm.WithinSystemTx(ctx, traceID, uuid.Nil, sentinelFn); err == nil {
			t.Fatalf("WithinSystemTx accepted invalid traceID %q", traceID)
		}
	}

	if called {
		t.Fatal("callback was invoked despite invalid TxManager input")
	}
}
