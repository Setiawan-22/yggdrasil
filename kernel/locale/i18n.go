package locale

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"
	"unicode"

	"github.com/shopspring/decimal"
)

const defaultLocaleTag = "en-US"

var defaultMessages = map[string]map[string]string{
	"en-US": {
		"err.validation.failed":                "Validation failed ({count, plural, one {# error} other {# errors}}).",
		"err.validation.required":              "Field {field} is required.",
		"err.validation.min_len":               "Field {field} is too short.",
		"err.validation.max_len":               "Field {field} is too long.",
		"err.iam.unauthenticated":              "Authentication is required.",
		"err.iam.permission_denied":            "You do not have permission to perform this action.",
		"err.iam.invalid_credentials":          "Invalid email or password.",
		"err.iam.account_inactive":             "Your account is inactive.",
		"err.iam.tenant_access_denied":         "You do not have access to this tenant.",
		"err.iam.invalid_refresh_token":        "Session refresh token is invalid or expired.",
		"err.iam.org_unit_not_found":           "Organization unit was not found.",
		"err.resource.not_found":               "The requested resource was not found.",
		"err.resource.already_exists":          "The resource already exists.",
		"err.concurrency.version_conflict":     "Data has been updated by another user. Reload the latest version.",
		"err.integrity.reference_in_use":       "{target_entity} cannot be deleted because it is referenced by {count, plural, one {# other record} other {# other records}}.",
		"err.workflow.invalid_transition":      "The requested state transition is not allowed.",
		"err.resiliency.rate_limited":          "Too many requests. Please try again later.",
		"err.resiliency.unavailable":           "Service is temporarily unavailable. Please try again.",
		"err.system.internal":                  "An internal error occurred.",
		"err.user.email_exists":                "An account with this email already exists.",
		"err.tenant.slug_exists":               "This tenant slug is already in use.",
		"err.org_unit.code_exists":             "This organization unit code already exists.",
		"err.group.code_exists":                "This group code already exists.",
		"err.membership.already_exists":        "User is already a member of this tenant.",
		"err.role.code_exists":                 "This role code already exists.",
		"err.cedar_policy.policy_id_exists":    "This policy ID already exists.",
		"err.service_account.name_exists":      "This service account name already exists.",
		"err.outbox.duplicate_idempotency_key": "Duplicate idempotency key.",
		"err.file.object_key_exists":           "This file object key already exists.",
	},
	"id-ID": {
		"err.validation.failed":                "Validasi gagal ({count} kesalahan).",
		"err.validation.required":              "Kolom {field} wajib diisi.",
		"err.validation.min_len":               "Kolom {field} terlalu pendek.",
		"err.validation.max_len":               "Kolom {field} terlalu panjang.",
		"err.iam.unauthenticated":              "Autentikasi diperlukan.",
		"err.iam.permission_denied":            "Anda tidak memiliki izin untuk melakukan aksi ini.",
		"err.iam.invalid_credentials":          "Email atau kata sandi tidak valid.",
		"err.iam.account_inactive":             "Akun Anda tidak aktif.",
		"err.iam.tenant_access_denied":         "Anda tidak memiliki akses ke tenant ini.",
		"err.iam.invalid_refresh_token":        "Token refresh sesi tidak valid atau kedaluwarsa.",
		"err.iam.org_unit_not_found":           "Unit organisasi tidak ditemukan.",
		"err.resource.not_found":               "Data yang diminta tidak ditemukan.",
		"err.resource.already_exists":          "Data sudah terdaftar.",
		"err.concurrency.version_conflict":     "Data telah diperbarui pengguna lain. Muat ulang data terbaru.",
		"err.integrity.reference_in_use":       "{target_entity} tidak dapat dihapus karena masih direferensikan oleh {count, plural, other {# entitas lain}}.",
		"err.workflow.invalid_transition":      "Perubahan status tidak diizinkan.",
		"err.resiliency.rate_limited":          "Terlalu banyak permintaan. Silakan coba lagi nanti.",
		"err.resiliency.unavailable":           "Layanan sedang tidak tersedia. Silakan coba lagi.",
		"err.system.internal":                  "Terjadi kesalahan internal pada sistem.",
		"err.user.email_exists":                "Email ini sudah terdaftar.",
		"err.tenant.slug_exists":               "Slug tenant ini sudah digunakan.",
		"err.org_unit.code_exists":             "Kode unit organisasi ini sudah ada.",
		"err.group.code_exists":                "Kode grup ini sudah ada.",
		"err.membership.already_exists":        "Pengguna sudah menjadi anggota tenant ini.",
		"err.role.code_exists":                 "Kode peran ini sudah ada.",
		"err.cedar_policy.policy_id_exists":    "ID kebijakan ini sudah ada.",
		"err.service_account.name_exists":      "Nama akun layanan ini sudah ada.",
		"err.outbox.duplicate_idempotency_key": "Kunci idempotensi duplikat.",
		"err.file.object_key_exists":           "Kunci objek file ini sudah ada.",
	},
}

// Catalog stores ICU MessageFormat translation bundles keyed by normalized BCP-47 locale tag.
type Catalog struct {
	mu      sync.RWMutex
	bundles map[string]map[string]string
}

// NewCatalog returns an empty thread-safe message Catalog.
func NewCatalog() *Catalog {
	return &Catalog{
		bundles: make(map[string]map[string]string),
	}
}

// DefaultCatalog returns a Catalog pre-populated with Yggdrasil core id-ID and en-US messages.
func DefaultCatalog() *Catalog {
	c := NewCatalog()
	for tag, entries := range defaultMessages {
		c.Register(tag, entries)
	}
	return c
}

// Register adds or updates messages for localeTag (e.g. "id-ID", "id", "en-US").
func (c *Catalog) Register(localeTag string, entries map[string]string) {
	if c == nil || len(entries) == 0 {
		return
	}
	norm := normalizeLocaleKey(localeTag)
	if norm == "" {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	bundle := c.bundles[norm]
	if bundle == nil {
		bundle = make(map[string]string, len(entries))
		c.bundles[norm] = bundle
	}
	for k, v := range entries {
		bundle[k] = v
	}
}

// Format resolves key with BCP-47 locale fallback (e.g. id-ID -> id -> en-US -> key)
// and formats {name} interpolations and {count, plural, ...} blocks.
func (c *Catalog) Format(localeTag, key string, params map[string]any) string {
	if c == nil || key == "" {
		return key
	}

	tmpl, resolvedLocale, ok := c.lookup(localeTag, key)
	if !ok {
		return key
	}
	return formatICUMessage(tmpl, resolvedLocale, params, "")
}

func (c *Catalog) lookup(localeTag, key string) (string, string, bool) {
	candidates := localeFallbackChain(localeTag)

	c.mu.RLock()
	defer c.mu.RUnlock()

	for _, tag := range candidates {
		if bundle, ok := c.bundles[normalizeLocaleKey(tag)]; ok {
			if msg, found := bundle[key]; found {
				return msg, tag, true
			}
		}
	}
	return "", "", false
}

func localeFallbackChain(localeTag string) []string {
	clean := canonicalTag(localeTag)
	var chain []string
	seen := make(map[string]struct{}, 4)
	add := func(t string) {
		k := normalizeLocaleKey(t)
		if k == "" {
			return
		}
		if _, exists := seen[k]; !exists {
			seen[k] = struct{}{}
			chain = append(chain, t)
		}
	}

	if clean != "" {
		parts := strings.Split(clean, "-")
		for i := len(parts); i >= 1; i-- {
			add(strings.Join(parts[:i], "-"))
		}
	}
	add(defaultLocaleTag)
	add("en")
	return chain
}

func canonicalTag(tag string) string {
	t := strings.TrimSpace(tag)
	if t == "" {
		return ""
	}
	t = strings.ReplaceAll(t, "_", "-")
	parts := strings.Split(t, "-")
	var cleaned []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			cleaned = append(cleaned, p)
		}
	}
	return strings.Join(cleaned, "-")
}

func normalizeLocaleKey(tag string) string {
	return strings.ToLower(canonicalTag(tag))
}

func formatICUMessage(tmpl, localeTag string, params map[string]any, poundValue string) string {
	var b strings.Builder
	b.Grow(len(tmpl))

	inQuote := false
	i := 0
	for i < len(tmpl) {
		ch := tmpl[i]
		if ch == '\'' {
			if i+1 < len(tmpl) && tmpl[i+1] == '\'' {
				b.WriteByte('\'')
				i += 2
				continue
			}
			if inQuote {
				inQuote = false
				i++
				continue
			}
			if i+1 < len(tmpl) && isICUSpecial(tmpl[i+1]) {
				inQuote = true
				i++
				continue
			}
			b.WriteByte('\'')
			i++
			continue
		}
		if inQuote {
			b.WriteByte(ch)
			i++
			continue
		}
		if ch == '#' && poundValue != "" {
			b.WriteString(poundValue)
			i++
			continue
		}
		if ch != '{' {
			b.WriteByte(ch)
			i++
			continue
		}

		end := findMatchingBrace(tmpl, i)
		if end < 0 {
			b.WriteString(tmpl[i:])
			break
		}

		inner := tmpl[i+1 : end]
		b.WriteString(evalICUBlock(inner, localeTag, params))
		i = end + 1
	}

	return b.String()
}

func isICUSpecial(c byte) bool {
	return c == '{' || c == '}' || c == '#' || c == '|'
}

func findMatchingBrace(s string, openIdx int) int {
	depth := 0
	inQuote := false
	for i := openIdx; i < len(s); i++ {
		if s[i] == '\'' {
			if i+1 < len(s) && s[i+1] == '\'' {
				i++
				continue
			}
			if inQuote {
				inQuote = false
				continue
			}
			if i+1 < len(s) && isICUSpecial(s[i+1]) {
				inQuote = true
				continue
			}
			continue
		}
		if inQuote {
			continue
		}
		if s[i] == '{' {
			depth++
		} else if s[i] == '}' {
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

func evalICUBlock(inner, localeTag string, params map[string]any) string {
	comma1 := strings.IndexByte(inner, ',')
	if comma1 < 0 {
		name := strings.TrimSpace(inner)
		if val, ok := params[name]; ok && val != nil {
			return formatParamValue(val)
		}
		return "{" + inner + "}"
	}

	varName := strings.TrimSpace(inner[:comma1])
	rest := inner[comma1+1:]
	comma2 := strings.IndexByte(rest, ',')
	if comma2 < 0 {
		if val, ok := params[varName]; ok && val != nil {
			return formatParamValue(val)
		}
		return "{" + inner + "}"
	}

	argType := strings.TrimSpace(rest[:comma2])
	casesText := rest[comma2+1:]
	if argType != "plural" {
		if val, ok := params[varName]; ok && val != nil {
			return formatParamValue(val)
		}
		return "{" + inner + "}"
	}

	options := parsePluralOptions(casesText)
	if len(options) == 0 {
		return "{" + inner + "}"
	}

	rawVal, exists := params[varName]
	numVal, isNum := toNumericValue(rawVal)
	poundStr := ""
	if exists && rawVal != nil {
		poundStr = formatParamValue(rawVal)
	}

	if isNum && math.Trunc(numVal) == numVal {
		exactKey := "=" + strconv.FormatInt(int64(numVal), 10)
		if body, ok := options[exactKey]; ok {
			return formatICUMessage(body, localeTag, params, poundStr)
		}
	}

	if isNum {
		cat := pluralCategory(localeTag, numVal)
		if body, ok := options[cat]; ok {
			return formatICUMessage(body, localeTag, params, poundStr)
		}
	}

	if body, ok := options["other"]; ok {
		return formatICUMessage(body, localeTag, params, poundStr)
	}
	return "{" + inner + "}"
}

func parsePluralOptions(s string) map[string]string {
	out := make(map[string]string)
	i := 0
	for i < len(s) {
		for i < len(s) && unicode.IsSpace(rune(s[i])) {
			i++
		}
		if i >= len(s) {
			break
		}
		keyStart := i
		for i < len(s) && !unicode.IsSpace(rune(s[i])) && s[i] != '{' {
			i++
		}
		key := strings.TrimSpace(s[keyStart:i])
		for i < len(s) && unicode.IsSpace(rune(s[i])) {
			i++
		}
		if i >= len(s) || s[i] != '{' {
			break
		}
		end := findMatchingBrace(s, i)
		if end < 0 {
			break
		}
		out[key] = s[i+1 : end]
		i = end + 1
	}
	return out
}

func pluralCategory(localeTag string, n float64) string {
	lang := strings.ToLower(canonicalTag(localeTag))
	if idx := strings.IndexByte(lang, '-'); idx > 0 {
		lang = lang[:idx]
	}

	switch lang {
	case "id", "ja", "ko", "zh", "vi", "th":
		// CLDR Indonesian and East/Southeast Asian cardinal plural rules use "other" for all counts.
		return "other"
	default:
		if n == 1 {
			return "one"
		}
		return "other"
	}
}

func toNumericValue(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint32:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, !math.IsNaN(n) && !math.IsInf(n, 0)
	case decimal.Decimal:
		f, _ := n.Float64()
		return f, true
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(n), 64)
		if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
			return 0, false
		}
		return f, true
	default:
		return 0, false
	}
}

func formatParamValue(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case decimal.Decimal:
		return val.String()
	default:
		return fmt.Sprint(val)
	}
}
