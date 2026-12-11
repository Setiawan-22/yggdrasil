// Package privacy implements K6 UU PDP compliance: per-subject PII envelope
// encryption, cryptographic erasure (crypto-shredding), retention policies,
// and asynchronous erasure workflows over TxManager and River.
package privacy

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/vault"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
)

const (
	// JobKindErasureExecute identifies the River job that executes an approved UU PDP erasure request.
	JobKindErasureExecute = "core.privacy.erasure.execute"

	dekSizeBytes     = 32
	gcmNonceSize     = 12
	defaultListLimit = int32(50)
)

// ErrSubjectShredded is returned when PII encryption/decryption is attempted for a crypto-shredded subject.
var ErrSubjectShredded = errors.New("privacy: subject key has been crypto-shredded")

// EntityEraser allows domain modules to run custom anonymization/purge logic
// during erasure execution inside the same TxManager transaction.
type EntityEraser func(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, req db.CoreErasureRequest) error

// ErasureJobArgs defines the River job payload for asynchronous erasure execution.
type ErasureJobArgs struct {
	TenantID  uuid.UUID `json:"tenant_id"`
	RequestID uuid.UUID `json:"request_id"`
	TraceID   string    `json:"trace_id,omitempty"`
}

// Kind implements river.JobArgs.
func (ErasureJobArgs) Kind() string {
	return JobKindErasureExecute
}

// ServiceConfig configures K6 privacy, retention, and crypto-shredding services.
type ServiceConfig struct {
	TxManager   *txmanager.TxManager
	KeyProvider vault.KeyProvider
	Jobs        *jobs.Service
	Cedar       *iam.CedarEngine
	JobQueue    string
	Logger      *slog.Logger
	Now         func() time.Time
}

// Service manages PII envelope encryption, crypto-shredding, retention policies, and erasure requests.
type Service struct {
	txManager   *txmanager.TxManager
	keyProvider vault.KeyProvider
	jobs        *jobs.Service
	cedar       *iam.CedarEngine
	jobQueue    string
	logger      *slog.Logger
	nowFn       func() time.Time

	mu      sync.RWMutex
	erasers map[string]EntityEraser
}

// NewService validates cfg and initializes a K6 privacy Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("privacy: txmanager is required")
	}
	if cfg.KeyProvider == nil {
		return nil, errors.New("privacy: key provider is required")
	}
	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("privacy: initialize default cedar engine: %w", err)
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Service{
		txManager:   cfg.TxManager,
		keyProvider: cfg.KeyProvider,
		jobs:        cfg.Jobs,
		cedar:       cedarEng,
		jobQueue:    strings.TrimSpace(cfg.JobQueue),
		logger:      logger,
		nowFn:       nowFn,
		erasers:     make(map[string]EntityEraser),
	}, nil
}

// RegisterEraser attaches an optional domain cleanup callback for a subject_type.
func (s *Service) RegisterEraser(subjectType string, fn EntityEraser) {
	if s == nil || fn == nil {
		return
	}
	key := strings.TrimSpace(subjectType)
	if key == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.erasers[key] = fn
}

// RegisterWorkers registers the asynchronous UU PDP erasure worker with River.
func (s *Service) RegisterWorkers(jobSvc *jobs.Service) error {
	if jobSvc == nil {
		return nil
	}
	return jobs.RegisterWorker(jobSvc, &erasureWorker{svc: s})
}

// EncryptPII encrypts plaintext for (subjectType, subjectID, fieldName) using a
// per-subject AES-256-GCM DEK wrapped by the configured vault.KeyProvider.
func (s *Service) EncryptPII(ctx context.Context, tc txmanager.TxContext, subjectType string, subjectID uuid.UUID, fieldName string, plaintext []byte) ([]byte, error) {
	if err := validateSubject(subjectType, subjectID); err != nil {
		return nil, err
	}
	st := strings.TrimSpace(subjectType)

	var dek []byte
	defer func() { clear(dek) }()

	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		row, qErr := q.GetPIIKeyRingBySubject(ctx, db.GetPIIKeyRingBySubjectParams{
			TenantID:    tc.TenantID,
			SubjectType: st,
			SubjectID:   subjectID,
		})
		if qErr == nil {
			if row.ShreddedAt.Valid || len(row.WrappedDekCiphertext) == 0 {
				return errcontract.PermissionDenied("err.privacy.subject_shredded")
			}
			unwrapped, uErr := s.keyProvider.UnwrapDEK(ctx, row.KeyVersion, row.WrappedDekCiphertext, row.DekNonce)
			if uErr != nil {
				return fmt.Errorf("privacy: unwrap subject dek: %w", uErr)
			}
			dek = unwrapped
			return nil
		}
		if !errors.Is(qErr, pgx.ErrNoRows) {
			return qErr
		}

		newDEK := make([]byte, dekSizeBytes)
		if _, rErr := io.ReadFull(rand.Reader, newDEK); rErr != nil {
			clear(newDEK)
			return fmt.Errorf("privacy: generate subject dek: %w", rErr)
		}
		kekVer, wrapped, nonce, wErr := s.keyProvider.WrapDEK(ctx, newDEK)
		if wErr != nil {
			clear(newDEK)
			return fmt.Errorf("privacy: wrap subject dek: %w", wErr)
		}
		ringID, idErr := uuid.NewV7()
		if idErr != nil {
			clear(newDEK)
			return idErr
		}
		if _, cErr := q.CreatePIIKeyRing(ctx, db.CreatePIIKeyRingParams{
			ID:                   ringID,
			TenantID:             tc.TenantID,
			SubjectType:          st,
			SubjectID:            subjectID,
			KeyVersion:           kekVer,
			WrappedDekCiphertext: wrapped,
			DekNonce:             nonce,
		}); cErr != nil {
			clear(newDEK)
			return cErr
		}
		dek = newDEK
		return nil
	})
	if err != nil {
		return nil, err
	}

	return sealWithDEK(dek, piiAAD(tc.TenantID, st, subjectID, fieldName), plaintext)
}

// DecryptPII decrypts a sealed PII payload for (subjectType, subjectID, fieldName).
// Returns ErrSubjectShredded (wrapped in NotFound) if the subject key was shredded.
func (s *Service) DecryptPII(ctx context.Context, tc txmanager.TxContext, subjectType string, subjectID uuid.UUID, fieldName string, sealed []byte) ([]byte, error) {
	if err := validateSubject(subjectType, subjectID); err != nil {
		return nil, err
	}
	if len(sealed) <= gcmNonceSize {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	st := strings.TrimSpace(subjectType)

	var dek []byte
	defer func() { clear(dek) }()

	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		row, qErr := db.New(tx).GetPIIKeyRingBySubject(ctx, db.GetPIIKeyRingBySubjectParams{
			TenantID:    tc.TenantID,
			SubjectType: st,
			SubjectID:   subjectID,
		})
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return fmt.Errorf("%w: not found", ErrSubjectShredded)
			}
			return qErr
		}
		if row.ShreddedAt.Valid || len(row.WrappedDekCiphertext) == 0 {
			return ErrSubjectShredded
		}
		unwrapped, uErr := s.keyProvider.UnwrapDEK(ctx, row.KeyVersion, row.WrappedDekCiphertext, row.DekNonce)
		if uErr != nil {
			return fmt.Errorf("privacy: unwrap subject dek: %w", uErr)
		}
		dek = unwrapped
		return nil
	})
	if err != nil {
		return nil, err
	}

	return openWithDEK(dek, piiAAD(tc.TenantID, st, subjectID, fieldName), sealed)
}

// CryptoShredSubject permanently destroys the wrapped DEK for (subjectType, subjectID)
// so any encrypted PII bound to that subject can never be decrypted again.
func (s *Service) CryptoShredSubject(ctx context.Context, tc txmanager.TxContext, subjectType string, subjectID uuid.UUID) (time.Time, error) {
	if err := validateSubject(subjectType, subjectID); err != nil {
		return time.Time{}, err
	}
	st := strings.TrimSpace(subjectType)
	var shreddedAt time.Time

	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		row, qErr := q.ShredPIIKeyRing(ctx, db.ShredPIIKeyRingParams{
			TenantID:    tc.TenantID,
			SubjectType: st,
			SubjectID:   subjectID,
		})
		if qErr == nil {
			shreddedAt = row.ShreddedAt.Time
			return nil
		}
		if !errors.Is(qErr, pgx.ErrNoRows) {
			return qErr
		}

		// Tombstone non-existent key ring so future encryption for this subject is blocked.
		ringID, idErr := uuid.NewV7()
		if idErr != nil {
			return idErr
		}
		if _, cErr := q.CreatePIIKeyRing(ctx, db.CreatePIIKeyRingParams{
			ID:                   ringID,
			TenantID:             tc.TenantID,
			SubjectType:          st,
			SubjectID:            subjectID,
			KeyVersion:           s.keyProvider.CurrentVersion(),
			WrappedDekCiphertext: []byte{},
			DekNonce:             []byte{},
		}); cErr != nil {
			return cErr
		}
		shredRow, sErr := q.ShredPIIKeyRing(ctx, db.ShredPIIKeyRingParams{
			TenantID:    tc.TenantID,
			SubjectType: st,
			SubjectID:   subjectID,
		})
		if sErr != nil {
			return sErr
		}
		shreddedAt = shredRow.ShreddedAt.Time
		return nil
	})
	if err != nil {
		return time.Time{}, err
	}
	return shreddedAt, nil
}

// UpsertRetentionPolicy creates or updates a tenant data retention policy.
func (s *Service) UpsertRetentionPolicy(ctx context.Context, tc txmanager.TxContext, entityType string, retentionDays int32, action string, isActive bool) (db.CoreDataRetentionPolicy, error) {
	et := strings.TrimSpace(entityType)
	act := strings.TrimSpace(action)
	if et == "" || retentionDays < 1 {
		return db.CoreDataRetentionPolicy{}, errcontract.ValidationFailed("err.validation.failed")
	}
	var out db.CoreDataRetentionPolicy
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		id, idErr := uuid.NewV7()
		if idErr != nil {
			return idErr
		}
		row, qErr := db.New(tx).UpsertRetentionPolicy(ctx, db.UpsertRetentionPolicyParams{
			ID:            id,
			TenantID:      tc.TenantID,
			EntityType:    et,
			RetentionDays: retentionDays,
			Action:        act,
			IsActive:      isActive,
		})
		if qErr != nil {
			return qErr
		}
		out = row
		return nil
	})
	return out, err
}

// ListRetentionPolicies lists retention policies for the caller's tenant.
func (s *Service) ListRetentionPolicies(ctx context.Context, tc txmanager.TxContext) ([]db.CoreDataRetentionPolicy, error) {
	var out []db.CoreDataRetentionPolicy
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		rows, qErr := db.New(tx).ListRetentionPolicies(ctx, tc.TenantID)
		if qErr != nil {
			return qErr
		}
		out = rows
		return nil
	})
	return out, err
}

// RequestErasure creates a pending UU PDP erasure request.
func (s *Service) RequestErasure(ctx context.Context, tc txmanager.TxContext, subjectType string, subjectID uuid.UUID, reason string) (db.CoreErasureRequest, error) {
	if err := validateSubject(subjectType, subjectID); err != nil {
		return db.CoreErasureRequest{}, err
	}
	var out db.CoreErasureRequest
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		id, idErr := uuid.NewV7()
		if idErr != nil {
			return idErr
		}
		row, qErr := db.New(tx).CreateErasureRequest(ctx, db.CreateErasureRequestParams{
			ID:          id,
			TenantID:    tc.TenantID,
			SubjectType: strings.TrimSpace(subjectType),
			SubjectID:   subjectID,
			Reason:      strings.TrimSpace(reason),
			RequestedBy: uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil},
		})
		if qErr != nil {
			return qErr
		}
		out = row
		return nil
	})
	return out, err
}

// ApproveErasure approves a pending erasure request and enqueues asynchronous execution.
func (s *Service) ApproveErasure(ctx context.Context, tc txmanager.TxContext, requestID uuid.UUID) (db.CoreErasureRequest, error) {
	if requestID == uuid.Nil {
		return db.CoreErasureRequest{}, errcontract.ValidationFailed("err.validation.failed")
	}
	var out db.CoreErasureRequest
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		existing, gErr := q.GetErasureRequestByID(ctx, requestID)
		if gErr != nil {
			if errors.Is(gErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.privacy.erasure_not_found")
			}
			return gErr
		}
		if existing.Status != "pending" {
			return errcontract.VersionConflict("err.privacy.erasure_not_pending")
		}
		updated, uErr := q.ApproveErasureRequest(ctx, db.ApproveErasureRequestParams{
			ID:         requestID,
			ApprovedBy: uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil},
		})
		if uErr != nil {
			return uErr
		}
		out = updated

		if s.jobs != nil {
			queue := s.jobQueue
			if queue == "" {
				queue = river.QueueDefault
			}
			if _, jErr := s.jobs.EnqueueTx(ctx, tx, ErasureJobArgs{
				TenantID:  tc.TenantID,
				RequestID: updated.ID,
				TraceID:   tc.TraceID,
			}, &river.InsertOpts{Queue: queue}); jErr != nil {
				return jErr
			}
		}
		return nil
	})
	return out, err
}

// ListErasureRequests lists UU PDP erasure requests for the caller's tenant.
func (s *Service) ListErasureRequests(ctx context.Context, tc txmanager.TxContext, status string, limit int32) ([]db.CoreErasureRequest, error) {
	if limit <= 0 {
		limit = defaultListLimit
	}
	var out []db.CoreErasureRequest
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		rows, qErr := db.New(tx).ListErasureRequests(ctx, db.ListErasureRequestsParams{
			TenantID:     tc.TenantID,
			StatusFilter: strings.TrimSpace(status),
			RowLimit:     limit,
		})
		if qErr != nil {
			return qErr
		}
		out = rows
		return nil
	})
	return out, err
}

type erasureWorker struct {
	river.WorkerDefaults[ErasureJobArgs]
	svc *Service
}

func (w *erasureWorker) Work(ctx context.Context, job *river.Job[ErasureJobArgs]) error {
	if w == nil || w.svc == nil {
		return errors.New("privacy: erasure worker service is nil")
	}
	args := job.Args
	tc := txmanager.TxContext{
		TenantID:      args.TenantID,
		UserID:        uuid.MustParse("00000000-0000-0000-0000-000000000001"),
		PrincipalType: txmanager.PrincipalSystem,
		TraceID:       args.TraceID,
	}

	var req db.CoreErasureRequest
	if err := w.svc.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		row, err := db.New(tx).MarkErasureRequestProcessing(ctx, args.RequestID)
		if err != nil {
			return err
		}
		req = row
		return nil
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}

	if _, err := w.svc.CryptoShredSubject(ctx, tc, req.SubjectType, req.SubjectID); err != nil {
		_ = w.failRequest(ctx, tc, req.ID, err.Error())
		return err
	}

	w.svc.mu.RLock()
	eraser := w.svc.erasers[req.SubjectType]
	w.svc.mu.RUnlock()

	if err := w.svc.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		if eraser != nil {
			if eErr := eraser(ctx, tx, tc, req); eErr != nil {
				return eErr
			}
		}
		_, cErr := db.New(tx).CompleteErasureRequest(ctx, req.ID)
		return cErr
	}); err != nil {
		_ = w.failRequest(ctx, tc, req.ID, err.Error())
		return err
	}
	return nil
}

func (w *erasureWorker) failRequest(ctx context.Context, tc txmanager.TxContext, reqID uuid.UUID, msg string) error {
	return w.svc.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, err := db.New(tx).FailErasureRequest(ctx, db.FailErasureRequestParams{
			ID:           reqID,
			ErrorMessage: pgtype.Text{String: msg, Valid: msg != ""},
		})
		return err
	})
}

func validateSubject(subjectType string, subjectID uuid.UUID) error {
	if strings.TrimSpace(subjectType) == "" {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "subject_type", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	if subjectID == uuid.Nil {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "subject_id", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	return nil
}

func piiAAD(tenantID uuid.UUID, subjectType string, subjectID uuid.UUID, fieldName string) []byte {
	return []byte(fmt.Sprintf("%s|%s|%s|%s", tenantID.String(), subjectType, subjectID.String(), strings.TrimSpace(fieldName)))
}

func sealWithDEK(dek, aad, plaintext []byte) ([]byte, error) {
	block, err := aes.NewCipher(dek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	nonce := make([]byte, gcmNonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, err
	}
	ciphertext := gcm.Seal(nil, nonce, plaintext, aad)
	out := make([]byte, 0, len(nonce)+len(ciphertext))
	out = append(out, nonce...)
	out = append(out, ciphertext...)
	return out, nil
}

func openWithDEK(dek, aad, sealed []byte) ([]byte, error) {
	if len(sealed) <= gcmNonceSize {
		return nil, errors.New("privacy: invalid sealed payload")
	}
	block, err := aes.NewCipher(dek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, sealed[:gcmNonceSize], sealed[gcmNonceSize:], aad)
}
