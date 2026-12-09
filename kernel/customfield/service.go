// Package customfield implements #15 dynamic tenant-defined custom fields
// persisted in core.custom_field_definitions, server-side JSONB payload
// validation emitting errcontract FieldErrorInfo details, and UI FieldSchema injection.
package customfield

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	customfieldv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/customfield/v1"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/shopspring/decimal"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// Supported custom field types matching core.custom_field_definitions CHECK constraint.
	TypeText    = "text"
	TypeNumber  = "number"
	TypeDecimal = "decimal"
	TypeBool    = "bool"
	TypeDate    = "date"
	TypeSelect  = "select"
	TypeJSON    = "json"
)

var validFieldTypes = map[string]struct{}{
	TypeText:    {},
	TypeNumber:  {},
	TypeDecimal: {},
	TypeBool:    {},
	TypeDate:    {},
	TypeSelect:  {},
	TypeJSON:    {},
}

// SelectOption describes an enum choice for TypeSelect custom fields.
type SelectOption struct {
	Value   string `json:"value"`
	Label   string `json:"label"`
	I18nKey string `json:"i18n_key,omitempty"`
}

// UnmarshalJSON accepts either an object {value, label, i18n_key} or a plain string.
func (o *SelectOption) UnmarshalJSON(data []byte) error {
	var str string
	if err := json.Unmarshal(data, &str); err == nil {
		o.Value = str
		o.Label = str
		return nil
	}
	type alias SelectOption
	var a alias
	if err := json.Unmarshal(data, &a); err != nil {
		return err
	}
	*o = SelectOption(a)
	if o.Label == "" {
		o.Label = o.Value
	}
	return nil
}

// FieldOptions holds typed validation and UI presentation rules stored in options_json.
type FieldOptions struct {
	Placeholder string         `json:"placeholder,omitempty"`
	Widget      string         `json:"widget,omitempty"`
	Group       string         `json:"group,omitempty"`
	Min         *string        `json:"min,omitempty"`
	Max         *string        `json:"max,omitempty"`
	MinLen      *int           `json:"min_len,omitempty"`
	MaxLen      *int           `json:"max_len,omitempty"`
	Regex       string         `json:"regex,omitempty"`
	Options     []SelectOption `json:"options,omitempty"`
	Width       int32          `json:"width,omitempty"`
	Sortable    *bool          `json:"sortable,omitempty"`
	Filterable  *bool          `json:"filterable,omitempty"`
}

// ServiceConfig configures custom field CRUD, validation, and UI schema injection.
type ServiceConfig struct {
	TxManager *txmanager.TxManager
	Cedar     *iam.CedarEngine
	Logger    *slog.Logger
}

// Service manages tenant-scoped custom field definitions and payload validation.
type Service struct {
	txManager *txmanager.TxManager
	cedar     *iam.CedarEngine
	logger    *slog.Logger
}

// NewService validates cfg and initializes a customfield Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("customfield: txmanager is required")
	}
	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("customfield: initialize default cedar engine: %w", err)
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &Service{
		txManager: cfg.TxManager,
		cedar:     cedarEng,
		logger:    logger,
	}, nil
}

// UpsertInput contains validated inputs for creating or updating a custom field definition.
type UpsertInput struct {
	ID              uuid.UUID
	EntityType      string
	FieldKey        string
	Label           string
	I18nKey         string
	FieldType       string
	OptionsJSON     string
	IsRequired      bool
	DisplayOrder    int32
	IsActive        bool
	ExpectedVersion int64
}

// ListDefinitions returns custom field definitions in tc.TenantID, optionally filtered by entityType.
func (s *Service) ListDefinitions(ctx context.Context, tc txmanager.TxContext, entityType string) ([]db.CoreCustomFieldDefinition, error) {
	if s == nil || s.txManager == nil {
		return nil, errors.New("customfield: service is not initialized")
	}
	var etNull pgtype.Text
	if et := strings.TrimSpace(entityType); et != "" {
		etNull = pgtype.Text{String: et, Valid: true}
	}
	var rows []db.CoreCustomFieldDefinition
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListCustomFieldDefinitionsByEntity(ctx, etNull)
		return qErr
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// ListActiveDefinitions returns active custom field definitions for entityType ordered by display_order.
func (s *Service) ListActiveDefinitions(ctx context.Context, tc txmanager.TxContext, entityType string) ([]db.CoreCustomFieldDefinition, error) {
	if s == nil || s.txManager == nil {
		return nil, errors.New("customfield: service is not initialized")
	}
	et := strings.TrimSpace(entityType)
	if et == "" {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "entity_type", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	var rows []db.CoreCustomFieldDefinition
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListActiveCustomFieldDefinitionsByEntity(ctx, et)
		return qErr
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// UpsertDefinition creates or updates a custom field definition in tc.TenantID.
func (s *Service) UpsertDefinition(ctx context.Context, tc txmanager.TxContext, in UpsertInput) (db.CoreCustomFieldDefinition, error) {
	if s == nil || s.txManager == nil {
		return db.CoreCustomFieldDefinition{}, errors.New("customfield: service is not initialized")
	}
	entityType := strings.TrimSpace(in.EntityType)
	fieldKey := strings.TrimSpace(in.FieldKey)
	label := strings.TrimSpace(in.Label)
	fieldType := strings.TrimSpace(in.FieldType)

	if entityType == "" {
		return db.CoreCustomFieldDefinition{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "entity_type", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	if fieldKey == "" {
		return db.CoreCustomFieldDefinition{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "field_key", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	if label == "" {
		return db.CoreCustomFieldDefinition{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "label", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	if _, ok := validFieldTypes[fieldType]; !ok {
		return db.CoreCustomFieldDefinition{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "field_type", Code: "INVALID_TYPE", I18NKey: "err.customfield.invalid_type",
		})
	}

	optBytes, err := normalizeAndValidateOptions(fieldType, in.OptionsJSON)
	if err != nil {
		return db.CoreCustomFieldDefinition{}, err
	}

	var i18nNull pgtype.Text
	if key := strings.TrimSpace(in.I18nKey); key != "" {
		i18nNull = pgtype.Text{String: key, Valid: true}
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}

	if in.ID == uuid.Nil {
		newID, err := uuid.NewV7()
		if err != nil {
			return db.CoreCustomFieldDefinition{}, fmt.Errorf("customfield: generate uuidv7: %w", err)
		}
		var created db.CoreCustomFieldDefinition
		err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			var qErr error
			created, qErr = db.New(tx).CreateCustomFieldDefinition(ctx, db.CreateCustomFieldDefinitionParams{
				ID:           newID,
				TenantID:     tc.TenantID,
				EntityType:   entityType,
				FieldKey:     fieldKey,
				Label:        label,
				I18nKey:      i18nNull,
				FieldType:    fieldType,
				OptionsJson:  optBytes,
				IsRequired:   in.IsRequired,
				DisplayOrder: in.DisplayOrder,
				IsActive:     in.IsActive,
				CreatedBy:    actor,
				UpdatedBy:    actor,
			})
			return qErr
		})
		if err != nil {
			return db.CoreCustomFieldDefinition{}, err
		}
		return created, nil
	}

	var updated db.CoreCustomFieldDefinition
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		existing, qErr := q.GetCustomFieldDefinitionByID(ctx, in.ID)
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.customfield.not_found")
			}
			return qErr
		}
		expectedVer := in.ExpectedVersion
		if expectedVer == 0 {
			expectedVer = existing.Version
		}
		row, uErr := q.UpdateCustomFieldDefinition(ctx, db.UpdateCustomFieldDefinitionParams{
			ID:           in.ID,
			Version:      expectedVer,
			Label:        label,
			I18nKey:      i18nNull,
			FieldType:    fieldType,
			OptionsJson:  optBytes,
			IsRequired:   in.IsRequired,
			DisplayOrder: in.DisplayOrder,
			IsActive:     in.IsActive,
			UpdatedBy:    actor,
		})
		if uErr != nil {
			if errors.Is(uErr, pgx.ErrNoRows) {
				return errcontract.VersionConflict("err.concurrency.version_conflict")
			}
			return uErr
		}
		updated = row
		return nil
	})
	if err != nil {
		return db.CoreCustomFieldDefinition{}, err
	}
	return updated, nil
}

// DeleteDefinition soft-deletes a custom field definition in tc.TenantID.
func (s *Service) DeleteDefinition(ctx context.Context, tc txmanager.TxContext, id uuid.UUID) error {
	if s == nil || s.txManager == nil {
		return errors.New("customfield: service is not initialized")
	}
	if id == uuid.Nil {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "id", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	return s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, qErr := db.New(tx).SoftDeleteCustomFieldDefinition(ctx, db.SoftDeleteCustomFieldDefinitionParams{
			ID:        id,
			UpdatedBy: actor,
		})
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.customfield.not_found")
			}
			return qErr
		}
		return nil
	})
}

// ValidatePayloadJSON parses payloadJSON as a JSON object and validates every
// field against the tenant's active custom field definitions for entityType.
func (s *Service) ValidatePayloadJSON(ctx context.Context, tc txmanager.TxContext, entityType, payloadJSON string) ([]*errv1.FieldErrorInfo, error) {
	trimmed := strings.TrimSpace(payloadJSON)
	payload := map[string]any{}
	if trimmed != "" {
		dec := json.NewDecoder(strings.NewReader(trimmed))
		dec.UseNumber()
		if err := dec.Decode(&payload); err != nil {
			return []*errv1.FieldErrorInfo{{
				Field:   "payload_json",
				Code:    "INVALID_JSON",
				I18NKey: "err.validation.invalid_json",
			}}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field: "payload_json", Code: "INVALID_JSON", I18NKey: "err.validation.invalid_json",
			})
		}
	}
	return s.ValidatePayload(ctx, tc, entityType, payload)
}

// ValidatePayload validates payload against active custom field definitions
// for (tc.TenantID, entityType). On rule failures, it returns both the detailed
// FieldErrorInfo slice and errcontract.ValidationFailed.
func (s *Service) ValidatePayload(ctx context.Context, tc txmanager.TxContext, entityType string, payload map[string]any) ([]*errv1.FieldErrorInfo, error) {
	defs, err := s.ListActiveDefinitions(ctx, tc, entityType)
	if err != nil {
		return nil, err
	}
	fieldErrors := ValidateAgainstDefinitions(defs, payload)
	if len(fieldErrors) > 0 {
		return fieldErrors, errcontract.ValidationFailed("err.validation.failed", fieldErrors...)
	}
	return nil, nil
}

// ValidateAgainstDefinitions validates payload purely against preloaded definitions.
func ValidateAgainstDefinitions(defs []db.CoreCustomFieldDefinition, payload map[string]any) []*errv1.FieldErrorInfo {
	var fieldErrors []*errv1.FieldErrorInfo
	for _, def := range defs {
		opts, _ := parseFieldOptions(def.OptionsJson)
		val, exists := payload[def.FieldKey]
		fieldPath := "custom_fields." + def.FieldKey

		if isEmptyValue(val, exists) {
			if def.IsRequired {
				fieldErrors = append(fieldErrors, &errv1.FieldErrorInfo{
					Field:   fieldPath,
					Code:    "REQUIRED",
					I18NKey: "err.validation.required",
				})
			}
			continue
		}

		if ferr := validateTypedValue(fieldPath, def.FieldType, val, opts); ferr != nil {
			fieldErrors = append(fieldErrors, ferr)
		}
	}
	return fieldErrors
}

func validateTypedValue(fieldPath, fieldType string, val any, opts FieldOptions) *errv1.FieldErrorInfo {
	switch fieldType {
	case TypeText:
		str, ok := val.(string)
		if !ok {
			return fieldErr(fieldPath, "INVALID_TYPE", "err.customfield.invalid_type")
		}
		if opts.MinLen != nil && len([]rune(str)) < *opts.MinLen {
			return fieldErr(fieldPath, "MIN_LEN", "err.validation.min_len")
		}
		if opts.MaxLen != nil && len([]rune(str)) > *opts.MaxLen {
			return fieldErr(fieldPath, "MAX_LEN", "err.validation.max_len")
		}
		if opts.Regex != "" {
			re, err := regexp.Compile(opts.Regex)
			if err == nil && !re.MatchString(str) {
				return fieldErr(fieldPath, "REGEX_MISMATCH", "err.customfield.regex_mismatch")
			}
		}
		return nil

	case TypeNumber:
		num, ok := toInt64(val)
		if !ok {
			return fieldErr(fieldPath, "INVALID_NUMBER", "err.customfield.invalid_number")
		}
		if opts.Min != nil {
			if minVal, err := strconv.ParseInt(*opts.Min, 10, 64); err == nil && num < minVal {
				return fieldErr(fieldPath, "OUT_OF_RANGE", "err.customfield.out_of_range")
			}
		}
		if opts.Max != nil {
			if maxVal, err := strconv.ParseInt(*opts.Max, 10, 64); err == nil && num > maxVal {
				return fieldErr(fieldPath, "OUT_OF_RANGE", "err.customfield.out_of_range")
			}
		}
		return nil

	case TypeDecimal:
		dec, ok := toDecimal(val)
		if !ok {
			return fieldErr(fieldPath, "INVALID_DECIMAL", "err.customfield.invalid_decimal")
		}
		if opts.Min != nil {
			if minDec, err := decimal.NewFromString(*opts.Min); err == nil && dec.LessThan(minDec) {
				return fieldErr(fieldPath, "OUT_OF_RANGE", "err.customfield.out_of_range")
			}
		}
		if opts.Max != nil {
			if maxDec, err := decimal.NewFromString(*opts.Max); err == nil && dec.GreaterThan(maxDec) {
				return fieldErr(fieldPath, "OUT_OF_RANGE", "err.customfield.out_of_range")
			}
		}
		return nil

	case TypeBool:
		if _, ok := val.(bool); !ok {
			return fieldErr(fieldPath, "INVALID_BOOL", "err.customfield.invalid_bool")
		}
		return nil

	case TypeDate:
		str, ok := val.(string)
		if !ok {
			return fieldErr(fieldPath, "INVALID_DATE", "err.customfield.invalid_date")
		}
		if _, err := time.Parse("2006-01-02", str); err != nil {
			if _, err2 := time.Parse(time.RFC3339, str); err2 != nil {
				return fieldErr(fieldPath, "INVALID_DATE", "err.customfield.invalid_date")
			}
		}
		return nil

	case TypeSelect:
		str, ok := val.(string)
		if !ok {
			return fieldErr(fieldPath, "INVALID_OPTION", "err.customfield.invalid_option")
		}
		if len(opts.Options) > 0 {
			matched := false
			for _, o := range opts.Options {
				if o.Value == str {
					matched = true
					break
				}
			}
			if !matched {
				return fieldErr(fieldPath, "INVALID_OPTION", "err.customfield.invalid_option")
			}
		}
		return nil

	case TypeJSON:
		switch val.(type) {
		case map[string]any, []any:
			return nil
		case string:
			if json.Valid([]byte(val.(string))) {
				return nil
			}
		}
		return fieldErr(fieldPath, "INVALID_JSON", "err.validation.invalid_json")

	default:
		return fieldErr(fieldPath, "INVALID_TYPE", "err.customfield.invalid_type")
	}
}

func fieldErr(field, code, i18nKey string) *errv1.FieldErrorInfo {
	return &errv1.FieldErrorInfo{
		Field:   field,
		Code:    code,
		I18NKey: i18nKey,
	}
}

func isEmptyValue(val any, exists bool) bool {
	if !exists || val == nil {
		return true
	}
	switch v := val.(type) {
	case string:
		return strings.TrimSpace(v) == ""
	case []any:
		return len(v) == 0
	case map[string]any:
		return len(v) == 0
	}
	return false
}

func toInt64(val any) (int64, bool) {
	switch v := val.(type) {
	case int:
		return int64(v), true
	case int32:
		return int64(v), true
	case int64:
		return v, true
	case float64:
		if float64(int64(v)) != v {
			return 0, false
		}
		return int64(v), true
	case json.Number:
		i, err := v.Int64()
		return i, err == nil
	case string:
		i, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
		return i, err == nil
	default:
		return 0, false
	}
}

func toDecimal(val any) (decimal.Decimal, bool) {
	switch v := val.(type) {
	case int:
		return decimal.NewFromInt(int64(v)), true
	case int64:
		return decimal.NewFromInt(v), true
	case float64:
		return decimal.NewFromFloat(v), true
	case json.Number:
		d, err := decimal.NewFromString(v.String())
		return d, err == nil
	case string:
		d, err := decimal.NewFromString(strings.TrimSpace(v))
		return d, err == nil
	default:
		return decimal.Zero, false
	}
}

func normalizeAndValidateOptions(fieldType, raw string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []byte("{}"), nil
	}
	if !json.Valid([]byte(trimmed)) {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "options_json", Code: "INVALID_JSON", I18NKey: "err.validation.invalid_json",
		})
	}
	opts, err := parseFieldOptions([]byte(trimmed))
	if err != nil {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "options_json", Code: "INVALID_FORMAT", I18NKey: "err.validation.failed",
		})
	}
	if opts.Regex != "" {
		if _, err := regexp.Compile(opts.Regex); err != nil {
			return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field: "options_json", Code: "INVALID_REGEX", I18NKey: "err.customfield.invalid_regex",
			})
		}
	}
	if fieldType == TypeSelect && len(opts.Options) == 0 {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "options_json", Code: "REQUIRED", I18NKey: "err.customfield.select_options_required",
		})
	}
	return []byte(trimmed), nil
}

func parseFieldOptions(raw []byte) (FieldOptions, error) {
	if len(raw) == 0 {
		return FieldOptions{}, nil
	}
	var opts FieldOptions
	err := json.Unmarshal(raw, &opts)
	return opts, err
}

func definitionToProto(d db.CoreCustomFieldDefinition) *customfieldv1.CustomFieldDefinition {
	item := &customfieldv1.CustomFieldDefinition{
		Id:           d.ID.String(),
		TenantId:     d.TenantID.String(),
		EntityType:   d.EntityType,
		FieldKey:     d.FieldKey,
		Label:        d.Label,
		I18NKey:      d.I18nKey.String,
		FieldType:    d.FieldType,
		OptionsJson:  string(d.OptionsJson),
		IsRequired:   d.IsRequired,
		DisplayOrder: d.DisplayOrder,
		IsActive:     d.IsActive,
		Version:      d.Version,
	}
	if d.CreatedAt.Valid {
		item.CreatedAt = timestamppb.New(d.CreatedAt.Time.UTC())
	}
	if d.UpdatedAt.Valid {
		item.UpdatedAt = timestamppb.New(d.UpdatedAt.Time.UTC())
	}
	return item
}
