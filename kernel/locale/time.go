package locale

import (
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
)

// NowUTC returns the current wall-clock time normalized to UTC.
func NowUTC() time.Time {
	return time.Now().UTC()
}

// EnsureUTC converts t to UTC without altering the instant in time.
func EnsureUTC(t time.Time) time.Time {
	return t.UTC()
}

// ParseRFC3339UTC parses an RFC3339 / RFC3339Nano timestamp string and normalizes it to UTC.
func ParseRFC3339UTC(raw string) (time.Time, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return time.Time{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "timestamp",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	parsed, err := time.Parse(time.RFC3339Nano, trimmed)
	if err != nil {
		return time.Time{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "timestamp",
			Code:    "INVALID_TIMESTAMP",
			I18NKey: "err.validation.invalid_timestamp",
		}).WithCause(err)
	}
	return parsed.UTC(), nil
}

// FormatInTimezone formats t in the specified IANA timezone (e.g. "Asia/Jakarta", "UTC").
// If layout is empty, time.RFC3339 is used.
func FormatInTimezone(t time.Time, ianaTZ string, layout string) (string, error) {
	tz := strings.TrimSpace(ianaTZ)
	if tz == "" {
		return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "timezone",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "timezone",
			Code:    "INVALID_TIMEZONE",
			I18NKey: "err.validation.invalid_timezone",
		}).WithCause(fmt.Errorf("locale: load location %q: %w", tz, err))
	}
	if layout == "" {
		layout = time.RFC3339
	}
	return t.In(loc).Format(layout), nil
}
