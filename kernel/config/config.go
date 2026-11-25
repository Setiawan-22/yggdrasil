// Package config provides hierarchical dynamic configuration and feature flag resolution
// (org_unit -> tenant -> global default) with typed values, PostgreSQL RLS persistence,
// and automatic multi-instance cache invalidation via kernel/ha.
package config

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// ValueType identifies the validated JSON encoding type for a dynamic config entry.
type ValueType string

const (
	TypeBool   ValueType = "bool"
	TypeInt    ValueType = "int"
	TypeString ValueType = "string"
	TypeJSON   ValueType = "json"

	defaultCacheTTL = 5 * time.Minute
)

var configKeyPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,127}$`)

// Entry represents a stored or resolved dynamic configuration record.
type Entry struct {
	ID            uuid.UUID
	TenantID      uuid.NullUUID
	OrgUnitID     uuid.NullUUID
	Key           string
	ValueType     ValueType
	ValueJSON     json.RawMessage
	IsFeatureFlag bool
	Description   string
	Version       int64
	UpdatedAt     time.Time
}

// SetRequest defines inputs for creating or updating a typed config entry.
type SetRequest struct {
	Key           string
	ValueType     ValueType
	Value         any
	IsFeatureFlag bool
	Description   string
}

// ServiceConfig configures the dynamic config & feature-flag Service.
type ServiceConfig struct {
	TxManager *txmanager.TxManager
	Bus       *ha.Bus
	CacheTTL  time.Duration
	Logger    *slog.Logger
	Now       func() time.Time
}

type cachedEntry struct {
	found     bool
	entry     Entry
	expiresAt time.Time
}

// Service manages hierarchical dynamic configuration and feature flags with
// RLS persistence and cross-instance HA cache invalidation.
type Service struct {
	txm      *txmanager.TxManager
	bus      *ha.Bus
	cacheTTL time.Duration
	logger   *slog.Logger
	nowFn    func() time.Time

	cacheMu sync.RWMutex
	cache   map[string]cachedEntry
	byKey   map[string]map[string]struct{}

	unsub func()
}

// New constructs a validated config Service and subscribes to HA invalidation broadcasts.
func New(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("config: txmanager is required")
	}
	ttl := cfg.CacheTTL
	if ttl <= 0 {
		ttl = defaultCacheTTL
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	s := &Service{
		txm:      cfg.TxManager,
		bus:      cfg.Bus,
		cacheTTL: ttl,
		logger:   logger,
		nowFn:    nowFn,
		cache:    make(map[string]cachedEntry),
		byKey:    make(map[string]map[string]struct{}),
	}

	if cfg.Bus != nil {
		s.unsub = cfg.Bus.Subscribe(ha.TopicConfigInvalidate, func(_ context.Context, msg ha.Message) {
			if msg.Key == "*" || msg.Key == "" {
				s.InvalidateAll()
				return
			}
			s.InvalidateKey(msg.Key)
		})
	}
	return s, nil
}

// Close releases the HA broadcast subscription held by this Service.
func (s *Service) Close() {
	if s != nil && s.unsub != nil {
		s.unsub()
		s.unsub = nil
	}
}

// InvalidateKey evicts all cached resolutions for configKey across global, tenant, and org_unit scopes.
func (s *Service) InvalidateKey(configKey string) {
	if s == nil {
		return
	}
	normKey := strings.TrimSpace(configKey)
	if normKey == "" {
		return
	}

	s.cacheMu.Lock()
	if slots, ok := s.byKey[normKey]; ok {
		for ck := range slots {
			delete(s.cache, ck)
		}
		delete(s.byKey, normKey)
	}
	s.cacheMu.Unlock()
}

// InvalidateAll clears the entire local config cache.
func (s *Service) InvalidateAll() {
	if s == nil {
		return
	}
	s.cacheMu.Lock()
	clear(s.cache)
	clear(s.byKey)
	s.cacheMu.Unlock()
}

// Resolve returns the winning configuration entry using hierarchy:
// org_unit -> tenant -> global default.
func (s *Service) Resolve(ctx context.Context, tc txmanager.TxContext, orgUnitID uuid.NullUUID, key string) (Entry, bool, error) {
	if s == nil || s.txm == nil {
		return Entry{}, false, errors.New("config: service is not initialized")
	}
	if ctx == nil {
		return Entry{}, false, errors.New("config: nil context")
	}
	normKey, err := validateConfigKey(key)
	if err != nil {
		return Entry{}, false, err
	}

	tenantScope := uuid.NullUUID{UUID: tc.TenantID, Valid: tc.TenantID != uuid.Nil}
	if !tenantScope.Valid {
		orgUnitID = uuid.NullUUID{}
	}

	cacheSlot := buildCacheSlot(tenantScope, orgUnitID, normKey)
	if cached, hit := s.getCached(cacheSlot); hit {
		return cached.entry, cached.found, nil
	}

	var rows []db.CoreDynamicConfig
	if tenantScope.Valid {
		err = s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			var qErr error
			rows, qErr = db.New(tx).ListDynamicConfigCandidates(ctx, db.ListDynamicConfigCandidatesParams{
				ConfigKey: normKey,
				TenantID:  tenantScope,
				OrgUnitID: orgUnitID,
			})
			return qErr
		})
	} else {
		traceID := resolveConfigTraceID(tc.TraceID)
		err = s.txm.WithinSystemTx(ctx, traceID, tc.UserID, func(tx pgx.Tx) error {
			var qErr error
			rows, qErr = db.New(tx).ListDynamicConfigCandidates(ctx, db.ListDynamicConfigCandidatesParams{
				ConfigKey: normKey,
				TenantID:  uuid.NullUUID{},
				OrgUnitID: uuid.NullUUID{},
			})
			return qErr
		})
	}
	if err != nil {
		return Entry{}, false, fmt.Errorf("config: resolve %q: %w", normKey, err)
	}

	if len(rows) == 0 {
		s.putCached(cacheSlot, normKey, Entry{}, false)
		return Entry{}, false, nil
	}

	winning := entryFromModel(rows[0])
	s.putCached(cacheSlot, normKey, winning, true)
	return winning, true, nil
}

// GetBool resolves a boolean config value or returns defaultVal if absent.
func (s *Service) GetBool(ctx context.Context, tc txmanager.TxContext, orgUnitID uuid.NullUUID, key string, defaultVal bool) (bool, error) {
	entry, found, err := s.Resolve(ctx, tc, orgUnitID, key)
	if err != nil || !found {
		return defaultVal, err
	}
	if entry.ValueType != TypeBool {
		return false, typeMismatchErr(entry.Key, TypeBool, entry.ValueType)
	}
	var v bool
	if err := json.Unmarshal(entry.ValueJSON, &v); err != nil {
		return false, fmt.Errorf("config: decode bool %q: %w", entry.Key, err)
	}
	return v, nil
}

// IsFeatureEnabled resolves a boolean feature flag, defaulting to false when unset.
func (s *Service) IsFeatureEnabled(ctx context.Context, tc txmanager.TxContext, orgUnitID uuid.NullUUID, flagKey string) (bool, error) {
	return s.GetBool(ctx, tc, orgUnitID, flagKey, false)
}

// GetInt64 resolves an integer config value or returns defaultVal if absent.
func (s *Service) GetInt64(ctx context.Context, tc txmanager.TxContext, orgUnitID uuid.NullUUID, key string, defaultVal int64) (int64, error) {
	entry, found, err := s.Resolve(ctx, tc, orgUnitID, key)
	if err != nil || !found {
		return defaultVal, err
	}
	if entry.ValueType != TypeInt {
		return 0, typeMismatchErr(entry.Key, TypeInt, entry.ValueType)
	}
	var v int64
	if err := json.Unmarshal(entry.ValueJSON, &v); err != nil {
		return 0, fmt.Errorf("config: decode int %q: %w", entry.Key, err)
	}
	return v, nil
}

// GetString resolves a string config value or returns defaultVal if absent.
func (s *Service) GetString(ctx context.Context, tc txmanager.TxContext, orgUnitID uuid.NullUUID, key, defaultVal string) (string, error) {
	entry, found, err := s.Resolve(ctx, tc, orgUnitID, key)
	if err != nil || !found {
		return defaultVal, err
	}
	if entry.ValueType != TypeString {
		return "", typeMismatchErr(entry.Key, TypeString, entry.ValueType)
	}
	var v string
	if err := json.Unmarshal(entry.ValueJSON, &v); err != nil {
		return "", fmt.Errorf("config: decode string %q: %w", entry.Key, err)
	}
	return v, nil
}

// GetJSON unmarshals a json-typed config value into dst, returning (found, err).
func (s *Service) GetJSON(ctx context.Context, tc txmanager.TxContext, orgUnitID uuid.NullUUID, key string, dst any) (bool, error) {
	if dst == nil {
		return false, errors.New("config: dst is required")
	}
	entry, found, err := s.Resolve(ctx, tc, orgUnitID, key)
	if err != nil || !found {
		return found, err
	}
	if entry.ValueType != TypeJSON {
		return true, typeMismatchErr(entry.Key, TypeJSON, entry.ValueType)
	}
	if err := json.Unmarshal(entry.ValueJSON, dst); err != nil {
		return true, fmt.Errorf("config: decode json %q: %w", entry.Key, err)
	}
	return true, nil
}

// SetGlobal upserts a global default configuration inside WithinSystemTx and broadcasts invalidation.
func (s *Service) SetGlobal(ctx context.Context, traceID string, actorUserID uuid.UUID, req SetRequest) (Entry, error) {
	return s.upsertScoped(ctx, traceID, actorUserID, txmanager.TxContext{}, uuid.NullUUID{}, uuid.NullUUID{}, req, true)
}

// SetTenant upserts a tenant-wide configuration inside WithinTx and broadcasts invalidation.
func (s *Service) SetTenant(ctx context.Context, tc txmanager.TxContext, req SetRequest) (Entry, error) {
	if tc.TenantID == uuid.Nil {
		return Entry{}, errors.New("config: tenant_id is required")
	}
	return s.upsertScoped(ctx, tc.TraceID, tc.UserID, tc, uuid.NullUUID{UUID: tc.TenantID, Valid: true}, uuid.NullUUID{}, req, false)
}

// SetOrgUnit upserts an org-unit-specific configuration inside WithinTx and broadcasts invalidation.
func (s *Service) SetOrgUnit(ctx context.Context, tc txmanager.TxContext, orgUnitID uuid.UUID, req SetRequest) (Entry, error) {
	if tc.TenantID == uuid.Nil {
		return Entry{}, errors.New("config: tenant_id is required")
	}
	if orgUnitID == uuid.Nil {
		return Entry{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "org_unit_id",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	return s.upsertScoped(
		ctx,
		tc.TraceID,
		tc.UserID,
		tc,
		uuid.NullUUID{UUID: tc.TenantID, Valid: true},
		uuid.NullUUID{UUID: orgUnitID, Valid: true},
		req,
		false,
	)
}

func (s *Service) upsertScoped(
	ctx context.Context,
	traceID string,
	actorID uuid.UUID,
	tc txmanager.TxContext,
	tenantScope uuid.NullUUID,
	orgUnitScope uuid.NullUUID,
	req SetRequest,
	isGlobal bool,
) (Entry, error) {
	if s == nil || s.txm == nil {
		return Entry{}, errors.New("config: service is not initialized")
	}
	if ctx == nil {
		return Entry{}, errors.New("config: nil context")
	}

	normKey, err := validateConfigKey(req.Key)
	if err != nil {
		return Entry{}, err
	}
	rawJSON, err := encodeTypedValue(req.ValueType, req.Value)
	if err != nil {
		return Entry{}, err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return Entry{}, fmt.Errorf("config: generate uuidv7: %w", err)
	}

	actorNull := uuid.NullUUID{UUID: actorID, Valid: actorID != uuid.Nil}
	desc := strings.TrimSpace(req.Description)
	descNull := pgtype.Text{String: desc, Valid: desc != ""}

	var saved db.CoreDynamicConfig
	mutate := func(tx pgx.Tx) error {
		var qErr error
		saved, qErr = db.New(tx).UpsertDynamicConfig(ctx, db.UpsertDynamicConfigParams{
			ID:            id,
			TenantID:      tenantScope,
			OrgUnitID:     orgUnitScope,
			ConfigKey:     normKey,
			ValueType:     string(req.ValueType),
			ValueJson:     rawJSON,
			IsFeatureFlag: req.IsFeatureFlag,
			Description:   descNull,
			CreatedBy:     actorNull,
			UpdatedBy:     actorNull,
		})
		if qErr != nil {
			return qErr
		}
		if s.bus != nil {
			tenantTag := ""
			if tenantScope.Valid {
				tenantTag = tenantScope.UUID.String()
			}
			if bErr := s.bus.PublishTx(ctx, tx, ha.Message{
				Topic:    ha.TopicConfigInvalidate,
				TenantID: tenantTag,
				Key:      normKey,
				TraceID:  resolveConfigTraceID(traceID),
			}); bErr != nil {
				return bErr
			}
		}
		return nil
	}

	if isGlobal {
		err = s.txm.WithinSystemTx(ctx, resolveConfigTraceID(traceID), actorID, mutate)
	} else {
		err = s.txm.WithinTx(ctx, tc, mutate)
	}
	if err != nil {
		return Entry{}, fmt.Errorf("config: upsert %q: %w", normKey, err)
	}

	s.InvalidateKey(normKey)
	return entryFromModel(saved), nil
}

// DeleteGlobal soft-deletes a global config override and broadcasts invalidation.
func (s *Service) DeleteGlobal(ctx context.Context, traceID string, actorID uuid.UUID, key string) error {
	return s.deleteScoped(ctx, traceID, actorID, txmanager.TxContext{}, uuid.NullUUID{}, uuid.NullUUID{}, key, true)
}

// DeleteTenant soft-deletes a tenant-wide config override and broadcasts invalidation.
func (s *Service) DeleteTenant(ctx context.Context, tc txmanager.TxContext, key string) error {
	if tc.TenantID == uuid.Nil {
		return errors.New("config: tenant_id is required")
	}
	return s.deleteScoped(ctx, tc.TraceID, tc.UserID, tc, uuid.NullUUID{UUID: tc.TenantID, Valid: true}, uuid.NullUUID{}, key, false)
}

// DeleteOrgUnit soft-deletes an org-unit config override and broadcasts invalidation.
func (s *Service) DeleteOrgUnit(ctx context.Context, tc txmanager.TxContext, orgUnitID uuid.UUID, key string) error {
	if tc.TenantID == uuid.Nil {
		return errors.New("config: tenant_id is required")
	}
	if orgUnitID == uuid.Nil {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "org_unit_id",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	return s.deleteScoped(ctx, tc.TraceID, tc.UserID, tc, uuid.NullUUID{UUID: tc.TenantID, Valid: true}, uuid.NullUUID{UUID: orgUnitID, Valid: true}, key, false)
}

func (s *Service) deleteScoped(
	ctx context.Context,
	traceID string,
	actorID uuid.UUID,
	tc txmanager.TxContext,
	tenantScope uuid.NullUUID,
	orgUnitScope uuid.NullUUID,
	key string,
	isGlobal bool,
) error {
	if s == nil || s.txm == nil {
		return errors.New("config: service is not initialized")
	}
	if ctx == nil {
		return errors.New("config: nil context")
	}
	normKey, err := validateConfigKey(key)
	if err != nil {
		return err
	}

	actorNull := uuid.NullUUID{UUID: actorID, Valid: actorID != uuid.Nil}
	mutate := func(tx pgx.Tx) error {
		_, qErr := db.New(tx).SoftDeleteDynamicConfig(ctx, db.SoftDeleteDynamicConfigParams{
			ConfigKey: normKey,
			UpdatedBy: actorNull,
			TenantID:  tenantScope,
			OrgUnitID: orgUnitScope,
		})
		if qErr != nil {
			return qErr
		}
		if s.bus != nil {
			tenantTag := ""
			if tenantScope.Valid {
				tenantTag = tenantScope.UUID.String()
			}
			return s.bus.PublishTx(ctx, tx, ha.Message{
				Topic:    ha.TopicConfigInvalidate,
				TenantID: tenantTag,
				Key:      normKey,
				TraceID:  resolveConfigTraceID(traceID),
			})
		}
		return nil
	}

	if isGlobal {
		err = s.txm.WithinSystemTx(ctx, resolveConfigTraceID(traceID), actorID, mutate)
	} else {
		err = s.txm.WithinTx(ctx, tc, mutate)
	}
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return errcontract.NotFound("err.config.not_found")
		}
		return fmt.Errorf("config: delete %q: %w", normKey, err)
	}

	s.InvalidateKey(normKey)
	return nil
}

// List returns active config entries visible to tc (global defaults + tc.TenantID scopes).
func (s *Service) List(ctx context.Context, tc txmanager.TxContext) ([]Entry, error) {
	if s == nil || s.txm == nil {
		return nil, errors.New("config: service is not initialized")
	}
	if ctx == nil {
		return nil, errors.New("config: nil context")
	}

	var rows []db.CoreDynamicConfig
	var err error
	if tc.TenantID != uuid.Nil {
		err = s.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			var qErr error
			rows, qErr = db.New(tx).ListDynamicConfigs(ctx, uuid.NullUUID{UUID: tc.TenantID, Valid: true})
			return qErr
		})
	} else {
		err = s.txm.WithinSystemTx(ctx, resolveConfigTraceID(tc.TraceID), tc.UserID, func(tx pgx.Tx) error {
			var qErr error
			rows, qErr = db.New(tx).ListDynamicConfigs(ctx, uuid.NullUUID{})
			return qErr
		})
	}
	if err != nil {
		return nil, fmt.Errorf("config: list: %w", err)
	}

	out := make([]Entry, len(rows))
	for i, r := range rows {
		out[i] = entryFromModel(r)
	}
	return out, nil
}

func (s *Service) getCached(slot string) (cachedEntry, bool) {
	now := s.nowFn()
	s.cacheMu.RLock()
	entry, ok := s.cache[slot]
	s.cacheMu.RUnlock()
	if !ok || now.After(entry.expiresAt) {
		return cachedEntry{}, false
	}
	return entry, true
}

func (s *Service) putCached(slot, normKey string, entry Entry, found bool) {
	if entry.ValueJSON != nil {
		entry.ValueJSON = slices.Clone(entry.ValueJSON)
	}
	s.cacheMu.Lock()
	s.cache[slot] = cachedEntry{
		found:     found,
		entry:     entry,
		expiresAt: s.nowFn().Add(s.cacheTTL),
	}
	set := s.byKey[normKey]
	if set == nil {
		set = make(map[string]struct{})
		s.byKey[normKey] = set
	}
	set[slot] = struct{}{}
	s.cacheMu.Unlock()
}

func buildCacheSlot(tenantScope, orgUnitScope uuid.NullUUID, normKey string) string {
	tStr := "_"
	if tenantScope.Valid {
		tStr = tenantScope.UUID.String()
	}
	oStr := "_"
	if orgUnitScope.Valid {
		oStr = orgUnitScope.UUID.String()
	}
	return tStr + "|" + oStr + "|" + normKey
}

func validateConfigKey(raw string) (string, error) {
	norm := strings.TrimSpace(raw)
	if !configKeyPattern.MatchString(norm) {
		return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "config_key",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.config.invalid_key",
		})
	}
	return norm, nil
}

func encodeTypedValue(vt ValueType, val any) ([]byte, error) {
	switch vt {
	case TypeBool:
		b, ok := val.(bool)
		if !ok {
			return nil, invalidValueErr("value must be bool")
		}
		return json.Marshal(b)

	case TypeInt:
		n, ok := coerceInt64(val)
		if !ok {
			return nil, invalidValueErr("value must be integer")
		}
		return json.Marshal(n)

	case TypeString:
		s, ok := val.(string)
		if !ok {
			return nil, invalidValueErr("value must be string")
		}
		return json.Marshal(s)

	case TypeJSON:
		switch v := val.(type) {
		case json.RawMessage:
			if !json.Valid(v) {
				return nil, invalidValueErr("value must be valid JSON")
			}
			return slices.Clone(v), nil
		case []byte:
			if !json.Valid(v) {
				return nil, invalidValueErr("value must be valid JSON")
			}
			return slices.Clone(v), nil
		default:
			raw, err := json.Marshal(v)
			if err != nil {
				return nil, invalidValueErr("value must be serializable JSON")
			}
			return raw, nil
		}

	default:
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "value_type",
			Code:    "INVALID_ENUM",
			I18NKey: "err.config.invalid_value_type",
		})
	}
}

func coerceInt64(val any) (int64, bool) {
	switch v := val.(type) {
	case int:
		return int64(v), true
	case int8:
		return int64(v), true
	case int16:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	case uint8:
		return int64(v), true
	case uint16:
		return int64(v), true
	case uint32:
		return int64(v), true
	case json.Number:
		n, err := strconv.ParseInt(v.String(), 10, 64)
		return n, err == nil
	default:
		return 0, false
	}
}

func invalidValueErr(msg string) error {
	return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
		Field:   "value",
		Code:    "INVALID_TYPE",
		I18NKey: "err.config.invalid_value",
		Message: msg,
	})
}

func typeMismatchErr(key string, want, got ValueType) error {
	return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
		Field:   "value_type",
		Code:    "TYPE_MISMATCH",
		I18NKey: "err.config.type_mismatch",
		Params: map[string]string{
			"key":  key,
			"want": string(want),
			"got":  string(got),
		},
	})
}

func entryFromModel(m db.CoreDynamicConfig) Entry {
	return Entry{
		ID:            m.ID,
		TenantID:      m.TenantID,
		OrgUnitID:     m.OrgUnitID,
		Key:           m.ConfigKey,
		ValueType:     ValueType(m.ValueType),
		ValueJSON:     slices.Clone(m.ValueJson),
		IsFeatureFlag: m.IsFeatureFlag,
		Description:   m.Description.String,
		Version:       m.Version,
		UpdatedAt:     m.UpdatedAt.Time,
	}
}

func resolveConfigTraceID(raw string) string {
	if obs.IsSafeTraceID(raw) {
		return raw
	}
	return obs.ResolveTraceID("", "")
}
