package storage_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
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

func TestValidateObjectKey(t *testing.T) {
	t.Parallel()

	valid := []string{
		"file.txt",
		"tenants/01930000-0000-7000-8000-000000000001/invoice_2026-11.pdf",
		"a/b/c.tar.gz",
	}
	for _, k := range valid {
		if err := storage.ValidateObjectKey(k); err != nil {
			t.Errorf("ValidateObjectKey(%q) unexpected error: %v", k, err)
		}
	}

	invalid := []string{
		"",
		"/",
		"/etc/passwd",
		"tenants/abc/",
		"tenants//abc",
		".",
		"..",
		"../secret",
		"a/../b",
		"./secret",
		"a/./b",
		`a\b`,
		`..\escape`,
		"a\x00b",
		"a\nb",
		"a\rb",
		"a\tb",
		"a\x1fb",
		"a\x7fb",
		"C:secret.txt",
		"C:/Windows/win.ini",
		"a:stream",
		"bad space.txt",
		"semi;colon",
		"%2e%2e/escape",
		strings.Repeat("a", 1025),
		"bad\xffutf8",
	}
	for _, k := range invalid {
		if err := storage.ValidateObjectKey(k); err == nil {
			t.Errorf("ValidateObjectKey(%q) succeeded, want rejection", k)
		}
	}
}

func TestLocalDriverPutGetExistsDeleteAndTraversal(t *testing.T) {
	t.Parallel()

	if _, err := storage.NewLocalDriver(""); err == nil {
		t.Fatal("expected error for empty rootDir")
	}

	rootDir := filepath.Join(t.TempDir(), "objects")
	drv, err := storage.NewLocalDriver(rootDir)
	if err != nil {
		t.Fatalf("NewLocalDriver: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })

	if drv.Name() != "local" {
		t.Fatalf("Name() = %q, want local", drv.Name())
	}

	ctx := context.Background()
	payload := []byte("yggdrasil-storage-blob-payload-2026")
	wantSum := sha256.Sum256(payload)
	wantHex := hex.EncodeToString(wantSum[:])

	key := "tenants/t1/2026/11/doc.bin"
	res, err := drv.Put(ctx, key, bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if res.ObjectKey != key || res.SizeBytes != int64(len(payload)) || res.SHA256 != wantHex {
		t.Fatalf("PutResult = %+v, want key=%q size=%d sha256=%q", res, key, len(payload), wantHex)
	}

	exists, err := drv.Exists(ctx, key)
	if err != nil || !exists {
		t.Fatalf("Exists(%q) = (%v, %v), want (true, nil)", key, exists, err)
	}
	dirExists, err := drv.Exists(ctx, "tenants/t1")
	if err != nil || dirExists {
		t.Fatalf("Exists(dir) = (%v, %v), want (false, nil)", dirExists, err)
	}

	rc, err := drv.Get(ctx, key)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	gotBytes, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(gotBytes, payload) {
		t.Fatalf("Get bytes = %q, want %q", gotBytes, payload)
	}

	// Overwrite atomically updates content and hash.
	payload2 := []byte("updated-blob")
	wantSum2 := sha256.Sum256(payload2)
	res2, err := drv.Put(ctx, key, bytes.NewReader(payload2))
	if err != nil {
		t.Fatalf("Put overwrite: %v", err)
	}
	if res2.SHA256 != hex.EncodeToString(wantSum2[:]) || res2.SizeBytes != int64(len(payload2)) {
		t.Fatalf("overwrite PutResult = %+v", res2)
	}

	if err := drv.Delete(ctx, key); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if err := drv.Delete(ctx, key); err != nil {
		t.Fatalf("idempotent Delete: %v", err)
	}
	exists, err = drv.Exists(ctx, key)
	if err != nil || exists {
		t.Fatalf("Exists after Delete = (%v, %v), want (false, nil)", exists, err)
	}
	if _, err := drv.Get(ctx, key); err == nil {
		t.Fatal("expected Get after Delete to fail")
	}

	// Traversal attempts rejected across all operations.
	for _, bad := range []string{"../escape", "/abs/path", `a\b`, "a/../b", "a/./b", "bad\x00key"} {
		if _, err := drv.Put(ctx, bad, bytes.NewReader([]byte("x"))); err == nil {
			t.Errorf("Put(%q) succeeded, want error", bad)
		}
		if _, err := drv.Get(ctx, bad); err == nil {
			t.Errorf("Get(%q) succeeded, want error", bad)
		}
		if err := drv.Delete(ctx, bad); err == nil {
			t.Errorf("Delete(%q) succeeded, want error", bad)
		}
		if _, err := drv.Exists(ctx, bad); err == nil {
			t.Errorf("Exists(%q) succeeded, want error", bad)
		}
	}

	// Cancelled context aborts Put and cleans up temp file.
	cancelCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := drv.Put(cancelCtx, "tenants/t1/cancelled.bin", bytes.NewReader([]byte("abc"))); err == nil {
		t.Fatal("expected Put with cancelled context to fail")
	}
}

func TestLocalDriverSymlinkEscapeRejected(t *testing.T) {
	t.Parallel()

	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "secret.txt")
	if err := os.WriteFile(outsideFile, []byte("top-secret"), 0o600); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	rootDir := filepath.Join(t.TempDir(), "root")
	drv, err := storage.NewLocalDriver(rootDir)
	if err != nil {
		t.Fatalf("NewLocalDriver: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })

	if err := os.MkdirAll(filepath.Join(rootDir, "tenants"), 0o750); err != nil {
		t.Fatalf("mkdir tenants: %v", err)
	}

	dirLink := filepath.Join(rootDir, "tenants", "escape_dir")
	if err := os.Symlink(outsideDir, dirLink); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink creation requires Windows Developer Mode / elevated privilege: %v", err)
		}
		t.Fatalf("os.Symlink dir: %v", err)
	}
	fileLink := filepath.Join(rootDir, "tenants", "escape_file.txt")
	if err := os.Symlink(outsideFile, fileLink); err != nil {
		t.Fatalf("os.Symlink file: %v", err)
	}

	ctx := context.Background()
	if _, err := drv.Get(ctx, "tenants/escape_dir/secret.txt"); err == nil {
		t.Fatal("symlink dir escape Get succeeded, must be blocked by os.Root")
	}
	if _, err := drv.Put(ctx, "tenants/escape_dir/pwned.txt", bytes.NewReader([]byte("x"))); err == nil {
		t.Fatal("symlink dir escape Put succeeded, must be blocked by os.Root")
	}
	if _, err := drv.Exists(ctx, "tenants/escape_dir/secret.txt"); err == nil {
		t.Fatal("symlink dir escape Exists succeeded without error, must be blocked")
	}
	if err := drv.Delete(ctx, "tenants/escape_dir/secret.txt"); err == nil {
		t.Fatal("symlink dir escape Delete succeeded, must be blocked")
	}
	if _, err := drv.Get(ctx, "tenants/escape_file.txt"); err == nil {
		t.Fatal("symlink file escape Get succeeded, must be blocked by os.Root")
	}
	if _, err := drv.Exists(ctx, "tenants/escape_file.txt"); err == nil {
		t.Fatal("symlink file escape Exists succeeded without error, must be blocked")
	}
}

type failingOnTxDriver struct {
	inner storage.StorageDriver
	hook  func(objectKey string) error
}

func (d *failingOnTxDriver) Name() string { return d.inner.Name() }
func (d *failingOnTxDriver) Put(ctx context.Context, objectKey string, r io.Reader) (storage.PutResult, error) {
	res, err := d.inner.Put(ctx, objectKey, r)
	if err != nil {
		return res, err
	}
	if d.hook != nil {
		if hookErr := d.hook(objectKey); hookErr != nil {
			return res, hookErr
		}
	}
	return res, nil
}
func (d *failingOnTxDriver) Get(ctx context.Context, objectKey string) (io.ReadCloser, error) {
	return d.inner.Get(ctx, objectKey)
}
func (d *failingOnTxDriver) Delete(ctx context.Context, objectKey string) error {
	return d.inner.Delete(ctx, objectKey)
}
func (d *failingOnTxDriver) Exists(ctx context.Context, objectKey string) (bool, error) {
	return d.inner.Exists(ctx, objectKey)
}

func TestFileServicePG17RLSIsolationVersionedSoftDeleteAndCompensatingCleanup(t *testing.T) {
	pool := mustPool(t, 4)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	tm := mustTxManager(t, pool, logger)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	drv, err := storage.NewLocalDriver(filepath.Join(t.TempDir(), "files"))
	if err != nil {
		t.Fatalf("NewLocalDriver: %v", err)
	}
	t.Cleanup(func() { _ = drv.Close() })

	svc, err := storage.NewFileService(tm, drv, logger)
	if err != nil {
		t.Fatalf("NewFileService: %v", err)
	}

	tenantA := mustUUIDv7(t)
	tenantB := mustUUIDv7(t)
	userA := mustUUIDv7(t)
	userB := mustUUIDv7(t)

	tcA := txmanager.TxContext{
		TenantID:      tenantA,
		UserID:        userA,
		TraceID:       "stg-a-" + shortTok(tenantA),
		PrincipalType: txmanager.PrincipalUser,
	}
	tcB := txmanager.TxContext{
		TenantID:      tenantB,
		UserID:        userB,
		TraceID:       "stg-b-" + shortTok(tenantB),
		PrincipalType: txmanager.PrincipalUser,
	}

	content := []byte("confidential-tenant-A-attachment")
	sum := sha256.Sum256(content)
	wantSHA := hex.EncodeToString(sum[:])

	uploaded, err := svc.Upload(ctx, tcA, storage.UploadInput{
		Filename: "invoice.pdf",
		MimeType: "application/pdf",
		Reader:   bytes.NewReader(content),
	})
	if err != nil {
		t.Fatalf("Upload: %v", err)
	}
	if uploaded.ID.Version() != 7 {
		t.Fatalf("expected UUIDv7 file id, got v%d", uploaded.ID.Version())
	}
	if uploaded.StorageDriver != "local" || uploaded.Sha256 != wantSHA || uploaded.SizeBytes != int64(len(content)) {
		t.Fatalf("uploaded metadata mismatch: %+v", uploaded)
	}
	if uploaded.Version != 1 {
		t.Fatalf("initial version = %d, want 1", uploaded.Version)
	}

	// Same-tenant GetMetadata & Download succeed.
	meta, err := svc.GetMetadata(ctx, tcA, uploaded.ID)
	if err != nil || meta.ID != uploaded.ID {
		t.Fatalf("GetMetadata(tenantA): (%+v, %v)", meta, err)
	}
	dlMeta, rc, err := svc.Download(ctx, tcA, uploaded.ID)
	if err != nil {
		t.Fatalf("Download(tenantA): %v", err)
	}
	gotData, err := io.ReadAll(rc)
	_ = rc.Close()
	if err != nil || dlMeta.Sha256 != wantSHA || !bytes.Equal(gotData, content) {
		t.Fatalf("Download mismatch: meta=%+v data=%q err=%v", dlMeta, gotData, err)
	}

	// Cross-tenant RLS isolation: Tenant B must receive NotFound on GetMetadata, Download, SoftDelete.
	if _, err := svc.GetMetadata(ctx, tcB, uploaded.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-tenant GetMetadata err = %v, want NotFound/ErrNoRows", err)
	}
	if _, _, err := svc.Download(ctx, tcB, uploaded.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-tenant Download err = %v, want NotFound/ErrNoRows", err)
	}
	if _, err := svc.SoftDelete(ctx, tcB, uploaded.ID, 1); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("cross-tenant SoftDelete err = %v, want NotFound/ErrNoRows", err)
	}

	// WithinSystemTx and raw pool without app.tenant_id fail closed (0 rows).
	if err := tm.WithinSystemTx(ctx, "stg-sys-"+shortTok(tenantA), uuid.Nil, func(tx pgx.Tx) error {
		if _, err := db.New(tx).GetFileByID(ctx, uploaded.ID); !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("SystemTx saw tenant file: err=%v", err)
		}
		return nil
	}); err != nil {
		t.Fatalf("SystemTx isolation: %v", err)
	}
	if _, err := db.New(pool).GetFileByID(ctx, uploaded.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("raw pool saw tenant file without GUCs: err=%v", err)
	}

	// Optimistic locking on SoftDelete: wrong version returns VERSION_CONFLICT.
	_, err = svc.SoftDelete(ctx, tcA, uploaded.ID, 99)
	var cErr *errcontract.Error
	if !errors.As(err, &cErr) || cErr.Code != "VERSION_CONFLICT" {
		t.Fatalf("expected VERSION_CONFLICT for stale version, got %v", err)
	}
	mapped := errcontract.ToConnectError(ctx, err, logger)
	if mapped.Code() != connect.CodeFailedPrecondition {
		t.Fatalf("Connect code for version conflict = %v, want FailedPrecondition", mapped.Code())
	}

	// Correct version soft-deletes and bumps version to 2.
	deleted, err := svc.SoftDelete(ctx, tcA, uploaded.ID, 1)
	if err != nil {
		t.Fatalf("SoftDelete(v=1): %v", err)
	}
	if !deleted.DeletedAt.Valid || deleted.Version != 2 {
		t.Fatalf("SoftDelete result = %+v, want deleted_at set and version=2", deleted)
	}

	// Subsequent GetMetadata / Download / SoftDelete must report NotFound.
	if _, err := svc.GetMetadata(ctx, tcA, uploaded.ID); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("GetMetadata after soft delete = %v, want NotFound", err)
	}
	if _, err := svc.SoftDelete(ctx, tcA, uploaded.ID, 2); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("second SoftDelete = %v, want NotFound", err)
	}

	// Audit log recorded INSERT and UPDATE under tcA.TraceID.
	err = tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
		logs, err := db.New(tx).ListAuditLogsByTraceID(ctx, pgtype.Text{String: tcA.TraceID, Valid: true})
		if err != nil {
			return err
		}
		if len(logs) < 2 {
			return fmt.Errorf("expected >= 2 audit logs for upload+softdelete, got %d", len(logs))
		}
		return nil
	})
	if err != nil {
		t.Fatalf("audit verification: %v", err)
	}

	// Compensating blob delete when DB transaction fails after Put.
	raceKey := "tenants/" + tenantA.String() + "/race-" + shortTok(mustUUIDv7(t))
	racyDriver := &failingOnTxDriver{
		inner: drv,
		hook: func(objectKey string) error {
			// Insert an active core.files row for objectKey before CreateFile runs so CreateFile hits 23505.
			return tm.WithinTx(ctx, tcA, func(tx pgx.Tx) error {
				_, err := db.New(tx).CreateFile(ctx, db.CreateFileParams{
					ID:            mustUUIDv7(t),
					TenantID:      tenantA,
					StorageDriver: "local",
					ObjectKey:     objectKey,
					Filename:      "existing.txt",
					MimeType:      "text/plain",
					SizeBytes:     4,
					Sha256:        strings.Repeat("a", 64),
				})
				return err
			})
		},
	}
	racySvc, err := storage.NewFileService(tm, racyDriver, logger)
	if err != nil {
		t.Fatalf("NewFileService racy: %v", err)
	}
	_, err = racySvc.Upload(ctx, tcA, storage.UploadInput{
		ObjectKey: raceKey,
		Filename:  "dup.txt",
		Reader:    bytes.NewReader([]byte("orphan-bytes")),
	})
	if err == nil {
		t.Fatal("expected Upload to fail when DB CreateFile hits 23505")
	}
	exists, existsErr := drv.Exists(ctx, raceKey)
	if existsErr != nil || exists {
		t.Fatalf("compensating delete did not remove blob %q: exists=%v err=%v", raceKey, exists, existsErr)
	}
}
