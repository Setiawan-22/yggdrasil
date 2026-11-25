// Package vault provides tenant-isolated envelope encryption for secrets stored
// in core.vault_secrets using AES-256-GCM DEKs wrapped by a versioned KeyProvider.
package vault

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"regexp"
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
	// EnvMasterKey is the environment variable supplying versioned vault KEKs.
	EnvMasterKey = "YGG_VAULT_MASTER_KEY"

	dekSizeBytes       = 32
	gcmNonceSize       = 12
	maxPlaintextBytes  = 1 << 20 // 1 MiB
	maskedSecretBanner = "********"
)

var secretKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._:/-]{0,127}$`)

// KeyProvider defines the official driver contract for wrapping and unwrapping
// per-secret Data Encryption Keys (DEKs) with versioned Key Encryption Keys (KEKs).
type KeyProvider interface {
	CurrentVersion() int32
	WrapDEK(ctx context.Context, plaintextDEK []byte) (kekVersion int32, encryptedDEK, dekNonce []byte, err error)
	UnwrapDEK(ctx context.Context, kekVersion int32, encryptedDEK, dekNonce []byte) (plaintextDEK []byte, err error)
}

// EnvKeyProvider implements KeyProvider using AES-256-GCM KEKs loaded in memory
// from configuration or YGG_VAULT_MASTER_KEY.
type EnvKeyProvider struct {
	currentVersion int32
	keys           map[int32][dekSizeBytes]byte
}

var _ KeyProvider = (*EnvKeyProvider)(nil)

// NewEnvKeyProvider constructs an EnvKeyProvider from versioned 32-byte AES-256 KEKs.
func NewEnvKeyProvider(currentVersion int32, keys map[int32][]byte) (*EnvKeyProvider, error) {
	if currentVersion < 1 {
		return nil, errors.New("vault: current KEK version must be >= 1")
	}
	if len(keys) == 0 {
		return nil, errors.New("vault: at least one KEK is required")
	}
	if _, ok := keys[currentVersion]; !ok {
		return nil, fmt.Errorf("vault: current KEK version %d is missing from keyring", currentVersion)
	}

	copied := make(map[int32][dekSizeBytes]byte, len(keys))
	for ver, raw := range keys {
		if ver < 1 {
			return nil, fmt.Errorf("vault: invalid KEK version %d", ver)
		}
		if len(raw) != dekSizeBytes {
			return nil, fmt.Errorf("vault: KEK v%d must be %d bytes, got %d", ver, dekSizeBytes, len(raw))
		}
		var fixed [dekSizeBytes]byte
		copy(fixed[:], raw)
		copied[ver] = fixed
	}

	return &EnvKeyProvider{
		currentVersion: currentVersion,
		keys:           copied,
	}, nil
}

// NewEnvKeyProviderFromEnv parses YGG_VAULT_MASTER_KEY supporting either a single
// 32-byte key (base64, hex, or 32-char UTF-8) or versioned entries "1:<key>,2:<key>".
func NewEnvKeyProviderFromEnv() (*EnvKeyProvider, error) {
	raw := strings.TrimSpace(os.Getenv(EnvMasterKey))
	if raw == "" {
		return nil, fmt.Errorf("vault: %s is required", EnvMasterKey)
	}

	ring := make(map[int32][]byte)
	var highestVer int32

	if strings.Contains(raw, ":") {
		for entry := range strings.SplitSeq(raw, ",") {
			part := strings.TrimSpace(entry)
			if part == "" {
				continue
			}
			verStr, keyMat, ok := strings.Cut(part, ":")
			if !ok {
				return nil, fmt.Errorf("vault: malformed versioned entry in %s", EnvMasterKey)
			}
			verNum, err := strconv.ParseInt(strings.TrimSpace(verStr), 10, 32)
			if err != nil || verNum < 1 {
				return nil, fmt.Errorf("vault: invalid KEK version %q", verStr)
			}
			decoded, err := decodeMasterKeyMaterial(keyMat)
			if err != nil {
				return nil, fmt.Errorf("vault: KEK v%d: %w", verNum, err)
			}
			ver := int32(verNum)
			if _, dup := ring[ver]; dup {
				return nil, fmt.Errorf("vault: duplicate KEK version %d", ver)
			}
			ring[ver] = decoded
			if ver > highestVer {
				highestVer = ver
			}
		}
	} else {
		decoded, err := decodeMasterKeyMaterial(raw)
		if err != nil {
			return nil, err
		}
		ring[1] = decoded
		highestVer = 1
	}

	return NewEnvKeyProvider(highestVer, ring)
}

// Close zeroes KEK material retained in memory.
func (p *EnvKeyProvider) Close() {
	if p == nil {
		return
	}
	for ver, k := range p.keys {
		clear(k[:])
		p.keys[ver] = k
	}
	clear(p.keys)
}

// CurrentVersion returns the active KEK version used for wrapping new DEKs.
func (p *EnvKeyProvider) CurrentVersion() int32 {
	if p == nil {
		return 0
	}
	return p.currentVersion
}

// WrapDEK seals plaintextDEK using the active KEK version via AES-256-GCM.
func (p *EnvKeyProvider) WrapDEK(ctx context.Context, plaintextDEK []byte) (int32, []byte, []byte, error) {
	if p == nil {
		return 0, nil, nil, errors.New("vault: key provider is nil")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return 0, nil, nil, err
		}
	}
	if len(plaintextDEK) != dekSizeBytes {
		return 0, nil, nil, fmt.Errorf("vault: DEK must be %d bytes", dekSizeBytes)
	}

	kek, ok := p.keys[p.currentVersion]
	if !ok {
		return 0, nil, nil, fmt.Errorf("vault: active KEK version %d not loaded", p.currentVersion)
	}

	wrapped, nonce, err := sealAESGCM(kek[:], plaintextDEK, kekWrapAAD(p.currentVersion))
	if err != nil {
		return 0, nil, nil, fmt.Errorf("vault: wrap DEK with KEK v%d: %w", p.currentVersion, err)
	}
	return p.currentVersion, wrapped, nonce, nil
}

// UnwrapDEK decrypts encryptedDEK using the matching KEK version.
func (p *EnvKeyProvider) UnwrapDEK(ctx context.Context, kekVersion int32, encryptedDEK, dekNonce []byte) ([]byte, error) {
	if p == nil {
		return nil, errors.New("vault: key provider is nil")
	}
	if ctx != nil {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	kek, ok := p.keys[kekVersion]
	if !ok {
		return nil, fmt.Errorf("vault: KEK version %d unavailable", kekVersion)
	}

	dek, err := openAESGCM(kek[:], encryptedDEK, dekNonce, kekWrapAAD(kekVersion))
	if err != nil {
		return nil, fmt.Errorf("vault: unwrap DEK with KEK v%d: %w", kekVersion, err)
	}
	return dek, nil
}

// SecretMetadata contains non-sensitive Vault metadata returned by Put and ListMetadata.
type SecretMetadata struct {
	ID            uuid.UUID
	TenantID      uuid.UUID
	SecretKey     string
	KEKVersion    int32
	Description   string
	MaskedPreview string
	Version       int64
	CreatedAt     time.Time
	UpdatedAt     time.Time
}

// PutRequest carries inputs to encrypt and persist a tenant secret.
type PutRequest struct {
	SecretKey   string
	Description string
	Plaintext   []byte
}

// LogValue masks Plaintext if PutRequest is passed to slog.
func (r PutRequest) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("secret_key", r.SecretKey),
		slog.Int("plaintext_len", len(r.Plaintext)),
		slog.String("plaintext", "[REDACTED]"),
	)
}

// SecretValue represents a decrypted tenant secret returned by Get.
type SecretValue struct {
	Metadata  SecretMetadata
	Plaintext []byte
}

// LogValue masks Plaintext if SecretValue is passed to slog.
func (s SecretValue) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("secret_key", s.Metadata.SecretKey),
		slog.Int("kek_version", int(s.Metadata.KEKVersion)),
		slog.String("plaintext", "[REDACTED]"),
	)
}

// Service manages tenant-isolated secrets inside core.vault_secrets with envelope encryption.
type Service struct {
	txm      *txmanager.TxManager
	provider KeyProvider
	logger   *slog.Logger
}

// New constructs a vault Service backed by txm and provider.
func New(txm *txmanager.TxManager, provider KeyProvider, logger *slog.Logger) (*Service, error) {
	if txm == nil {
		return nil, errors.New("vault: txmanager is required")
	}
	if provider == nil {
		return nil, errors.New("vault: key provider is required")
	}
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &Service{
		txm:      txm,
		provider: provider,
		logger:   logger,
	}, nil
}

// Put envelope-encrypts req.Plaintext with a fresh DEK and stores it under tc's tenant RLS scope.
func (s *Service) Put(ctx context.Context, tc txmanager.TxContext, req PutRequest) (SecretMetadata, error) {
	if err := s.validateCall(ctx, tc); err != nil {
		return SecretMetadata{}, err
	}
	normKey, err := validateSecretKey(req.SecretKey)
	if err != nil {
		return SecretMetadata{}, err
	}
	if len(req.Plaintext) == 0 {
		return SecretMetadata{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "plaintext",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	if len(req.Plaintext) > maxPlaintextBytes {
		return SecretMetadata{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "plaintext",
			Code:    "MAX_LEN",
			I18NKey: "err.validation.max_len",
		})
	}

	dek := make([]byte, dekSizeBytes)
	if _, err := io.ReadFull(rand.Reader, dek); err != nil {
		return SecretMetadata{}, fmt.Errorf("vault: generate DEK: %w", err)
	}
	defer clear(dek)

	ciphertext, nonce, err := sealAESGCM(dek, req.Plaintext, secretAAD(tc.TenantID, normKey))
	if err != nil {
		return SecretMetadata{}, fmt.Errorf("vault: encrypt secret: %w", err)
	}

	kekVer, encDEK, dekNonce, err := s.provider.WrapDEK(ctx, dek)
	if err != nil {
		return SecretMetadata{}, err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return SecretMetadata{}, fmt.Errorf("vault: generate uuidv7: %w", err)
	}

	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	desc := strings.TrimSpace(req.Description)
	descNull := pgtype.Text{String: desc, Valid: desc != ""}

	var saved db.CoreVaultSecret
	if err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		saved, qErr = db.New(tx).UpsertVaultSecret(ctx, db.UpsertVaultSecretParams{
			ID:           id,
			TenantID:     tc.TenantID,
			SecretKey:    normKey,
			Ciphertext:   ciphertext,
			Nonce:        nonce,
			EncryptedDek: encDEK,
			DekNonce:     dekNonce,
			KekVersion:   kekVer,
			Description:  descNull,
			CreatedBy:    actor,
			UpdatedBy:    actor,
		})
		return qErr
	}); err != nil {
		return SecretMetadata{}, fmt.Errorf("vault: persist secret %q: %w", normKey, err)
	}

	s.logger.InfoContext(obs.WithTenantID(obs.WithTraceID(ctx, tc.TraceID), tc.TenantID.String()),
		"vault secret stored",
		"secret_key", saved.SecretKey,
		"kek_version", saved.KekVersion,
		"version", saved.Version,
	)

	return metaFromModel(saved), nil
}

// Get loads and decrypts secretKey within tc's tenant RLS scope.
func (s *Service) Get(ctx context.Context, tc txmanager.TxContext, secretKey string) (SecretValue, error) {
	if err := s.validateCall(ctx, tc); err != nil {
		return SecretValue{}, err
	}
	normKey, err := validateSecretKey(secretKey)
	if err != nil {
		return SecretValue{}, err
	}

	var row db.CoreVaultSecret
	if err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		row, qErr = db.New(tx).GetVaultSecretByKey(ctx, normKey)
		return qErr
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return SecretValue{}, errcontract.NotFound("err.vault.not_found")
		}
		return SecretValue{}, fmt.Errorf("vault: load secret %q: %w", normKey, err)
	}

	dek, err := s.provider.UnwrapDEK(ctx, row.KekVersion, row.EncryptedDek, row.DekNonce)
	if err != nil {
		return SecretValue{}, err
	}
	defer clear(dek)

	plaintext, err := openAESGCM(dek, row.Ciphertext, row.Nonce, secretAAD(row.TenantID, row.SecretKey))
	if err != nil {
		return SecretValue{}, fmt.Errorf("vault: decrypt secret %q: %w", normKey, err)
	}

	return SecretValue{
		Metadata:  metaFromModel(row),
		Plaintext: plaintext,
	}, nil
}

// ListMetadata lists active secret metadata for tc.TenantID with no cryptographic
// columns queried and masked previews only.
func (s *Service) ListMetadata(ctx context.Context, tc txmanager.TxContext) ([]SecretMetadata, error) {
	if err := s.validateCall(ctx, tc); err != nil {
		return nil, err
	}

	var rows []db.ListVaultSecretMetadataRow
	if err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListVaultSecretMetadata(ctx)
		return qErr
	}); err != nil {
		return nil, fmt.Errorf("vault: list metadata: %w", err)
	}

	out := make([]SecretMetadata, len(rows))
	for i, r := range rows {
		out[i] = SecretMetadata{
			ID:            r.ID,
			TenantID:      r.TenantID,
			SecretKey:     r.SecretKey,
			KEKVersion:    r.KekVersion,
			Description:   r.Description.String,
			MaskedPreview: maskedSecretBanner,
			Version:       r.Version,
			CreatedAt:     r.CreatedAt.Time,
			UpdatedAt:     r.UpdatedAt.Time,
		}
	}
	return out, nil
}

// Delete soft-deletes secretKey inside tc's tenant RLS scope.
func (s *Service) Delete(ctx context.Context, tc txmanager.TxContext, secretKey string) error {
	if err := s.validateCall(ctx, tc); err != nil {
		return err
	}
	normKey, err := validateSecretKey(secretKey)
	if err != nil {
		return err
	}

	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	if err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, qErr := db.New(tx).SoftDeleteVaultSecret(ctx, db.SoftDeleteVaultSecretParams{
			SecretKey: normKey,
			UpdatedBy: actor,
		})
		return qErr
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errcontract.NotFound("err.vault.not_found")
		}
		return fmt.Errorf("vault: delete secret %q: %w", normKey, err)
	}

	s.logger.InfoContext(obs.WithTenantID(obs.WithTraceID(ctx, tc.TraceID), tc.TenantID.String()),
		"vault secret deleted",
		"secret_key", normKey,
	)
	return nil
}

// RotateKEK re-wraps all active secrets encrypted under oldKEKVersion to the provider's
// CurrentVersion() without decrypting secret plaintext. Returns the count of rotated secrets.
func (s *Service) RotateKEK(ctx context.Context, tc txmanager.TxContext, oldKEKVersion int32) (int, error) {
	if err := s.validateCall(ctx, tc); err != nil {
		return 0, err
	}
	if oldKEKVersion < 1 {
		return 0, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "old_kek_version",
			Code:    "OUT_OF_RANGE",
			I18NKey: "err.validation.out_of_range",
		})
	}
	targetVersion := s.provider.CurrentVersion()
	if targetVersion == oldKEKVersion {
		return 0, nil
	}

	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	rotated := 0

	if err := s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		rows, err := q.ListVaultSecretsByKEKVersion(ctx, oldKEKVersion)
		if err != nil {
			return err
		}
		for _, row := range rows {
			dek, unwrapErr := s.provider.UnwrapDEK(ctx, row.KekVersion, row.EncryptedDek, row.DekNonce)
			if unwrapErr != nil {
				return unwrapErr
			}
			newVer, newEncDEK, newDEKNonce, wrapErr := s.provider.WrapDEK(ctx, dek)
			clear(dek)
			if wrapErr != nil {
				return wrapErr
			}

			if _, upErr := q.UpdateVaultSecretWrappedDEK(ctx, db.UpdateVaultSecretWrappedDEKParams{
				ID:           row.ID,
				Version:      row.Version,
				EncryptedDek: newEncDEK,
				DekNonce:     newDEKNonce,
				KekVersion:   newVer,
				UpdatedBy:    actor,
			}); upErr != nil {
				if errors.Is(upErr, pgx.ErrNoRows) {
					return errcontract.VersionConflict("err.concurrency.version_conflict")
				}
				return upErr
			}
			rotated++
		}
		return nil
	}); err != nil {
		return 0, fmt.Errorf("vault: rotate kek v%d -> v%d: %w", oldKEKVersion, targetVersion, err)
	}

	s.logger.InfoContext(obs.WithTenantID(obs.WithTraceID(ctx, tc.TraceID), tc.TenantID.String()),
		"vault kek rotated",
		"from_kek_version", oldKEKVersion,
		"to_kek_version", targetVersion,
		"rotated_count", rotated,
	)
	return rotated, nil
}

func (s *Service) validateCall(ctx context.Context, tc txmanager.TxContext) error {
	if s == nil || s.txm == nil || s.provider == nil {
		return errors.New("vault: service is not initialized")
	}
	if ctx == nil {
		return errors.New("vault: nil context")
	}
	if tc.TenantID == uuid.Nil {
		return errors.New("vault: tenant_id is required")
	}
	return nil
}

func validateSecretKey(raw string) (string, error) {
	norm := strings.TrimSpace(raw)
	if !secretKeyPattern.MatchString(norm) {
		return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "secret_key",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.vault.invalid_secret_key",
		})
	}
	return norm, nil
}

func sealAESGCM(key, plaintext, aad []byte) ([]byte, []byte, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, nil, err
	}
	nonce := make([]byte, gcmNonceSize)
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return nil, nil, err
	}
	ciphertext := gcm.Seal(nil, nonce, plaintext, aad)
	return ciphertext, nonce, nil
}

func openAESGCM(key, ciphertext, nonce, aad []byte) ([]byte, error) {
	if len(nonce) != gcmNonceSize {
		return nil, fmt.Errorf("invalid GCM nonce length %d", len(nonce))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return gcm.Open(nil, nonce, ciphertext, aad)
}

func secretAAD(tenantID uuid.UUID, secretKey string) []byte {
	return []byte(tenantID.String() + ":" + secretKey)
}

func kekWrapAAD(kekVersion int32) []byte {
	return []byte("ygg.vault.dek.v" + strconv.Itoa(int(kekVersion)))
}

func metaFromModel(m db.CoreVaultSecret) SecretMetadata {
	return SecretMetadata{
		ID:            m.ID,
		TenantID:      m.TenantID,
		SecretKey:     m.SecretKey,
		KEKVersion:    m.KekVersion,
		Description:   m.Description.String,
		MaskedPreview: maskedSecretBanner,
		Version:       m.Version,
		CreatedAt:     m.CreatedAt.Time,
		UpdatedAt:     m.UpdatedAt.Time,
	}
}

func decodeMasterKeyMaterial(raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, errors.New("vault: empty master key material")
	}
	if len(trimmed) == dekSizeBytes {
		return []byte(trimmed), nil
	}
	if len(trimmed) == dekSizeBytes*2 {
		if b, err := hex.DecodeString(trimmed); err == nil && len(b) == dekSizeBytes {
			return b, nil
		}
	}
	if b, err := base64.StdEncoding.DecodeString(trimmed); err == nil && len(b) == dekSizeBytes {
		return b, nil
	}
	if b, err := base64.RawStdEncoding.DecodeString(trimmed); err == nil && len(b) == dekSizeBytes {
		return b, nil
	}
	return nil, fmt.Errorf("vault: master key must decode to %d bytes", dekSizeBytes)
}
