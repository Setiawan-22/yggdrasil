package storage

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	defaultMimeType       = "application/octet-stream"
	compensatingDeleteTTL = 5 * time.Second
)

// UploadInput specifies the content stream and metadata for FileService.Upload.
type UploadInput struct {
	ObjectKey string
	Filename  string
	MimeType  string
	Reader    io.Reader
}

// FileService coordinates tenant-isolated core.files metadata persistence in
// PostgreSQL with physical object storage via a StorageDriver.
type FileService struct {
	txm     *txmanager.TxManager
	driver  StorageDriver
	scanner FileScanner
	logger  *slog.Logger
}

// NewFileService constructs a FileService using txm and driver with a default NoopScanner.
func NewFileService(txm *txmanager.TxManager, driver StorageDriver, logger *slog.Logger) (*FileService, error) {
	if txm == nil {
		return nil, errors.New("storage: txmanager is required")
	}
	if driver == nil {
		return nil, errors.New("storage: driver is required")
	}
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &FileService{
		txm:     txm,
		driver:  driver,
		scanner: NoopScanner{},
		logger:  logger,
	}, nil
}

// SetScanner configures the FileScanner driver used by ProcessFile.
func (s *FileService) SetScanner(scanner FileScanner) {
	if s == nil || scanner == nil {
		return
	}
	s.scanner = scanner
}

// ProcessFile scans an uploaded file via FileScanner (updating scan_status & scanned_at)
// and generates a thumbnail for clean PNG/JPEG images.
func (s *FileService) ProcessFile(ctx context.Context, tc txmanager.TxContext, fileID uuid.UUID, maxThumbW, maxThumbH int) (db.CoreFile, error) {
	if s == nil || s.txm == nil || s.driver == nil {
		return db.CoreFile{}, errors.New("storage: file service is not initialized")
	}
	if err := validateTxContext(tc); err != nil {
		return db.CoreFile{}, err
	}
	meta, err := s.GetMetadata(ctx, tc, fileID)
	if err != nil {
		return db.CoreFile{}, err
	}
	if err := ValidateObjectKey(meta.ObjectKey); err != nil {
		return db.CoreFile{}, err
	}

	rc, err := s.driver.Get(ctx, meta.ObjectKey)
	if err != nil {
		return db.CoreFile{}, fmt.Errorf("storage: get blob for scan: %w", err)
	}
	defer func() { _ = rc.Close() }()

	scanner := s.scanner
	if scanner == nil {
		scanner = NoopScanner{}
	}

	var updated db.CoreFile
	var scanStatus string
	var blob []byte
	if IsSupportedThumbnailMIME(meta.MimeType) {
		blob, err = io.ReadAll(io.LimitReader(rc, maxThumbSourceBytes+1))
		if err != nil {
			return db.CoreFile{}, fmt.Errorf("storage: buffer image for processing: %w", err)
		}
		res, sErr := scanner.Scan(ctx, bytes.NewReader(blob))
		if sErr != nil {
			return db.CoreFile{}, fmt.Errorf("storage: file scan failed: %w", sErr)
		}
		scanStatus = res.Status
	} else {
		res, sErr := scanner.Scan(ctx, rc)
		if sErr != nil {
			return db.CoreFile{}, fmt.Errorf("storage: file scan failed: %w", sErr)
		}
		scanStatus = res.Status
	}
	if scanStatus == "" {
		scanStatus = ScanStatusClean
	}

	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	if err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		updated, qErr = db.New(tx).UpdateFileScanResult(ctx, db.UpdateFileScanResultParams{
			ID:         fileID,
			ScanStatus: scanStatus,
			UpdatedBy:  actor,
		})
		return qErr
	}); err != nil {
		return db.CoreFile{}, err
	}

	if scanStatus == ScanStatusQuarantined {
		s.logger.WarnContext(obs.WithTenantID(obs.WithTraceID(ctx, tc.TraceID), tc.TenantID.String()),
			"file quarantined by scanner",
			"file_id", fileID.String(),
			"scanner", scanner.Name(),
		)
		return updated, nil
	}

	if scanStatus == ScanStatusClean && IsSupportedThumbnailMIME(meta.MimeType) && int64(len(blob)) <= maxThumbSourceBytes {
		thumbBytes, thumbMIME, tErr := GenerateThumbnail(bytes.NewReader(blob), meta.MimeType, maxThumbW, maxThumbH)
		if tErr != nil {
			s.logger.WarnContext(obs.WithTenantID(obs.WithTraceID(ctx, tc.TraceID), tc.TenantID.String()),
				"thumbnail generation skipped",
				"file_id", fileID.String(),
				"error", tErr,
			)
			return updated, nil
		}

		ext := ".png"
		if thumbMIME == "image/jpeg" {
			ext = ".jpg"
		}
		thumbKey := meta.ObjectKey + ".thumb" + ext
		if _, pErr := s.driver.Put(ctx, thumbKey, bytes.NewReader(thumbBytes)); pErr != nil {
			return db.CoreFile{}, fmt.Errorf("storage: store thumbnail: %w", pErr)
		}
		if err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			var qErr error
			updated, qErr = db.New(tx).UpdateFileThumbnail(ctx, db.UpdateFileThumbnailParams{
				ID:                 fileID,
				ThumbnailObjectKey: pgtype.Text{String: thumbKey, Valid: true},
				UpdatedBy:          actor,
			})
			return qErr
		}); err != nil {
			_ = s.driver.Delete(context.WithoutCancel(ctx), thumbKey)
			return db.CoreFile{}, err
		}
	}

	return updated, nil
}

// Upload validates inputs, streams the blob to the storage driver, and persists
// the metadata record inside a tenant-scoped transaction. If the database
// transaction fails, the uploaded blob is deleted as compensation.
func (s *FileService) Upload(ctx context.Context, tc txmanager.TxContext, in UploadInput) (db.CoreFile, error) {
	if s == nil || s.txm == nil || s.driver == nil {
		return db.CoreFile{}, errors.New("storage: file service is not initialized")
	}
	if ctx == nil {
		return db.CoreFile{}, errors.New("storage: nil context")
	}
	if err := validateTxContext(tc); err != nil {
		return db.CoreFile{}, err
	}

	filename := strings.TrimSpace(in.Filename)
	if filename == "" {
		return db.CoreFile{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "filename",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	if in.Reader == nil {
		return db.CoreFile{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "file",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	mimeType := strings.TrimSpace(in.MimeType)
	if mimeType == "" {
		mimeType = defaultMimeType
	}

	fileID, err := uuid.NewV7()
	if err != nil {
		return db.CoreFile{}, fmt.Errorf("storage: generate uuidv7: %w", err)
	}

	objectKey := in.ObjectKey
	if objectKey == "" {
		objectKey = fmt.Sprintf("tenants/%s/%s", tc.TenantID.String(), fileID.String())
	} else {
		if err := ValidateObjectKey(objectKey); err != nil {
			return db.CoreFile{}, err
		}
		// Avoid overwriting an existing active blob before compensating delete runs on 23505.
		var alreadyExists bool
		if err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			_, err := db.New(tx).GetFileByObjectKey(ctx, objectKey)
			if err == nil {
				alreadyExists = true
				return nil
			}
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}); err != nil {
			return db.CoreFile{}, err
		}
		if alreadyExists {
			return db.CoreFile{}, errcontract.AlreadyExists("err.file.object_key_exists").WithFieldErrors(&errv1.FieldErrorInfo{
				Field:   "object_key",
				Code:    "ALREADY_EXISTS",
				I18NKey: "err.file.object_key_exists",
			})
		}
	}

	putRes, err := s.driver.Put(ctx, objectKey, in.Reader)
	if err != nil {
		return db.CoreFile{}, fmt.Errorf("storage: put blob: %w", err)
	}

	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	var created db.CoreFile
	err = s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var err error
		created, err = db.New(tx).CreateFile(ctx, db.CreateFileParams{
			ID:            fileID,
			TenantID:      tc.TenantID,
			StorageDriver: s.driver.Name(),
			ObjectKey:     putRes.ObjectKey,
			Filename:      filename,
			MimeType:      mimeType,
			SizeBytes:     putRes.SizeBytes,
			Sha256:        putRes.SHA256,
			CreatedBy:     actor,
			UpdatedBy:     actor,
		})
		return err
	})
	if err != nil {
		delCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), compensatingDeleteTTL)
		defer cancel()
		if delErr := s.driver.Delete(delCtx, putRes.ObjectKey); delErr != nil {
			s.logger.ErrorContext(obs.WithTenantID(delCtx, tc.TenantID.String()), "storage compensating delete failed",
				"trace_id", tc.TraceID,
				"object_key", putRes.ObjectKey,
				"error", delErr,
			)
		}
		return db.CoreFile{}, err
	}

	return created, nil
}

// GetMetadata loads active core.files metadata for fileID inside tc's tenant RLS scope.
func (s *FileService) GetMetadata(ctx context.Context, tc txmanager.TxContext, fileID uuid.UUID) (db.CoreFile, error) {
	if s == nil || s.txm == nil {
		return db.CoreFile{}, errors.New("storage: file service is not initialized")
	}
	if ctx == nil {
		return db.CoreFile{}, errors.New("storage: nil context")
	}
	if fileID == uuid.Nil {
		return db.CoreFile{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "file_id",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	var file db.CoreFile
	err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var err error
		file, err = db.New(tx).GetFileByID(ctx, fileID)
		if errors.Is(err, pgx.ErrNoRows) {
			return errcontract.NotFound("err.file.not_found").WithCause(err)
		}
		return err
	})
	if err != nil {
		return db.CoreFile{}, err
	}
	return file, nil
}

// Download retrieves metadata under tenant RLS and opens the underlying object stream.
// Quarantined files are always blocked with PermissionDenied.
func (s *FileService) Download(ctx context.Context, tc txmanager.TxContext, fileID uuid.UUID) (db.CoreFile, io.ReadCloser, error) {
	return s.DownloadVariant(ctx, tc, fileID, VariantOriginal)
}

// DownloadVariant opens either the original object or its generated thumbnail
// under tenant RLS while blocking quarantined files.
func (s *FileService) DownloadVariant(ctx context.Context, tc txmanager.TxContext, fileID uuid.UUID, variant string) (db.CoreFile, io.ReadCloser, error) {
	if s == nil || s.driver == nil {
		return db.CoreFile{}, nil, errors.New("storage: file service is not initialized")
	}
	meta, err := s.GetMetadata(ctx, tc, fileID)
	if err != nil {
		return db.CoreFile{}, nil, err
	}
	if meta.ScanStatus == ScanStatusQuarantined {
		return db.CoreFile{}, nil, errcontract.PermissionDenied("err.file.quarantined")
	}

	targetKey := meta.ObjectKey
	if variant == VariantThumbnail {
		if !meta.ThumbnailObjectKey.Valid || strings.TrimSpace(meta.ThumbnailObjectKey.String) == "" {
			return db.CoreFile{}, nil, errcontract.NotFound("err.file.thumbnail_not_found")
		}
		targetKey = meta.ThumbnailObjectKey.String
	}
	if err := ValidateObjectKey(targetKey); err != nil {
		return db.CoreFile{}, nil, err
	}
	rc, err := s.driver.Get(ctx, targetKey)
	if err != nil {
		return db.CoreFile{}, nil, fmt.Errorf("storage: get blob: %w", err)
	}
	return meta, rc, nil
}

// SoftDelete marks fileID soft-deleted inside tc's tenant scope when version matches.
func (s *FileService) SoftDelete(ctx context.Context, tc txmanager.TxContext, fileID uuid.UUID, version int64) (db.CoreFile, error) {
	if s == nil || s.txm == nil {
		return db.CoreFile{}, errors.New("storage: file service is not initialized")
	}
	if ctx == nil {
		return db.CoreFile{}, errors.New("storage: nil context")
	}
	if fileID == uuid.Nil {
		return db.CoreFile{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "file_id",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	if version < 1 {
		return db.CoreFile{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "version",
			Code:    "INVALID_VALUE",
			I18NKey: "err.validation.invalid_version",
		})
	}

	var deleted db.CoreFile
	err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		var err error
		deleted, err = q.SoftDeleteFile(ctx, db.SoftDeleteFileParams{
			ID:        fileID,
			Version:   version,
			UpdatedBy: uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil},
		})
		if err == nil {
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}

		// Distinguish optimistic-locking conflict from non-existent / cross-tenant file.
		existing, getErr := q.GetFileByID(ctx, fileID)
		if getErr == nil {
			return errcontract.VersionConflict("err.concurrency.version_conflict").WithParams(map[string]string{
				"expected_version": strconv.FormatInt(existing.Version, 10),
			})
		}
		if errors.Is(getErr, pgx.ErrNoRows) {
			return errcontract.NotFound("err.file.not_found").WithCause(getErr)
		}
		return getErr
	})
	if err != nil {
		return db.CoreFile{}, err
	}
	return deleted, nil
}

func validateTxContext(tc txmanager.TxContext) error {
	if tc.TenantID == uuid.Nil {
		return errors.New("storage: tenant_id is required")
	}
	if tc.UserID == uuid.Nil {
		return errors.New("storage: user_id is required")
	}
	if err := txmanager.ValidateTraceID(tc.TraceID); err != nil {
		return err
	}
	if !tc.PrincipalType.Valid() {
		return errors.New("storage: invalid principal_type")
	}
	return nil
}
