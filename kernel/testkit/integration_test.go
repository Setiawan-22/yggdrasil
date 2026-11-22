package testkit_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	queryv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/query/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/locale"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/query"
	"github.com/Setiawan-22/yggdrasil/kernel/refregistry"
	"github.com/Setiawan-22/yggdrasil/kernel/seeder"
	"github.com/Setiawan-22/yggdrasil/kernel/sequence"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

type integrationJobArgs struct {
	TenantID uuid.UUID `json:"tenant_id"`
	EntityID uuid.UUID `json:"entity_id"`
	Tag      string    `json:"tag"`
}

func (integrationJobArgs) Kind() string { return "testkit.integration_job" }

type integrationJobWorker struct {
	river.WorkerDefaults[integrationJobArgs]
	ch chan<- integrationJobArgs
}

func (w *integrationJobWorker) Work(_ context.Context, job *river.Job[integrationJobArgs]) error {
	w.ch <- job.Args
	return nil
}

func TestCrossSubsystemTxAtomicityOutboxAndJobs(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t, testkit.WithMaxConns(10))

	bundleA := testkit.SeedTenantBundle(t, ctx, env, "tx-atom-a", "admin")
	bundleB := testkit.SeedTenantBundle(t, ctx, env, "tx-atom-b", "viewer")

	tok := strings.ReplaceAll(testkit.MustUUIDv7(t).String()[24:], "-", "")
	queueName := "tk_" + tok
	topic := "testkit.group.created." + tok

	jobCh := make(chan integrationJobArgs, 4)
	jobSvc, err := jobs.New(jobs.Config{
		Pool: env.Pool,
		Queues: map[string]river.QueueConfig{
			queueName: {MaxWorkers: 2},
		},
		Logger:            env.Logger,
		FetchCooldown:     20 * time.Millisecond,
		FetchPollInterval: 50 * time.Millisecond,
		TestOnly:          true,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}
	if err := jobs.RegisterWorker(jobSvc, &integrationJobWorker{ch: jobCh}); err != nil {
		t.Fatalf("jobs.RegisterWorker: %v", err)
	}
	if err := jobSvc.Start(ctx); err != nil {
		t.Fatalf("jobSvc.Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := jobSvc.Stop(stopCtx); err != nil {
			t.Errorf("jobSvc.Stop: %v", err)
		}
	})

	type deliveredOutbox struct {
		evt     db.CoreOutboxEvent
		traceID string
		tenID   string
	}
	outboxCh := make(chan deliveredOutbox, 4)
	disp, err := outbox.NewDispatcher(outbox.DispatcherConfig{
		TxManager:    env.TxManager,
		ListenDSN:    env.DSN,
		TopicPrefix:  topic,
		PollInterval: 50 * time.Millisecond,
		BatchSize:    25,
		Logger:       env.Logger,
	})
	if err != nil {
		t.Fatalf("outbox.NewDispatcher: %v", err)
	}
	disp.Subscribe(topic, func(evtCtx context.Context, evt db.CoreOutboxEvent) error {
		outboxCh <- deliveredOutbox{
			evt:     evt,
			traceID: obs.TraceIDFromContext(evtCtx),
			tenID:   obs.TenantIDFromContext(evtCtx),
		}
		return nil
	})
	if err := disp.Start(ctx); err != nil {
		t.Fatalf("disp.Start: %v", err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := disp.Stop(stopCtx); err != nil {
			t.Errorf("disp.Stop: %v", err)
		}
	})

	// 1. Commit path: DB write + outbox.PublishTx + jobs.EnqueueTx in one WithinTx.
	commitGroupID := testkit.MustUUIDv7(t)
	commitTrace := testkit.NewTraceID("atom-commit")
	tcCommit := bundleA.TxContext
	tcCommit.TraceID = commitTrace

	commitPayload, err := json.Marshal(map[string]any{
		"group_id": commitGroupID.String(),
		"code":     "ATOM_OK",
	})
	if err != nil {
		t.Fatalf("marshal payload: %v", err)
	}

	var (
		committedOutbox db.CoreOutboxEvent
		committedJobID  int64
	)
	err = env.TxManager.WithinTx(ctx, tcCommit, func(tx pgx.Tx) error {
		if _, err := db.New(tx).CreateGroup(ctx, db.CreateGroupParams{
			ID:        commitGroupID,
			TenantID:  bundleA.Tenant.ID,
			OrgUnitID: uuid.NullUUID{UUID: bundleA.Branch.ID, Valid: true},
			Code:      "ATOM_OK_" + tok,
			Name:      "Atomic Commit Group",
			Roles:     []string{"agent"},
			CreatedBy: uuid.NullUUID{UUID: bundleA.User.ID, Valid: true},
			UpdatedBy: uuid.NullUUID{UUID: bundleA.User.ID, Valid: true},
		}); err != nil {
			return err
		}

		var err error
		committedOutbox, err = outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       bundleA.Tenant.ID,
			Topic:          topic,
			IdempotencyKey: "commit-" + commitGroupID.String(),
			Payload:        commitPayload,
			TraceID:        commitTrace,
		})
		if err != nil {
			return err
		}

		jobRes, err := jobSvc.EnqueueTx(ctx, tx, integrationJobArgs{
			TenantID: bundleA.Tenant.ID,
			EntityID: commitGroupID,
			Tag:      "commit",
		}, &river.InsertOpts{Queue: queueName})
		if err != nil {
			return err
		}
		committedJobID = jobRes.Job.ID
		return nil
	})
	if err != nil {
		t.Fatalf("commit path WithinTx: %v", err)
	}

	// Verify DB entity RLS isolation and audit log.
	testkit.AssertAuditLogged(t, ctx, env, commitTrace, "core", "groups", "INSERT", commitGroupID)
	testkit.AssertRLSIsolated(t, ctx, env, bundleA.TxContext, bundleB.TxContext, func(tx pgx.Tx) (int, error) {
		var cnt int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM core.groups WHERE id = $1 AND deleted_at IS NULL`, commitGroupID).Scan(&cnt)
		return cnt, err
	})

	// Verify committed outbox event is dispatched with matching correlation metadata and marked published.
	select {
	case got := <-outboxCh:
		if got.evt.ID != committedOutbox.ID {
			t.Fatalf("dispatched outbox ID=%s, want %s", got.evt.ID, committedOutbox.ID)
		}
		if got.traceID != commitTrace || got.tenID != bundleA.Tenant.ID.String() {
			t.Fatalf("outbox context mismatch: trace=%q tenant=%q", got.traceID, got.tenID)
		}
		if !bytes.Equal(got.evt.Payload, commitPayload) {
			t.Fatalf("outbox payload mismatch: got %s, want %s", got.evt.Payload, commitPayload)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for committed outbox event dispatch")
	}

	waitUntil(t, 3*time.Second, "outbox event marked published", func() (bool, error) {
		var status string
		var published bool
		err := env.TxManager.WithinSystemTx(ctx, testkit.NewTraceID("ob-chk"), uuid.Nil, func(tx pgx.Tx) error {
			row, err := db.New(tx).GetOutboxEventByID(ctx, committedOutbox.ID)
			if err != nil {
				return err
			}
			status = row.Status
			published = row.PublishedAt.Valid
			return nil
		})
		if err != nil {
			return false, err
		}
		return status == "published" && published, nil
	})

	// Verify committed River job is executed by the worker and reaches completed state.
	select {
	case gotJob := <-jobCh:
		if gotJob.EntityID != commitGroupID || gotJob.TenantID != bundleA.Tenant.ID || gotJob.Tag != "commit" {
			t.Fatalf("unexpected executed job args: %+v", gotJob)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for committed River job execution")
	}

	waitUntil(t, 3*time.Second, "river job completed", func() (bool, error) {
		var state string
		err := env.TxManager.WithinSystemTx(ctx, testkit.NewTraceID("job-chk"), uuid.Nil, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `SELECT state::text FROM core.river_job WHERE id = $1`, committedJobID).Scan(&state)
		})
		if err != nil {
			return false, err
		}
		return state == string(db.CoreRiverJobStateCompleted), nil
	})

	// 2. Rollback path: DB write + outbox.PublishTx + jobs.EnqueueTx must ALL roll back atomically.
	rbGroupID := testkit.MustUUIDv7(t)
	rbTrace := testkit.NewTraceID("atom-rollback")
	tcRollback := bundleA.TxContext
	tcRollback.TraceID = rbTrace
	sentinelErr := errors.New("intentional rollback failure")

	var (
		rbOutboxID uuid.UUID
		rbJobID    int64
	)
	err = env.TxManager.WithinTx(ctx, tcRollback, func(tx pgx.Tx) error {
		if _, err := db.New(tx).CreateGroup(ctx, db.CreateGroupParams{
			ID:        rbGroupID,
			TenantID:  bundleA.Tenant.ID,
			OrgUnitID: uuid.NullUUID{UUID: bundleA.Branch.ID, Valid: true},
			Code:      "ATOM_RB_" + tok,
			Name:      "Atomic Rollback Group",
			Roles:     []string{"agent"},
			CreatedBy: uuid.NullUUID{UUID: bundleA.User.ID, Valid: true},
			UpdatedBy: uuid.NullUUID{UUID: bundleA.User.ID, Valid: true},
		}); err != nil {
			return err
		}

		evt, err := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       bundleA.Tenant.ID,
			Topic:          topic,
			IdempotencyKey: "rollback-" + rbGroupID.String(),
			Payload:        []byte(`{"rolled_back":true}`),
			TraceID:        rbTrace,
		})
		if err != nil {
			return err
		}
		rbOutboxID = evt.ID

		jobRes, err := jobSvc.EnqueueTx(ctx, tx, integrationJobArgs{
			TenantID: bundleA.Tenant.ID,
			EntityID: rbGroupID,
			Tag:      "rollback",
		}, &river.InsertOpts{Queue: queueName})
		if err != nil {
			return err
		}
		rbJobID = jobRes.Job.ID

		return sentinelErr
	})
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("expected sentinelErr on rollback path, got %v", err)
	}
	if rbOutboxID == uuid.Nil || rbJobID == 0 {
		t.Fatalf("expected non-zero in-tx IDs before rollback, got outbox=%s job=%d", rbOutboxID, rbJobID)
	}

	// Confirm zero persisted state across groups, outbox_events, river_job, and audit_logs.
	if err := env.TxManager.WithinTx(ctx, bundleA.TxContext, func(tx pgx.Tx) error {
		var cnt int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM core.groups WHERE id = $1`, rbGroupID).Scan(&cnt); err != nil {
			return err
		}
		if cnt != 0 {
			return fmt.Errorf("expected 0 rolled-back group rows, got %d", cnt)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify rolled-back group: %v", err)
	}

	if err := env.TxManager.WithinSystemTx(ctx, testkit.NewTraceID("rb-verify"), uuid.Nil, func(tx pgx.Tx) error {
		if _, err := db.New(tx).GetOutboxEventByID(ctx, rbOutboxID); !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("expected rolled-back outbox event to not exist, got %v", err)
		}
		var jobCnt int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM core.river_job WHERE id = $1 OR args->>'entity_id' = $2`, rbJobID, rbGroupID.String()).Scan(&jobCnt); err != nil {
			return err
		}
		if jobCnt != 0 {
			return fmt.Errorf("expected 0 rolled-back river jobs, got %d", jobCnt)
		}
		var auditCnt int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM core.audit_logs WHERE trace_id = $1`, rbTrace).Scan(&auditCnt); err != nil {
			return err
		}
		if auditCnt != 0 {
			return fmt.Errorf("expected 0 audit rows for rolled-back tx, got %d", auditCnt)
		}
		return nil
	}); err != nil {
		t.Fatalf("verify rolled-back outbox/job/audit: %v", err)
	}

	// Ensure neither dispatcher nor River worker received the rolled-back work.
	select {
	case extra := <-outboxCh:
		t.Fatalf("unexpected outbox dispatch after rollback: %+v", extra)
	case extraJob := <-jobCh:
		t.Fatalf("unexpected River job execution after rollback: %+v", extraJob)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestCrossSubsystemConcurrencyRefGuardStorageAndRLS(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t, testkit.WithMaxConns(12))

	bundleA := testkit.SeedTenantBundle(t, ctx, env, "subs-a", "admin")
	bundleB := testkit.SeedTenantBundle(t, ctx, env, "subs-b", "admin")

	seqSvc, err := sequence.New(env.TxManager)
	if err != nil {
		t.Fatalf("sequence.New: %v", err)
	}
	refSvc, err := refregistry.New(env.TxManager)
	if err != nil {
		t.Fatalf("refregistry.New: %v", err)
	}

	rootDir := t.TempDir()
	driver, err := storage.NewLocalDriver(rootDir)
	if err != nil {
		t.Fatalf("storage.NewLocalDriver: %v", err)
	}
	t.Cleanup(func() {
		_ = driver.Close()
	})
	fileSvc, err := storage.NewFileService(env.TxManager, driver, env.Logger)
	if err != nil {
		t.Fatalf("storage.NewFileService: %v", err)
	}

	// 1. Storage path-traversal & symlink escape rejection.
	badKeys := []string{
		"",
		"../escape.txt",
		"tenants/../../etc/passwd",
		"/leading/slash.txt",
		"trailing/slash/",
		`win\backslash.txt`,
		"C:stream.txt",
		"tenants/./file.txt",
		"bad\x00byte.txt",
	}
	for _, key := range badKeys {
		if _, err := driver.Put(ctx, key, strings.NewReader("bad")); err == nil {
			t.Fatalf("LocalDriver.Put(%q) unexpectedly succeeded", key)
		} else {
			assertValidationErr(t, err, "LocalDriver.Put("+key+")")
		}
		if _, err := driver.Get(ctx, key); err == nil {
			t.Fatalf("LocalDriver.Get(%q) unexpectedly succeeded", key)
		}
		if _, err := driver.Exists(ctx, key); err == nil {
			t.Fatalf("LocalDriver.Exists(%q) unexpectedly succeeded", key)
		}
		if err := driver.Delete(ctx, key); err == nil {
			t.Fatalf("LocalDriver.Delete(%q) unexpectedly succeeded", key)
		}
		if key != "" {
			if _, err := fileSvc.Upload(ctx, bundleA.TxContext, storage.UploadInput{
				ObjectKey: key,
				Filename:  "bad.txt",
				MimeType:  "text/plain",
				Reader:    strings.NewReader("bad"),
			}); err == nil {
				t.Fatalf("FileService.Upload(%q) unexpectedly succeeded", key)
			}
		}
	}

	outsideDir := t.TempDir()
	outsidePath := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsidePath, []byte("host-secret"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}
	if err := os.Symlink(outsidePath, filepath.Join(rootDir, "symlink-escape.txt")); err == nil {
		if rc, err := driver.Get(ctx, "symlink-escape.txt"); err == nil {
			_ = rc.Close()
			t.Fatal("LocalDriver.Get escaped os.Root via file symlink")
		}
		if exists, err := driver.Exists(ctx, "symlink-escape.txt"); err == nil && exists {
			t.Fatal("LocalDriver.Exists followed file symlink outside os.Root")
		}
		if err := os.Symlink(outsideDir, filepath.Join(rootDir, "dir-escape")); err == nil {
			if _, err := driver.Put(ctx, "dir-escape/pwn.txt", strings.NewReader("overwrite")); err == nil {
				t.Fatal("LocalDriver.Put escaped os.Root via directory symlink")
			}
			if rc, err := driver.Get(ctx, "dir-escape/secret.txt"); err == nil {
				_ = rc.Close()
				t.Fatal("LocalDriver.Get escaped os.Root via directory symlink")
			}
			if _, statErr := os.Stat(filepath.Join(outsideDir, "pwn.txt")); !errors.Is(statErr, os.ErrNotExist) {
				t.Fatalf("outside dir mutated via directory symlink: statErr=%v", statErr)
			}
		}
	} else {
		t.Logf("skipping symlink escape subcheck on host without symlink privilege: %v", err)
	}

	// 2. Upload real file under Tenant A and assert audit log + RLS isolation.
	uploadTrace := testkit.NewTraceID("file-up")
	tcUpload := bundleA.TxContext
	tcUpload.TraceID = uploadTrace
	payload := []byte("yggdrasil-test-attachment-content")
	uploadedFile, err := fileSvc.Upload(ctx, tcUpload, storage.UploadInput{
		Filename: "evidence.txt",
		MimeType: "text/plain",
		Reader:   bytes.NewReader(payload),
	})
	if err != nil {
		t.Fatalf("fileSvc.Upload: %v", err)
	}
	testkit.AssertAuditLogged(t, ctx, env, uploadTrace, "core", "files", "INSERT", uploadedFile.ID)
	testkit.AssertRLSIsolated(t, ctx, env, bundleA.TxContext, bundleB.TxContext, func(tx pgx.Tx) (int, error) {
		var cnt int
		err := tx.QueryRow(ctx, `SELECT count(*) FROM core.files WHERE id = $1 AND deleted_at IS NULL`, uploadedFile.ID).Scan(&cnt)
		return cnt, err
	})

	rc, err := driver.Get(ctx, uploadedFile.ObjectKey)
	if err != nil {
		t.Fatalf("driver.Get uploaded blob: %v", err)
	}
	gotBytes, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || !bytes.Equal(gotBytes, payload) {
		t.Fatalf("downloaded blob mismatch: got=%q err=%v", string(gotBytes), err)
	}

	// 3. Concurrent sequence.Service + refregistry.Service registration across Tenant A and Tenant B.
	const workersA = 24
	const workersB = 8
	const scopeKey = "int.ticket:2026"

	seqValsA := make([]int64, workersA)
	docIDsA := make([]uuid.UUID, workersA)
	errsA := make([]error, workersA)

	seqValsB := make([]int64, workersB)
	errsB := make([]error, workersB)

	var wg sync.WaitGroup
	wg.Add(workersA + workersB)

	for i := range workersA {
		go func(idx int) {
			defer wg.Done()
			docID, err := uuid.NewV7()
			if err != nil {
				errsA[idx] = err
				return
			}
			docIDsA[idx] = docID
			tcW := bundleA.TxContext
			tcW.TraceID = testkit.NewTraceID(fmt.Sprintf("seq-a-%d", idx))

			errsA[idx] = env.TxManager.WithinTx(ctx, tcW, func(tx pgx.Tx) error {
				res, err := seqSvc.NextTx(ctx, tx, sequence.NextRequest{
					TenantID:  bundleA.Tenant.ID,
					OrgUnitID: uuid.NullUUID{UUID: bundleA.Branch.ID, Valid: true},
					ScopeKey:  scopeKey,
					Prefix:    "TKT-2026-",
					PadLength: 4,
				})
				if err != nil {
					return err
				}
				seqValsA[idx] = res.Value

				_, err = refSvc.RegisterTx(ctx, tx, refregistry.Reference{
					TenantID:     bundleA.Tenant.ID,
					SourceModule: "app_helpdesk",
					SourceEntity: "ticket",
					SourceID:     docID,
					TargetEntity: "core.file",
					TargetID:     uploadedFile.ID,
				})
				return err
			})
		}(i)
	}

	for i := range workersB {
		go func(idx int) {
			defer wg.Done()
			tcW := bundleB.TxContext
			tcW.TraceID = testkit.NewTraceID(fmt.Sprintf("seq-b-%d", idx))
			errsB[idx] = env.TxManager.WithinTx(ctx, tcW, func(tx pgx.Tx) error {
				res, err := seqSvc.NextTx(ctx, tx, sequence.NextRequest{
					TenantID:  bundleB.Tenant.ID,
					OrgUnitID: uuid.NullUUID{UUID: bundleB.Branch.ID, Valid: true},
					ScopeKey:  scopeKey,
					Prefix:    "TKT-2026-",
					PadLength: 4,
				})
				if err != nil {
					return err
				}
				seqValsB[idx] = res.Value
				return nil
			})
		}(i)
	}

	wg.Wait()

	for i, err := range errsA {
		if err != nil {
			t.Fatalf("Tenant A worker %d failed: %v", i, err)
		}
	}
	for i, err := range errsB {
		if err != nil {
			t.Fatalf("Tenant B worker %d failed: %v", i, err)
		}
	}

	assertContiguousSequence(t, "Tenant A", seqValsA)
	assertContiguousSequence(t, "Tenant B", seqValsB)

	// Verify RLS isolation on core.sequences and core.reference_registry.
	testkit.AssertRLSIsolated(t, ctx, env, bundleA.TxContext, bundleB.TxContext, func(tx pgx.Tx) (int, error) {
		var cnt int
		err := tx.QueryRow(ctx,
			`SELECT count(*) FROM core.sequences WHERE tenant_id = $1 AND scope_key = $2`,
			bundleA.Tenant.ID, scopeKey,
		).Scan(&cnt)
		return cnt, err
	})

	testkit.AssertRLSIsolated(t, ctx, env, bundleA.TxContext, bundleB.TxContext, func(tx pgx.Tx) (int, error) {
		var cnt int
		err := tx.QueryRow(ctx,
			`SELECT count(*) FROM core.reference_registry WHERE target_entity = 'core.file' AND target_id = $1`,
			uploadedFile.ID,
		).Scan(&cnt)
		return cnt, err
	})

	// 4. GuardDeleteTx must block Tenant A file deletion with REFERENCE_IN_USE (count == 24),
	// while Tenant B sees 0 references to Tenant A's file ID.
	guardErr := env.TxManager.WithinTx(ctx, bundleA.TxContext, func(tx pgx.Tx) error {
		return refSvc.GuardDeleteTx(ctx, tx, "core.file", uploadedFile.ID)
	})
	var yggErr *errcontract.Error
	if !errors.As(guardErr, &yggErr) {
		t.Fatalf("expected *errcontract.Error from GuardDeleteTx, got %T: %v", guardErr, guardErr)
	}
	if yggErr.Code != "REFERENCE_IN_USE" {
		t.Fatalf("expected Code=REFERENCE_IN_USE, got %q", yggErr.Code)
	}
	if yggErr.Params["count"] != "24" || yggErr.Params["target_entity"] != "core.file" {
		t.Fatalf("unexpected GuardDeleteTx params: %+v", yggErr.Params)
	}
	if cErr := errcontract.ToConnectError(ctx, guardErr, env.Logger); cErr.Code() != connect.CodeFailedPrecondition {
		t.Fatalf("expected Connect CodeFailedPrecondition, got %v", cErr.Code())
	}

	if err := env.TxManager.WithinTx(ctx, bundleB.TxContext, func(tx pgx.Tx) error {
		return refSvc.GuardDeleteTx(ctx, tx, "core.file", uploadedFile.ID)
	}); err != nil {
		t.Fatalf("expected Tenant B GuardDeleteTx to see 0 references due to RLS, got %v", err)
	}

	// Unregister all 24 Tenant A references, confirm GuardDeleteTx passes, then SoftDelete file and check audit log.
	if err := env.TxManager.WithinTx(ctx, bundleA.TxContext, func(tx pgx.Tx) error {
		for _, docID := range docIDsA {
			removed, err := refSvc.UnregisterBySourceTx(ctx, tx, "ticket", docID)
			if err != nil {
				return err
			}
			if removed != 1 {
				return fmt.Errorf("expected 1 removed ref for doc %s, got %d", docID, removed)
			}
		}
		return refSvc.GuardDeleteTx(ctx, tx, "core.file", uploadedFile.ID)
	}); err != nil {
		t.Fatalf("unregister references and re-run GuardDeleteTx: %v", err)
	}

	delTrace := testkit.NewTraceID("file-del")
	tcDel := bundleA.TxContext
	tcDel.TraceID = delTrace
	deletedFile, err := fileSvc.SoftDelete(ctx, tcDel, uploadedFile.ID, uploadedFile.Version)
	if err != nil {
		t.Fatalf("fileSvc.SoftDelete: %v", err)
	}
	if !deletedFile.DeletedAt.Valid || deletedFile.Version != uploadedFile.Version+1 {
		t.Fatalf("unexpected soft-deleted file state: %+v", deletedFile)
	}
	testkit.AssertAuditLogged(t, ctx, env, delTrace, "core", "files", "UPDATE", uploadedFile.ID)
}

func TestCrossSubsystemQuerySeederAndLocale(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)

	bundleA := testkit.SeedTenantBundle(t, ctx, env, "qsl-a", "admin")
	bundleB := testkit.SeedTenantBundle(t, ctx, env, "qsl-b", "viewer")

	runner, err := seeder.New(env.TxManager, env.Logger)
	if err != nil {
		t.Fatalf("seeder.New: %v", err)
	}

	seededGroupID := testkit.MustUUIDv7(t)
	seedTrace := testkit.NewTraceID("seed-grp")
	tcSeed := bundleA.TxContext
	tcSeed.TraceID = seedTrace

	seedRuns := 0
	seed := seeder.Seed{
		Key:          "testkit.default_group." + bundleA.Tenant.Slug,
		TenantScoped: true,
		Checksum:     seeder.ChecksumBytes([]byte("v1:DEFAULT_SUPPORT")),
		Run: func(txCtx context.Context, tx pgx.Tx) error {
			seedRuns++
			_, err := db.New(tx).CreateGroup(txCtx, db.CreateGroupParams{
				ID:        seededGroupID,
				TenantID:  bundleA.Tenant.ID,
				OrgUnitID: uuid.NullUUID{UUID: bundleA.Branch.ID, Valid: true},
				Code:      "DEF_SUP",
				Name:      "Default Support",
				Roles:     []string{"helpdesk.agent"},
				CreatedBy: uuid.NullUUID{UUID: bundleA.User.ID, Valid: true},
				UpdatedBy: uuid.NullUUID{UUID: bundleA.User.ID, Valid: true},
			})
			return err
		},
	}

	if err := runner.RunForTenant(ctx, tcSeed, seed); err != nil {
		t.Fatalf("RunForTenant first run: %v", err)
	}
	if err := runner.RunForTenant(ctx, tcSeed, seed); err != nil {
		t.Fatalf("RunForTenant idempotent rerun: %v", err)
	}
	if seedRuns != 1 {
		t.Fatalf("expected seeder Run callback once, got %d", seedRuns)
	}
	testkit.AssertAuditLogged(t, ctx, env, seedTrace, "core", "groups", "INSERT", seededGroupID)

	// Compile parameterized query with QueryDSL and execute under Tenant A vs Tenant B RLS.
	spec := query.EntitySpec{
		Columns: map[string]query.ColumnDef{
			"id":   {SQLColumn: "id", Type: query.TypeUUID, Filterable: true, Sortable: true},
			"code": {SQLColumn: "code", Type: query.TypeText, Filterable: true, Sortable: true, Searchable: true},
		},
		DefaultSort: []query.SortDefault{{Field: "code", Desc: false}},
		IDColumn:    "id",
	}
	cq, err := query.Build(&queryv1.QueryRequest{
		Filters: []*queryv1.FilterClause{
			{
				Field:    "code",
				Operator: queryv1.FilterOperator_FILTER_OPERATOR_STARTS_WITH,
				Value:    "DEF_",
			},
		},
		PageSize: 10,
	}, spec)
	if err != nil {
		t.Fatalf("query.Build: %v", err)
	}

	sqlStmt := fmt.Sprintf("SELECT count(*) FROM core.groups WHERE deleted_at IS NULL AND %s", cq.WhereSQL)
	testkit.AssertRLSIsolated(t, ctx, env, bundleA.TxContext, bundleB.TxContext, func(tx pgx.Tx) (int, error) {
		var cnt int
		err := tx.QueryRow(ctx, sqlStmt, cq.Args...).Scan(&cnt)
		return cnt, err
	})

	// Verify locale ICU formatting and exact minor-unit conversion round-trip.
	msg := locale.DefaultCatalog().Format("id-ID", "err.integrity.reference_in_use", map[string]any{
		"target_entity": "core.file",
		"count":         2,
	})
	if !strings.Contains(msg, "core.file") || !strings.Contains(msg, "2") {
		t.Fatalf("unexpected localized message: %q", msg)
	}
	amt, err := locale.ParseDecimal("1250000")
	if err != nil {
		t.Fatalf("locale.ParseDecimal: %v", err)
	}
	minor, err := locale.ToMinorUnits(amt, "IDR")
	if err != nil || minor != 1250000 {
		t.Fatalf("locale.ToMinorUnits(IDR): minor=%d err=%v", minor, err)
	}
	formatted, err := locale.FormatMoney(amt, "IDR", "id-ID")
	if err != nil || formatted != "Rp 1.250.000" {
		t.Fatalf("locale.FormatMoney(IDR, id-ID): got %q err=%v", formatted, err)
	}
}

func assertContiguousSequence(t *testing.T, label string, vals []int64) {
	t.Helper()
	sorted := append([]int64(nil), vals...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	for i, v := range sorted {
		want := int64(i + 1)
		if v != want {
			t.Fatalf("%s sequence gap/duplicate at index %d: got %d, want %d (all=%v)", label, i, v, want, sorted)
		}
	}
}

func assertValidationErr(t *testing.T, err error, op string) {
	t.Helper()
	var yggErr *errcontract.Error
	if !errors.As(err, &yggErr) {
		t.Fatalf("%s: expected *errcontract.Error, got %T: %v", op, err, err)
	}
	if yggErr.Code != "VALIDATION_FAILED" {
		t.Fatalf("%s: expected Code=VALIDATION_FAILED, got %q", op, yggErr.Code)
	}
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, check func() (bool, error)) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	var lastErr error
	for time.Now().Before(deadline) {
		ok, err := check()
		if err == nil && ok {
			return
		}
		lastErr = err
		time.Sleep(25 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s (lastErr=%v)", desc, lastErr)
}
