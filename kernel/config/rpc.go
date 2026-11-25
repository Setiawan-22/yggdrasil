package config

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	configv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/config/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/config/v1/configv1connect"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/vault"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	_ configv1connect.ConfigServiceHandler = (*RPCHandler)(nil)
	_ app.Module                           = (*RPCHandler)(nil)
)

// RPCHandlerConfig configures the ConfigService ConnectRPC handler.
type RPCHandlerConfig struct {
	Config    *Service
	Vault     *vault.Service
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler exposes ConfigService (Dynamic Config, Feature Flags, and Secret Vault metadata)
// as a ConnectRPC service and app.Module without ever leaking secret plaintext.
type RPCHandler struct {
	cfgSvc    *Service
	vaultSvc  *vault.Service
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler validates cfg and constructs a ConfigService ConnectRPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Config == nil {
		return nil, errors.New("config: config service is required")
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, err
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &RPCHandler{
		cfgSvc:    cfg.Config,
		vaultSvc:  cfg.Vault,
		validator: validator,
		logger:    logger,
	}, nil
}

// Name implements app.Module.
func (h *RPCHandler) Name() string {
	return "kernel.config"
}

// RegisterRoutes mounts ConfigService onto ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("config: connect server is required")
	}
	configv1connect.RegisterConfigServiceHandler(rpc, h)
	return nil
}

// Start implements app.Module.
func (h *RPCHandler) Start(context.Context) error {
	return nil
}

// Stop releases HA invalidation subscriptions held by the underlying config Service.
func (h *RPCHandler) Stop(context.Context) error {
	if h != nil && h.cfgSvc != nil {
		h.cfgSvc.Close()
	}
	return nil
}

// ListConfigs returns visible config and feature flag entries (global defaults + caller's tenant).
func (h *RPCHandler) ListConfigs(ctx context.Context, req *configv1.ListConfigsRequest) (*configv1.ListConfigsResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	_, tc, err := callerTxContext(ctx, false)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	entries, err := h.cfgSvc.List(ctx, tc)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	prefix := strings.TrimSpace(req.GetKeyPrefix())
	items := make([]*configv1.DynamicConfigEntry, 0, len(entries))
	for _, e := range entries {
		if req.GetFeatureFlagsOnly() && !e.IsFeatureFlag {
			continue
		}
		if prefix != "" && !strings.HasPrefix(e.Key, prefix) {
			continue
		}
		items = append(items, entryToProto(e))
	}
	return &configv1.ListConfigsResponse{Items: items}, nil
}

// UpsertConfig creates or updates a config/feature-flag entry at org_unit, tenant, or global scope.
func (h *RPCHandler) UpsertConfig(ctx context.Context, req *configv1.UpsertConfigRequest) (*configv1.UpsertConfigResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, !req.GetGlobalScope())
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	if req.GetGlobalScope() {
		if !isPlatformAdmin(p) {
			return nil, errcontract.ToConnectError(ctx, errcontract.PermissionDenied("err.iam.permission_denied"), h.logger)
		}
	} else if !isTenantAdmin(p) {
		return nil, errcontract.ToConnectError(ctx, errcontract.PermissionDenied("err.iam.permission_denied"), h.logger)
	}

	decodedVal, err := decodeTypedJSONValue(ValueType(req.GetValueType()), req.GetValueJson())
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	setReq := SetRequest{
		Key:           req.GetConfigKey(),
		ValueType:     ValueType(req.GetValueType()),
		Value:         decodedVal,
		IsFeatureFlag: req.GetIsFeatureFlag(),
		Description:   req.GetDescription(),
	}

	var saved Entry
	switch {
	case req.GetGlobalScope():
		saved, err = h.cfgSvc.SetGlobal(ctx, tc.TraceID, p.UserID, setReq)
	case strings.TrimSpace(req.GetOrgUnitId()) != "":
		ouID, parseErr := uuid.Parse(strings.TrimSpace(req.GetOrgUnitId()))
		if parseErr != nil {
			return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "org_unit_id",
				Code:    "INVALID_FORMAT",
				I18NKey: "err.validation.uuid",
			}), h.logger)
		}
		saved, err = h.cfgSvc.SetOrgUnit(ctx, tc, ouID, setReq)
	default:
		saved, err = h.cfgSvc.SetTenant(ctx, tc, setReq)
	}
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	return &configv1.UpsertConfigResponse{Item: entryToProto(saved)}, nil
}

// DeleteConfig soft-deletes a config/feature-flag entry at the requested scope.
func (h *RPCHandler) DeleteConfig(ctx context.Context, req *configv1.DeleteConfigRequest) (*configv1.DeleteConfigResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, !req.GetGlobalScope())
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	if req.GetGlobalScope() {
		if !isPlatformAdmin(p) {
			return nil, errcontract.ToConnectError(ctx, errcontract.PermissionDenied("err.iam.permission_denied"), h.logger)
		}
		err = h.cfgSvc.DeleteGlobal(ctx, tc.TraceID, p.UserID, req.GetConfigKey())
	} else {
		if !isTenantAdmin(p) {
			return nil, errcontract.ToConnectError(ctx, errcontract.PermissionDenied("err.iam.permission_denied"), h.logger)
		}
		if rawOU := strings.TrimSpace(req.GetOrgUnitId()); rawOU != "" {
			ouID, parseErr := uuid.Parse(rawOU)
			if parseErr != nil {
				return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
					Field:   "org_unit_id",
					Code:    "INVALID_FORMAT",
					I18NKey: "err.validation.uuid",
				}), h.logger)
			}
			err = h.cfgSvc.DeleteOrgUnit(ctx, tc, ouID, req.GetConfigKey())
		} else {
			err = h.cfgSvc.DeleteTenant(ctx, tc, req.GetConfigKey())
		}
	}
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	return &configv1.DeleteConfigResponse{}, nil
}

// ListSecrets returns non-sensitive metadata and masked previews for tenant secrets.
func (h *RPCHandler) ListSecrets(ctx context.Context, req *configv1.ListSecretsRequest) (*configv1.ListSecretsResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	if !isTenantAdmin(p) {
		return nil, errcontract.ToConnectError(ctx, errcontract.PermissionDenied("err.iam.permission_denied"), h.logger)
	}
	if h.vaultSvc == nil {
		return nil, errcontract.ToConnectError(ctx, errcontract.ServiceUnavailable("err.vault.unavailable"), h.logger)
	}

	list, err := h.vaultSvc.ListMetadata(ctx, tc)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	items := make([]*configv1.SecretMetadata, len(list))
	for i, m := range list {
		items[i] = secretMetaToProto(m)
	}
	return &configv1.ListSecretsResponse{Items: items}, nil
}

// PutSecret encrypts and stores a tenant secret using envelope encryption, returning masked metadata only.
func (h *RPCHandler) PutSecret(ctx context.Context, req *configv1.PutSecretRequest) (*configv1.PutSecretResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	if !isTenantAdmin(p) {
		return nil, errcontract.ToConnectError(ctx, errcontract.PermissionDenied("err.iam.permission_denied"), h.logger)
	}
	if h.vaultSvc == nil {
		return nil, errcontract.ToConnectError(ctx, errcontract.ServiceUnavailable("err.vault.unavailable"), h.logger)
	}

	plain := []byte(req.GetPlaintext())
	defer clear(plain)

	saved, err := h.vaultSvc.Put(ctx, tc, vault.PutRequest{
		SecretKey:   req.GetSecretKey(),
		Description: req.GetDescription(),
		Plaintext:   plain,
	})
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	return &configv1.PutSecretResponse{Item: secretMetaToProto(saved)}, nil
}

// DeleteSecret soft-deletes a tenant secret.
func (h *RPCHandler) DeleteSecret(ctx context.Context, req *configv1.DeleteSecretRequest) (*configv1.DeleteSecretResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	if !isTenantAdmin(p) {
		return nil, errcontract.ToConnectError(ctx, errcontract.PermissionDenied("err.iam.permission_denied"), h.logger)
	}
	if h.vaultSvc == nil {
		return nil, errcontract.ToConnectError(ctx, errcontract.ServiceUnavailable("err.vault.unavailable"), h.logger)
	}

	if err := h.vaultSvc.Delete(ctx, tc, req.GetSecretKey()); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	return &configv1.DeleteSecretResponse{}, nil
}

// RotateSecrets re-wraps tenant DEKs from old_kek_version to the active KEK version.
func (h *RPCHandler) RotateSecrets(ctx context.Context, req *configv1.RotateSecretsRequest) (*configv1.RotateSecretsResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	if !isTenantAdmin(p) {
		return nil, errcontract.ToConnectError(ctx, errcontract.PermissionDenied("err.iam.permission_denied"), h.logger)
	}
	if h.vaultSvc == nil {
		return nil, errcontract.ToConnectError(ctx, errcontract.ServiceUnavailable("err.vault.unavailable"), h.logger)
	}

	n, err := h.vaultSvc.RotateKEK(ctx, tc, req.GetOldKekVersion())
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	return &configv1.RotateSecretsResponse{RotatedCount: int32(n)}, nil
}

func callerTxContext(ctx context.Context, requireTenant bool) (iam.Principal, txmanager.TxContext, error) {
	p := iam.PrincipalFromContext(ctx)
	if !p.Authenticated {
		return iam.Principal{}, txmanager.TxContext{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if requireTenant && p.TenantID == uuid.Nil {
		return iam.Principal{}, txmanager.TxContext{}, errcontract.PermissionDenied("err.iam.tenant_required")
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	return p, txmanager.TxContext{
		TenantID:      p.TenantID,
		UserID:        p.UserID,
		TraceID:       traceID,
		PrincipalType: p.PrincipalType,
	}, nil
}

func isTenantAdmin(p iam.Principal) bool {
	if p.PrincipalType == txmanager.PrincipalSystem {
		return true
	}
	return slices.Contains(p.Roles, "admin") ||
		slices.Contains(p.Roles, "tenant_admin") ||
		slices.Contains(p.Roles, "super_admin")
}

func isPlatformAdmin(p iam.Principal) bool {
	if p.PrincipalType == txmanager.PrincipalSystem {
		return true
	}
	return slices.Contains(p.Roles, "super_admin")
}

func decodeTypedJSONValue(vt ValueType, raw string) (any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || !json.Valid([]byte(trimmed)) {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "value_json",
			Code:    "INVALID_JSON",
			I18NKey: "err.validation.invalid_json",
		})
	}
	switch vt {
	case TypeBool:
		var v bool
		if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
			return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "value_json",
				Code:    "INVALID_TYPE",
				I18NKey: "err.config.invalid_value_type",
			})
		}
		return v, nil
	case TypeInt:
		var v int64
		if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
			return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "value_json",
				Code:    "INVALID_TYPE",
				I18NKey: "err.config.invalid_value_type",
			})
		}
		return v, nil
	case TypeString:
		var v string
		if err := json.Unmarshal([]byte(trimmed), &v); err != nil {
			return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "value_json",
				Code:    "INVALID_TYPE",
				I18NKey: "err.config.invalid_value_type",
			})
		}
		return v, nil
	case TypeJSON:
		return json.RawMessage(trimmed), nil
	default:
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "value_type",
			Code:    "INVALID_VALUE",
			I18NKey: "err.config.invalid_value_type",
		})
	}
}

func entryToProto(e Entry) *configv1.DynamicConfigEntry {
	var tenantID, orgUnitID string
	if e.TenantID.Valid {
		tenantID = e.TenantID.UUID.String()
	}
	if e.OrgUnitID.Valid {
		orgUnitID = e.OrgUnitID.UUID.String()
	}
	return &configv1.DynamicConfigEntry{
		Id:            e.ID.String(),
		TenantId:      tenantID,
		OrgUnitId:     orgUnitID,
		ConfigKey:     e.Key,
		ValueType:     string(e.ValueType),
		ValueJson:     string(e.ValueJSON),
		IsFeatureFlag: e.IsFeatureFlag,
		Description:   e.Description,
		Version:       e.Version,
		UpdatedAt:     timestamppb.New(e.UpdatedAt),
	}
}

func secretMetaToProto(m vault.SecretMetadata) *configv1.SecretMetadata {
	return &configv1.SecretMetadata{
		Id:            m.ID.String(),
		TenantId:      m.TenantID.String(),
		SecretKey:     m.SecretKey,
		KekVersion:    m.KEKVersion,
		Description:   m.Description,
		MaskedPreview: m.MaskedPreview,
		Version:       m.Version,
		CreatedAt:     timestamppb.New(m.CreatedAt),
		UpdatedAt:     timestamppb.New(m.UpdatedAt),
	}
}
