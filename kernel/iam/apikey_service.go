package iam

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var _ iamv1connect.IAMServiceHandler = (*IAMService)(nil)

// IAMServiceConfig configures ServiceAccount and API Key management (IAMService).
type IAMServiceConfig struct {
	TxManager *txmanager.TxManager
	Cedar     *CedarEngine
	Validator protovalidate.Validator
	Logger    *slog.Logger
	Now       func() time.Time
}

// IAMService implements iamv1connect.IAMServiceHandler for managing tenant-scoped
// ServiceAccounts and SHA-256 hashed API Keys (`ygg_live_...`).
// It satisfies app.Module structurally without importing kernel/app.
type IAMService struct {
	txManager *txmanager.TxManager
	cedar     *CedarEngine
	validator protovalidate.Validator
	logger    *slog.Logger
	nowFn     func() time.Time
}

// NewIAMService constructs a validated IAMService handler.
func NewIAMService(cfg IAMServiceConfig) (*IAMService, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("iam: txmanager is required")
	}
	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = NewCedarEngine(DefaultCorePolicies(), WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("iam: initialize default cedar engine: %w", err)
		}
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, fmt.Errorf("iam: initialize protovalidate: %w", err)
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &IAMService{
		txManager: cfg.TxManager,
		cedar:     cedarEng,
		validator: validator,
		logger:    logger,
		nowFn:     nowFn,
	}, nil
}

// Name implements app.Module.
func (s *IAMService) Name() string {
	return "kernel.iam.keys"
}

// RegisterRoutes mounts IAMService on the shared ConnectRPC server.
func (s *IAMService) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("iam: connect server is required")
	}
	iamv1connect.RegisterIAMServiceHandler(rpc, s)
	return nil
}

// Start implements app.Module.
func (s *IAMService) Start(context.Context) error { return nil }

// Stop implements app.Module.
func (s *IAMService) Stop(context.Context) error { return nil }

// CreateServiceAccount creates a tenant-scoped ServiceAccount inside TxManager RLS.
func (s *IAMService) CreateServiceAccount(ctx context.Context, req *iamv1.CreateServiceAccountRequest) (*iamv1.CreateServiceAccountResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p, traceID, err := s.authorizeTenantAction(ctx, "core.iam.api_keys.manage")
	if err != nil {
		return nil, err
	}

	name := strings.TrimSpace(req.GetName())
	if name == "" {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "name",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	saID, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("iam: generate service account id: %w", err)
	}

	desc := strings.TrimSpace(req.GetDescription())
	roles := normalizeUniqueStrings(req.GetRoles())
	actor := uuid.NullUUID{UUID: p.UserID, Valid: p.UserID != uuid.Nil}

	var saved db.CoreServiceAccount
	if err := s.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		var qErr error
		saved, qErr = db.New(tx).CreateServiceAccount(ctx, db.CreateServiceAccountParams{
			ID:          saID,
			TenantID:    p.TenantID,
			Name:        name,
			Description: pgtype.Text{String: desc, Valid: desc != ""},
			Roles:       roles,
			IsActive:    true,
			CreatedBy:   actor,
			UpdatedBy:   actor,
		})
		return qErr
	}); err != nil {
		return nil, err
	}

	return &iamv1.CreateServiceAccountResponse{
		ServiceAccount: serviceAccountToProto(saved),
	}, nil
}

// ListServiceAccounts lists active ServiceAccounts for the caller's tenant.
func (s *IAMService) ListServiceAccounts(ctx context.Context, req *iamv1.ListServiceAccountsRequest) (*iamv1.ListServiceAccountsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p, traceID, err := s.authorizeTenantAction(ctx, "core.iam.api_keys.read")
	if err != nil {
		return nil, err
	}

	var rows []db.CoreServiceAccount
	if err := s.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListServiceAccounts(ctx)
		return qErr
	}); err != nil {
		return nil, err
	}

	items := make([]*iamv1.ServiceAccountInfo, len(rows))
	for i, r := range rows {
		items[i] = serviceAccountToProto(r)
	}
	return &iamv1.ListServiceAccountsResponse{Items: items}, nil
}

// CreateAPIKey mints a scoped `ygg_live_...` API key, stores only its SHA-256 hash
// inside PostgreSQL RLS, and returns plaintext_key strictly once in the response.
func (s *IAMService) CreateAPIKey(ctx context.Context, req *iamv1.CreateAPIKeyRequest) (*iamv1.CreateAPIKeyResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p, traceID, err := s.authorizeTenantAction(ctx, "core.iam.api_keys.manage")
	if err != nil {
		return nil, err
	}

	saID, err := uuid.Parse(strings.TrimSpace(req.GetServiceAccountId()))
	if err != nil || saID == uuid.Nil {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "service_account_id",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.validation.uuid",
		})
	}

	scopes := normalizeUniqueStrings(req.GetScopes())
	if len(scopes) == 0 {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "scopes",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	rawKey, keyPrefix, keyHash, err := NewAPIKey("live")
	if err != nil {
		return nil, fmt.Errorf("iam: mint api key: %w", err)
	}
	keyID, err := uuid.NewV7()
	if err != nil {
		return nil, fmt.Errorf("iam: generate api key id: %w", err)
	}

	var expiresAt pgtype.Timestamptz
	if days := req.GetExpiresInDays(); days > 0 {
		expiresAt = pgtype.Timestamptz{
			Time:  s.nowFn().UTC().Add(time.Duration(days) * 24 * time.Hour),
			Valid: true,
		}
	}

	keyName := strings.TrimSpace(req.GetName())
	actor := uuid.NullUUID{UUID: p.UserID, Valid: p.UserID != uuid.Nil}

	var (
		created db.CoreApiKey
		sa      db.CoreServiceAccount
	)
	if err := s.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		q := db.New(tx)
		var qErr error
		sa, qErr = q.GetServiceAccountByID(ctx, saID)
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.service_account.not_found")
			}
			return qErr
		}
		if !sa.IsActive {
			return errcontract.InvalidStateTransition("err.service_account.inactive")
		}
		created, qErr = q.CreateAPIKey(ctx, db.CreateAPIKeyParams{
			ID:               keyID,
			TenantID:         p.TenantID,
			ServiceAccountID: saID,
			Name:             keyName,
			KeyPrefix:        keyPrefix,
			KeyHash:          keyHash,
			Scopes:           scopes,
			ExpiresAt:        expiresAt,
			CreatedBy:        actor,
		})
		return qErr
	}); err != nil {
		return nil, err
	}

	// Never log plaintext key or SHA-256 key_hash.
	s.logger.InfoContext(obs.WithTenantID(obs.WithTraceID(ctx, traceID), p.TenantID.String()),
		"iam api key issued",
		"api_key_id", created.ID.String(),
		"service_account_id", sa.ID.String(),
		"key_prefix", created.KeyPrefix,
		"scopes", created.Scopes,
	)

	info := &iamv1.APIKeyInfo{
		Id:                 created.ID.String(),
		TenantId:           created.TenantID.String(),
		ServiceAccountId:   created.ServiceAccountID.String(),
		ServiceAccountName: sa.Name,
		Name:               created.Name,
		KeyPrefix:          created.KeyPrefix,
		Scopes:             created.Scopes,
		ExpiresAt:          nullTS(created.ExpiresAt),
		LastUsedAt:         nullTS(created.LastUsedAt),
		RevokedAt:          nullTS(created.RevokedAt),
		CreatedAt:          nullTS(created.CreatedAt),
	}
	return &iamv1.CreateAPIKeyResponse{
		ApiKey:       info,
		PlaintextKey: rawKey,
	}, nil
}

// ListAPIKeys returns API key metadata (never plaintext or hash) within the caller's tenant.
func (s *IAMService) ListAPIKeys(ctx context.Context, req *iamv1.ListAPIKeysRequest) (*iamv1.ListAPIKeysResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p, traceID, err := s.authorizeTenantAction(ctx, "core.iam.api_keys.read")
	if err != nil {
		return nil, err
	}

	var saFilter uuid.NullUUID
	if raw := strings.TrimSpace(req.GetServiceAccountId()); raw != "" {
		parsed, pErr := uuid.Parse(raw)
		if pErr != nil || parsed == uuid.Nil {
			return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "service_account_id",
				Code:    "INVALID_FORMAT",
				I18NKey: "err.validation.uuid",
			})
		}
		saFilter = uuid.NullUUID{UUID: parsed, Valid: true}
	}

	var rows []db.ListAPIKeysRow
	if err := s.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListAPIKeys(ctx, saFilter)
		return qErr
	}); err != nil {
		return nil, err
	}

	items := make([]*iamv1.APIKeyInfo, len(rows))
	for i, r := range rows {
		items[i] = &iamv1.APIKeyInfo{
			Id:                 r.ID.String(),
			TenantId:           r.TenantID.String(),
			ServiceAccountId:   r.ServiceAccountID.String(),
			ServiceAccountName: r.ServiceAccountName,
			Name:               r.Name,
			KeyPrefix:          r.KeyPrefix,
			Scopes:             r.Scopes,
			ExpiresAt:          nullTS(r.ExpiresAt),
			LastUsedAt:         nullTS(r.LastUsedAt),
			RevokedAt:          nullTS(r.RevokedAt),
			CreatedAt:          nullTS(r.CreatedAt),
		}
	}
	return &iamv1.ListAPIKeysResponse{Items: items}, nil
}

// RevokeAPIKey marks an active API key as revoked immediately inside tenant RLS.
func (s *IAMService) RevokeAPIKey(ctx context.Context, req *iamv1.RevokeAPIKeyRequest) (*iamv1.RevokeAPIKeyResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p, traceID, err := s.authorizeTenantAction(ctx, "core.iam.api_keys.manage")
	if err != nil {
		return nil, err
	}

	keyID, err := uuid.Parse(strings.TrimSpace(req.GetApiKeyId()))
	if err != nil || keyID == uuid.Nil {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "api_key_id",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.validation.uuid",
		})
	}

	var revoked db.RevokeAPIKeyRow
	if err := s.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		q := db.New(tx)
		var qErr error
		revoked, qErr = q.RevokeAPIKey(ctx, keyID)
		if qErr == nil {
			return nil
		}
		if !errors.Is(qErr, pgx.ErrNoRows) {
			return qErr
		}
		existing, gErr := q.GetAPIKeyByID(ctx, keyID)
		if gErr != nil {
			if errors.Is(gErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.iam.api_key_not_found")
			}
			return gErr
		}
		revoked = db.RevokeAPIKeyRow{
			ID:               existing.ID,
			TenantID:         existing.TenantID,
			ServiceAccountID: existing.ServiceAccountID,
			Name:             existing.Name,
			KeyPrefix:        existing.KeyPrefix,
			Scopes:           existing.Scopes,
			ExpiresAt:        existing.ExpiresAt,
			LastUsedAt:       existing.LastUsedAt,
			RevokedAt:        existing.RevokedAt,
			CreatedAt:        existing.CreatedAt,
			CreatedBy:        existing.CreatedBy,
		}
		return nil
	}); err != nil {
		return nil, err
	}

	return &iamv1.RevokeAPIKeyResponse{
		ApiKey: &iamv1.APIKeyInfo{
			Id:               revoked.ID.String(),
			TenantId:         revoked.TenantID.String(),
			ServiceAccountId: revoked.ServiceAccountID.String(),
			Name:             revoked.Name,
			KeyPrefix:        revoked.KeyPrefix,
			Scopes:           revoked.Scopes,
			ExpiresAt:        nullTS(revoked.ExpiresAt),
			LastUsedAt:       nullTS(revoked.LastUsedAt),
			RevokedAt:        nullTS(revoked.RevokedAt),
			CreatedAt:        nullTS(revoked.CreatedAt),
		},
	}, nil
}

func (s *IAMService) authorizeTenantAction(ctx context.Context, action string) (Principal, string, error) {
	p := PrincipalFromContext(ctx)
	if !p.Authenticated {
		return Principal{}, "", errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if p.TenantID == uuid.Nil {
		return Principal{}, "", errcontract.PermissionDenied("err.iam.tenant_required")
	}
	tenantUID := cedar.NewEntityUID("Ygg::Tenant", cedar.String(p.TenantID.String()))
	ents := cedar.EntityMap{
		tenantUID: NewTenantEntity(p.TenantID, "active"),
	}
	if err := Authorize(ctx, s.cedar, action, tenantUID, ents); err != nil {
		return Principal{}, "", err
	}
	return p, resolveContextTraceID(ctx), nil
}

func serviceAccountToProto(r db.CoreServiceAccount) *iamv1.ServiceAccountInfo {
	return &iamv1.ServiceAccountInfo{
		Id:          r.ID.String(),
		TenantId:    r.TenantID.String(),
		Name:        r.Name,
		Description: r.Description.String,
		Roles:       r.Roles,
		IsActive:    r.IsActive,
		Version:     r.Version,
		CreatedAt:   nullTS(r.CreatedAt),
		UpdatedAt:   nullTS(r.UpdatedAt),
	}
}

func nullTS(ts pgtype.Timestamptz) *timestamppb.Timestamp {
	if !ts.Valid {
		return nil
	}
	return timestamppb.New(ts.Time)
}
