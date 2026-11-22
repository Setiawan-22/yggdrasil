package jobs_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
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
		t.Fatalf("parse dsn: %v", err)
	}
	cfg.MaxConns = maxConns
	cfg.MinConns = 1

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("ping postgres: %v", err)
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

func mustUUIDv7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("uuid.NewV7: %v", err)
	}
	return id
}

func shortTok(id uuid.UUID) string {
	s := strings.ReplaceAll(id.String(), "-", "")
	return s[len(s)-12:]
}

type emailArgs struct {
	TenantID string `json:"tenant_id"`
	TicketNo string `json:"ticket_no"`
	TraceID  string `json:"trace_id"`
}

func (emailArgs) Kind() string { return "test.send_email" }

type emailWorker struct {
	river.WorkerDefaults[emailArgs]
	ch chan emailArgs
}

func (w *emailWorker) Work(_ context.Context, job *river.Job[emailArgs]) error {
	w.ch <- job.Args
	return nil
}

func TestJobsUnitValidationAndInsertOnlyMode(t *testing.T) {
	t.Parallel()

	if _, err := jobs.New(jobs.Config{Schema: "invalid-schema!"}); err == nil {
		t.Fatal("expected error for invalid schema name")
	}

	svc, err := jobs.New(jobs.Config{
		Logger:   obs.NewLogger(io.Discard, slog.LevelInfo),
		TestOnly: true,
	})
	if err != nil {
		t.Fatalf("New(insert-only): %v", err)
	}
	if svc.Name() != "kernel.jobs" {
		t.Fatalf("Name() = %q, want kernel.jobs", svc.Name())
	}
	if err := svc.RegisterRoutes(http.NewServeMux(), connect.NewServer()); err != nil {
		t.Fatalf("RegisterRoutes: %v", err)
	}

	var nilWorker *emailWorker
	if err := jobs.RegisterWorker(svc, nilWorker); err == nil {
		t.Fatal("expected error registering typed nil worker")
	}
	if err := jobs.RegisterWorker[emailArgs](nil, &emailWorker{}); err == nil {
		t.Fatal("expected error registering worker on nil service")
	}

	w := &emailWorker{ch: make(chan emailArgs, 1)}
	if err := jobs.RegisterWorker(svc, w); err != nil {
		t.Fatalf("RegisterWorker: %v", err)
	}
	if err := jobs.RegisterWorker(svc, w); err == nil {
		t.Fatal("expected duplicate worker kind registration error")
	}

	if err := svc.Start(context.Background()); err == nil {
		t.Fatal("expected Start with nil Pool to fail")
	}
	if err := svc.Stop(context.Background()); err != nil {
		t.Fatalf("Stop on unstarted service returned error: %v", err)
	}
	if _, err := svc.EnqueueTx(context.Background(), nil, emailArgs{}, nil); err == nil {
		t.Fatal("expected error for nil tx")
	}
}

func TestJobsEnqueueTxCommitVsRollback(t *testing.T) {
	pool := mustPool(t, 4)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	tm := mustTxManager(t, pool, logger)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Insert-only Service (Pool == nil) must enqueue transactionally via EnqueueTx without Start().
	svc, err := jobs.New(jobs.Config{
		Logger:   logger,
		TestOnly: true,
	})
	if err != nil {
		t.Fatalf("jobs.New insert-only: %v", err)
	}

	tenantID := mustUUIDv7(t)
	userID := mustUUIDv7(t)
	tc := txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "job-tx-" + shortTok(tenantID),
		PrincipalType: txmanager.PrincipalUser,
	}

	// 1. Rollback path: job must NOT exist in core.river_job.
	var rolledBackJobID int64
	boom := errors.New("abort tx")
	err = tm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		res, err := svc.EnqueueTx(ctx, tx, emailArgs{
			TenantID: tenantID.String(),
			TicketNo: "TKT-RB-1",
			TraceID:  tc.TraceID,
		}, nil)
		if err != nil {
			return err
		}
		rolledBackJobID = res.Job.ID
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom error, got %v", err)
	}

	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM core.river_job WHERE id = $1`, rolledBackJobID).Scan(&count); err != nil {
		t.Fatalf("query rolled-back job: %v", err)
	}
	if count != 0 {
		t.Fatalf("rolled-back job %d persisted in core.river_job (count=%d)", rolledBackJobID, count)
	}

	// 2. Commit path: job MUST exist in core.river_job inside schema core.
	var committedJobID int64
	err = tm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		res, err := svc.EnqueueTx(ctx, tx, emailArgs{
			TenantID: tenantID.String(),
			TicketNo: "TKT-OK-1",
			TraceID:  tc.TraceID,
		}, nil)
		if err != nil {
			return err
		}
		committedJobID = res.Job.ID
		return nil
	})
	if err != nil {
		t.Fatalf("commit EnqueueTx: %v", err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), `DELETE FROM core.river_job WHERE id = $1`, committedJobID)
	})

	var state, kind string
	if err := pool.QueryRow(ctx, `SELECT state::text, kind FROM core.river_job WHERE id = $1`, committedJobID).Scan(&state, &kind); err != nil {
		t.Fatalf("query committed job %d: %v", committedJobID, err)
	}
	if state != "available" || kind != "test.send_email" {
		t.Fatalf("committed job = (%q, %q), want (available, test.send_email)", state, kind)
	}
}

type appJobArgs struct {
	Marker string `json:"marker"`
}

func (appJobArgs) Kind() string { return "test.app_module_job" }

type appJobWorker struct {
	river.WorkerDefaults[appJobArgs]
	ch chan string
}

func (w *appJobWorker) Work(_ context.Context, job *river.Job[appJobArgs]) error {
	w.ch <- job.Args.Marker
	return nil
}

func TestJobsWorkerExecutionAndAppModuleLifecycle(t *testing.T) {
	pool := mustPool(t, 6)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	tm := mustTxManager(t, pool, logger)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	// Clear any leftover test jobs in core.river_job so our worker only executes fresh test work.
	_, _ = pool.Exec(ctx, `DELETE FROM core.river_job WHERE kind IN ('test.send_email', 'test.app_module_job')`)

	svc, err := jobs.New(jobs.Config{
		Pool:              pool,
		Schema:            "core",
		Queues:            map[string]river.QueueConfig{river.QueueDefault: {MaxWorkers: 2}},
		Logger:            logger,
		MaxAttempts:       3,
		FetchCooldown:     10 * time.Millisecond,
		FetchPollInterval: 50 * time.Millisecond,
		TestOnly:          true,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	workedCh := make(chan string, 4)
	if err := jobs.RegisterWorker(svc, &appJobWorker{ch: workedCh}); err != nil {
		t.Fatalf("RegisterWorker: %v", err)
	}

	application, err := app.New(app.Config{
		AppName:       "ygg-jobs-test",
		ServerVersion: "v0.1.0",
		TxManager:     tm,
		Logger:        logger,
	})
	if err != nil {
		t.Fatalf("app.New: %v", err)
	}
	if err := application.Register(svc); err != nil {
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

	// Registering workers after Start must be rejected cleanly.
	if err := jobs.RegisterWorker(svc, &emailWorker{ch: make(chan emailArgs, 1)}); err == nil {
		t.Fatal("expected error registering worker after Start")
	}

	tenantID := mustUUIDv7(t)
	userID := mustUUIDv7(t)
	marker := "worked-" + shortTok(tenantID)
	var jobID int64

	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "job-app-" + shortTok(tenantID),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		res, err := svc.EnqueueTx(ctx, tx, appJobArgs{Marker: marker}, nil)
		if err != nil {
			return err
		}
		jobID = res.Job.ID
		return nil
	})
	if err != nil {
		t.Fatalf("EnqueueTx after Start: %v", err)
	}

	select {
	case got := <-workedCh:
		if got != marker {
			t.Fatalf("worker got marker %q, want %q", got, marker)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("timed out waiting for River worker execution")
	}

	// Wait briefly for River's batch completer to persist state='completed'.
	deadline := time.Now().Add(3 * time.Second)
	var finalState string
	for time.Now().Before(deadline) {
		if err := pool.QueryRow(ctx, `SELECT state::text FROM core.river_job WHERE id = $1`, jobID).Scan(&finalState); err != nil {
			t.Fatalf("query job state: %v", err)
		}
		if finalState == "completed" {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if finalState != "completed" {
		t.Fatalf("expected job %d state=completed, got %q", jobID, finalState)
	}

	stopCtx, stopCancel := context.WithTimeout(ctx, 5*time.Second)
	defer stopCancel()
	if err := application.Stop(stopCtx); err != nil {
		t.Fatalf("app.Stop: %v", err)
	}

	// EnqueueTx after Stop still succeeds safely via insert-only fallback.
	var postStopID int64
	err = tm.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        userID,
		TraceID:       "job-post-" + shortTok(tenantID),
		PrincipalType: txmanager.PrincipalUser,
	}, func(tx pgx.Tx) error {
		res, err := svc.EnqueueTx(ctx, tx, appJobArgs{Marker: "post-stop"}, nil)
		if err != nil {
			return err
		}
		postStopID = res.Job.ID
		return nil
	})
	if err != nil {
		t.Fatalf("EnqueueTx after Stop: %v", err)
	}
	_, _ = pool.Exec(context.Background(), fmt.Sprintf(`DELETE FROM core.river_job WHERE id IN (%d, %d)`, jobID, postStopID))
}
