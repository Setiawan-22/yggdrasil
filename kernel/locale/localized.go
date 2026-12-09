package locale

import (
	"database/sql/driver"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
)

// LocalizedText stores per-locale translations serialized as a PostgreSQL JSONB object
// (for example {"en-US":"Subject","id-ID":"Subjek"}).
type LocalizedText map[string]string

// Set sets or updates the translation for localeTag, skipping blank tags.
func (lt *LocalizedText) Set(localeTag, text string) {
	if lt == nil {
		return
	}
	tag := canonicalTag(localeTag)
	if tag == "" {
		return
	}
	if *lt == nil {
		*lt = make(LocalizedText)
	}
	(*lt)[tag] = text
}

// Clone returns an independent copy of lt.
func (lt LocalizedText) Clone() LocalizedText {
	if lt == nil {
		return nil
	}
	return maps.Clone(lt)
}

// Validate checks localized values and enforces at least one non-empty entry when required.
func (lt LocalizedText) Validate(required bool) error {
	hasNonEmpty := false
	for tag, val := range lt {
		if canonicalTag(tag) == "" {
			return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "localized_text",
				Code:    "INVALID_LOCALE",
				I18NKey: "err.validation.failed",
			})
		}
		if strings.TrimSpace(val) != "" {
			hasNonEmpty = true
		}
	}
	if required && !hasNonEmpty {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "localized_text",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	return nil
}

// Resolve selects the best matching translation using a deterministic fallback chain:
// requestedLocale -> requested language base -> tenantDefaultLocale ->
// tenant default language base -> "en-US" -> "en" -> lexicographically first key.
func (lt LocalizedText) Resolve(requestedLocale, tenantDefaultLocale string) string {
	if len(lt) == 0 {
		return ""
	}

	normalized := make(map[string]string, len(lt))
	keys := make([]string, 0, len(lt))
	for k, v := range lt {
		nk := normalizeLocaleKey(k)
		if nk == "" || strings.TrimSpace(v) == "" {
			continue
		}
		if _, exists := normalized[nk]; !exists {
			normalized[nk] = v
			keys = append(keys, nk)
		}
	}
	if len(normalized) == 0 {
		return ""
	}

	candidates := make([]string, 0, 8)
	appendTagHierarchy := func(tag string) {
		c := canonicalTag(tag)
		if c == "" {
			return
		}
		parts := strings.Split(c, "-")
		for i := len(parts); i >= 1; i-- {
			candidates = append(candidates, normalizeLocaleKey(strings.Join(parts[:i], "-")))
		}
	}

	appendTagHierarchy(requestedLocale)
	appendTagHierarchy(tenantDefaultLocale)
	appendTagHierarchy(defaultLocaleTag)

	for _, cand := range candidates {
		if val, ok := normalized[cand]; ok {
			return val
		}
	}

	// Deterministic tie-breaker: find exact language-prefix match if a region tag exists
	// (e.g. "en-GB" when asking for "en"), otherwise lowest sorted locale key.
	slices.Sort(keys)
	for _, cand := range candidates {
		if !strings.Contains(cand, "-") {
			prefix := cand + "-"
			for _, k := range keys {
				if strings.HasPrefix(k, prefix) {
					return normalized[k]
				}
			}
		}
	}

	return normalized[keys[0]]
}

// MarshalJSON encodes nil LocalizedText as "{}" for consistent JSONB storage.
func (lt LocalizedText) MarshalJSON() ([]byte, error) {
	if lt == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(map[string]string(lt))
}

// UnmarshalJSON decodes JSON objects into lt, replacing null with an empty map.
func (lt *LocalizedText) UnmarshalJSON(data []byte) error {
	if lt == nil {
		return errors.New("locale: nil LocalizedText receiver")
	}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*lt = make(LocalizedText)
		return nil
	}
	var m map[string]string
	if err := json.Unmarshal(data, &m); err != nil {
		return fmt.Errorf("locale: unmarshal LocalizedText: %w", err)
	}
	*lt = LocalizedText(m)
	return nil
}

// Value implements database/sql/driver.Valuer for PostgreSQL JSONB parameters.
func (lt LocalizedText) Value() (driver.Value, error) {
	b, err := lt.MarshalJSON()
	if err != nil {
		return nil, err
	}
	return b, nil
}

// Scan implements database/sql.Scanner for PostgreSQL JSONB columns.
func (lt *LocalizedText) Scan(src any) error {
	if lt == nil {
		return errors.New("locale: nil LocalizedText receiver")
	}
	switch v := src.(type) {
	case nil:
		*lt = make(LocalizedText)
		return nil
	case []byte:
		return lt.UnmarshalJSON(v)
	case string:
		return lt.UnmarshalJSON([]byte(v))
	default:
		return fmt.Errorf("locale: unsupported LocalizedText scan type %T", src)
	}
}
