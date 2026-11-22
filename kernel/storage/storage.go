package storage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"unicode/utf8"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
)

const (
	maxObjectKeyLen = 1024
	localDriverName = "local"
)

// PutResult reports the persisted object key, byte count, and SHA-256 hex digest.
type PutResult struct {
	ObjectKey string
	SizeBytes int64
	SHA256    string
}

// StorageDriver defines Yggdrasil's official pluggable object storage driver contract.
type StorageDriver interface {
	Name() string
	Put(ctx context.Context, objectKey string, r io.Reader) (PutResult, error)
	Get(ctx context.Context, objectKey string) (io.ReadCloser, error)
	Delete(ctx context.Context, objectKey string) error
	Exists(ctx context.Context, objectKey string) (bool, error)
}

// ValidateObjectKey enforces strict safety checks on storage object keys,
// rejecting empty keys, leading/trailing slashes, backslashes, control characters,
// drive/stream colons, dot/dot-dot traversal segments, and unsafe characters.
func ValidateObjectKey(objectKey string) error {
	if objectKey == "" || len(objectKey) > maxObjectKeyLen || !utf8.ValidString(objectKey) {
		return invalidObjectKeyErr("object_key must be 1..1024 valid bytes")
	}
	if strings.HasPrefix(objectKey, "/") || strings.HasSuffix(objectKey, "/") {
		return invalidObjectKeyErr("object_key must not start or end with '/'")
	}
	if strings.ContainsRune(objectKey, '\\') || strings.ContainsRune(objectKey, ':') {
		return invalidObjectKeyErr("object_key contains forbidden path characters")
	}

	for i := 0; i < len(objectKey); i++ {
		if !isAllowedKeyByte(objectKey[i]) {
			return invalidObjectKeyErr("object_key contains disallowed characters")
		}
	}

	for seg := range strings.SplitSeq(objectKey, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return invalidObjectKeyErr("object_key contains invalid path segment")
		}
	}
	return nil
}

func isAllowedKeyByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '.' || b == '_' || b == '-' || b == '/'
}

func invalidObjectKeyErr(msg string) error {
	return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
		Field:   "object_key",
		Code:    "INVALID_OBJECT_KEY",
		I18NKey: "err.storage.invalid_object_key",
		Message: msg,
	})
}

// LocalDriver implements StorageDriver on a local directory sandboxed via os.Root
// to enforce OS-level protection against symlink escapes and path traversal.
type LocalDriver struct {
	root *os.Root
}

var _ StorageDriver = (*LocalDriver)(nil)

// NewLocalDriver creates rootDir if missing and opens an os.Root handle over it.
func NewLocalDriver(rootDir string) (*LocalDriver, error) {
	cleaned := strings.TrimSpace(rootDir)
	if cleaned == "" {
		return nil, errors.New("storage: rootDir is required")
	}
	if err := os.MkdirAll(cleaned, 0o750); err != nil {
		return nil, fmt.Errorf("storage: create root dir: %w", err)
	}
	root, err := os.OpenRoot(cleaned)
	if err != nil {
		return nil, fmt.Errorf("storage: open root: %w", err)
	}
	return &LocalDriver{root: root}, nil
}

// Name returns "local".
func (d *LocalDriver) Name() string {
	return localDriverName
}

// Close releases the underlying os.Root directory handle.
func (d *LocalDriver) Close() error {
	if d == nil || d.root == nil {
		return nil
	}
	return d.root.Close()
}

// Put streams r into a temporary file inside the sandboxed root while computing
// SHA-256 and byte length, then atomically renames it to objectKey.
func (d *LocalDriver) Put(ctx context.Context, objectKey string, r io.Reader) (PutResult, error) {
	if d == nil || d.root == nil {
		return PutResult{}, errors.New("storage: local driver is not initialized")
	}
	if ctx == nil {
		return PutResult{}, errors.New("storage: nil context")
	}
	if err := ctx.Err(); err != nil {
		return PutResult{}, err
	}
	if r == nil {
		return PutResult{}, errors.New("storage: reader is required")
	}
	if err := ValidateObjectKey(objectKey); err != nil {
		return PutResult{}, err
	}

	dir := path.Dir(objectKey)
	if dir != "." {
		if err := d.root.MkdirAll(dir, 0o750); err != nil {
			return PutResult{}, fmt.Errorf("storage: create parent dir: %w", err)
		}
	}

	tmpKey, err := randomTempKey(dir)
	if err != nil {
		return PutResult{}, err
	}

	f, err := d.root.OpenFile(tmpKey, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
	if err != nil {
		return PutResult{}, fmt.Errorf("storage: create temp file: %w", err)
	}

	committed := false
	defer func() {
		if f != nil {
			_ = f.Close()
		}
		if !committed {
			_ = d.root.Remove(tmpKey)
		}
	}()

	hasher := sha256.New()
	written, copyErr := io.Copy(io.MultiWriter(f, hasher), &ctxReader{ctx: ctx, r: r})
	if copyErr != nil {
		return PutResult{}, fmt.Errorf("storage: write object: %w", copyErr)
	}

	// Close before Rename so Windows does not reject renaming an open file descriptor.
	closeErr := f.Close()
	f = nil
	if closeErr != nil {
		return PutResult{}, fmt.Errorf("storage: close temp file: %w", closeErr)
	}

	if err := ctx.Err(); err != nil {
		return PutResult{}, err
	}

	if err := d.root.Rename(tmpKey, objectKey); err != nil {
		return PutResult{}, fmt.Errorf("storage: commit object: %w", err)
	}
	committed = true

	return PutResult{
		ObjectKey: objectKey,
		SizeBytes: written,
		SHA256:    hex.EncodeToString(hasher.Sum(nil)),
	}, nil
}

// Get opens objectKey inside the sandboxed root for reading.
func (d *LocalDriver) Get(ctx context.Context, objectKey string) (io.ReadCloser, error) {
	if d == nil || d.root == nil {
		return nil, errors.New("storage: local driver is not initialized")
	}
	if ctx == nil {
		return nil, errors.New("storage: nil context")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := ValidateObjectKey(objectKey); err != nil {
		return nil, err
	}

	f, err := d.root.Open(objectKey)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, errcontract.NotFound("err.file.not_found").WithCause(err)
		}
		return nil, fmt.Errorf("storage: open object: %w", err)
	}

	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, fmt.Errorf("storage: stat object: %w", err)
	}
	if info.IsDir() {
		_ = f.Close()
		return nil, errors.New("storage: object key refers to a directory")
	}
	return f, nil
}

// Delete removes objectKey from the sandboxed root. Missing objects succeed idempotently.
func (d *LocalDriver) Delete(ctx context.Context, objectKey string) error {
	if d == nil || d.root == nil {
		return errors.New("storage: local driver is not initialized")
	}
	if ctx == nil {
		return errors.New("storage: nil context")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateObjectKey(objectKey); err != nil {
		return err
	}

	if err := d.root.Remove(objectKey); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("storage: delete object: %w", err)
	}
	return nil
}

// Exists reports whether objectKey exists as a regular file inside the sandboxed root.
func (d *LocalDriver) Exists(ctx context.Context, objectKey string) (bool, error) {
	if d == nil || d.root == nil {
		return false, errors.New("storage: local driver is not initialized")
	}
	if ctx == nil {
		return false, errors.New("storage: nil context")
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if err := ValidateObjectKey(objectKey); err != nil {
		return false, err
	}

	info, err := d.root.Stat(objectKey)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("storage: stat object: %w", err)
	}
	return !info.IsDir(), nil
}

func randomTempKey(dir string) (string, error) {
	var b [12]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("storage: generate temp name: %w", err)
	}
	name := ".yggtmp-" + hex.EncodeToString(b[:])
	if dir == "." {
		return name, nil
	}
	return path.Join(dir, name), nil
}

type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c *ctxReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}
