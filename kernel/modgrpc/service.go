// Package modgrpc implements K10 out-of-process gRPC/ConnectRPC external module
// registration, anti-SSRF endpoint validation, health probing, and status control.
package modgrpc

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/vault"
	"github.com/Setiawan-22/yggdrasil/kernel/webhook"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const defaultProbeTimeout = 5 * time.Second

var systemActorID = uuid.MustParse("00000000-0000-0000-0000-000000000001")

// ServiceConfig configures K10 external module registry & health probing.
type ServiceConfig struct {
	TxManager             *txmanager.TxManager
	KeyProvider           vault.KeyProvider
	Cedar                 *iam.CedarEngine
	HTTPClient            *http.Client
	AllowPrivateEndpoints bool
	Logger                *slog.Logger
}

// Service manages out-of-process gRPC/ConnectRPC external modules.
type Service struct {
	txManager             *txmanager.TxManager
	keyProvider           vault.KeyProvider
	cedar                 *iam.CedarEngine
	httpClient            *http.Client
	allowPrivateEndpoints bool
	logger                *slog.Logger
}

// NewService validates cfg and initializes a modgrpc Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("modgrpc: txmanager is required")
	}
	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("modgrpc: initialize default cedar engine: %w", err)
		}
	}
	client := cfg.HTTPClient
	if client == nil {
		client = webhook.SafeHTTPClient(defaultProbeTimeout, cfg.AllowPrivateEndpoints)
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &Service{
		txManager:             cfg.TxManager,
		keyProvider:           cfg.KeyProvider,
		cedar:                 cedarEng,
		httpClient:            client,
		allowPrivateEndpoints: cfg.AllowPrivateEndpoints,
		logger:                logger,
	}, nil
}

// RegisterModule registers or updates an out-of-process external module after anti-SSRF URL validation.
func (s *Service) RegisterModule(ctx context.Context, traceID string, actorID uuid.UUID, moduleKey, displayName, endpointURL string, capabilities []string, authSecret string) (db.CoreExternalModule, error) {
	if err := webhook.ValidateTargetURL(endpointURL, s.allowPrivateEndpoints); err != nil {
		return db.CoreExternalModule{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "endpoint_url", Code: "INVALID_ENDPOINT_URL", I18NKey: "err.modgrpc.invalid_endpoint_url",
		})
	}
	if actorID == uuid.Nil {
		actorID = systemActorID
	}

	var secretBytes []byte
	if trimmed := strings.TrimSpace(authSecret); trimmed != "" {
		enc, encErr := encryptModuleSecret(ctx, s.keyProvider, strings.TrimSpace(moduleKey), trimmed)
		if encErr != nil {
			return db.CoreExternalModule{}, encErr
		}
		secretBytes = enc
	}

	caps := make([]string, 0, len(capabilities))
	for _, c := range capabilities {
		if t := strings.TrimSpace(c); t != "" {
			caps = append(caps, t)
		}
	}

	var out db.CoreExternalModule
	err := s.txManager.WithinSystemTx(ctx, traceID, actorID, func(tx pgx.Tx) error {
		id, idErr := uuid.NewV7()
		if idErr != nil {
			return idErr
		}
		row, qErr := db.New(tx).UpsertExternalModule(ctx, db.UpsertExternalModuleParams{
			ID:                   id,
			ModuleKey:            strings.TrimSpace(moduleKey),
			DisplayName:          strings.TrimSpace(displayName),
			EndpointUrl:          strings.TrimSpace(endpointURL),
			Capabilities:         caps,
			AuthSecretCiphertext: secretBytes,
		})
		if qErr != nil {
			return qErr
		}
		out = row
		return nil
	})
	return out, err
}

// ListModules lists registered external modules.
func (s *Service) ListModules(ctx context.Context, traceID string, actorID uuid.UUID) ([]db.CoreExternalModule, error) {
	if actorID == uuid.Nil {
		actorID = systemActorID
	}
	var out []db.CoreExternalModule
	err := s.txManager.WithinSystemTx(ctx, traceID, actorID, func(tx pgx.Tx) error {
		rows, qErr := db.New(tx).ListExternalModules(ctx)
		if qErr != nil {
			return qErr
		}
		out = rows
		return nil
	})
	return out, err
}

// CheckHealth probes the module's /healthz endpoint and updates its recorded health status.
func (s *Service) CheckHealth(ctx context.Context, traceID string, actorID, moduleID uuid.UUID) (db.CoreExternalModule, bool, error) {
	if moduleID == uuid.Nil {
		return db.CoreExternalModule{}, false, errcontract.ValidationFailed("err.validation.failed")
	}
	if actorID == uuid.Nil {
		actorID = systemActorID
	}

	var mod db.CoreExternalModule
	if err := s.txManager.WithinSystemTx(ctx, traceID, actorID, func(tx pgx.Tx) error {
		row, qErr := db.New(tx).GetExternalModuleByID(ctx, moduleID)
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.modgrpc.not_found")
			}
			return qErr
		}
		mod = row
		return nil
	}); err != nil {
		return db.CoreExternalModule{}, false, err
	}

	probeURL := strings.TrimRight(mod.EndpointUrl, "/") + "/healthz"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, probeURL, nil)
	if err != nil {
		return db.CoreExternalModule{}, false, err
	}

	healthy := false
	status := "unhealthy"
	healthErr := ""

	resp, doErr := s.httpClient.Do(req)
	if doErr != nil {
		healthErr = doErr.Error()
	} else {
		_ = resp.Body.Close()
		if resp.StatusCode >= 200 && resp.StatusCode < 300 {
			healthy = true
			status = "active"
		} else {
			healthErr = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
	}

	var updated db.CoreExternalModule
	if err := s.txManager.WithinSystemTx(ctx, traceID, actorID, func(tx pgx.Tx) error {
		row, uErr := db.New(tx).UpdateExternalModuleHealth(ctx, db.UpdateExternalModuleHealthParams{
			ID:              moduleID,
			Status:          status,
			LastHealthError: pgtype.Text{String: healthErr, Valid: healthErr != ""},
		})
		if uErr != nil {
			return uErr
		}
		updated = row
		return nil
	}); err != nil {
		return db.CoreExternalModule{}, false, err
	}
	return updated, healthy, nil
}

// SetStatus enables or disables a registered external module without restarting the engine.
func (s *Service) SetStatus(ctx context.Context, traceID string, actorID, moduleID uuid.UUID, status string) (db.CoreExternalModule, error) {
	if moduleID == uuid.Nil {
		return db.CoreExternalModule{}, errcontract.ValidationFailed("err.validation.failed")
	}
	if actorID == uuid.Nil {
		actorID = systemActorID
	}
	var out db.CoreExternalModule
	err := s.txManager.WithinSystemTx(ctx, traceID, actorID, func(tx pgx.Tx) error {
		row, qErr := db.New(tx).SetExternalModuleStatus(ctx, db.SetExternalModuleStatusParams{
			ID:     moduleID,
			Status: strings.TrimSpace(status),
		})
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.modgrpc.not_found")
			}
			return qErr
		}
		out = row
		return nil
	})
	return out, err
}

type encryptedSecretEnvelope struct {
	KEKVersion   int32  `json:"kek_version"`
	EncryptedDEK []byte `json:"encrypted_dek"`
	DEKNonce     []byte `json:"dek_nonce"`
	DataNonce    []byte `json:"data_nonce"`
	Ciphertext   []byte `json:"ciphertext"`
}

func encryptModuleSecret(ctx context.Context, kp vault.KeyProvider, moduleKey, plaintext string) ([]byte, error) {
	if kp == nil {
		return nil, errors.New("modgrpc: key provider is required to store auth secret")
	}
	dek := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, dek); err != nil {
		return nil, fmt.Errorf("modgrpc: generate DEK: %w", err)
	}
	defer clear(dek)

	kekVersion, encryptedDEK, dekNonce, err := kp.WrapDEK(ctx, dek)
	if err != nil {
		return nil, fmt.Errorf("modgrpc: wrap DEK: %w", err)
	}

	block, err := aes.NewCipher(dek)
	if err != nil {
		return nil, fmt.Errorf("modgrpc: aes cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("modgrpc: gcm: %w", err)
	}
	dataNonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, dataNonce); err != nil {
		return nil, fmt.Errorf("modgrpc: nonce: %w", err)
	}
	ciphertext := aead.Seal(nil, dataNonce, []byte(plaintext), []byte("modgrpc:"+moduleKey))

	return json.Marshal(encryptedSecretEnvelope{
		KEKVersion:   kekVersion,
		EncryptedDEK: encryptedDEK,
		DEKNonce:     dekNonce,
		DataNonce:    dataNonce,
		Ciphertext:   ciphertext,
	})
}
