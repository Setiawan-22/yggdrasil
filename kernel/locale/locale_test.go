package locale_test

import (
	"sync"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/locale"
)

func TestUTCHelpersAndTimezoneFormatting(t *testing.T) {
	now := locale.NowUTC()
	if now.Location() != time.UTC {
		t.Fatalf("NowUTC location = %v, want UTC", now.Location())
	}

	wib := time.FixedZone("WIB", 7*3600)
	local := time.Date(2026, 11, 22, 11, 30, 0, 0, wib)
	utc := locale.EnsureUTC(local)
	if utc.Location() != time.UTC || utc.Hour() != 4 || utc.Minute() != 30 {
		t.Fatalf("EnsureUTC = %v, want 04:30 UTC", utc)
	}

	parsed, err := locale.ParseRFC3339UTC("2026-11-22T11:30:15.123456+07:00")
	if err != nil {
		t.Fatalf("ParseRFC3339UTC: %v", err)
	}
	if parsed.Location() != time.UTC || parsed.Hour() != 4 || parsed.Nanosecond() != 123456000 {
		t.Fatalf("unexpected parsed UTC: %v", parsed)
	}

	for _, bad := range []string{"", "   ", "2026-11-22 11:30:00", "not-a-time"} {
		if _, err := locale.ParseRFC3339UTC(bad); err == nil {
			t.Fatalf("ParseRFC3339UTC(%q) expected error", bad)
		}
	}

	formatted, err := locale.FormatInTimezone(parsed, "Asia/Jakarta", "2006-01-02 15:04:05 -07:00")
	if err != nil {
		t.Fatalf("FormatInTimezone Asia/Jakarta: %v", err)
	}
	if formatted != "2026-11-22 11:30:15 +07:00" {
		t.Fatalf("FormatInTimezone = %q, want 2026-11-22 11:30:15 +07:00", formatted)
	}

	ny, err := locale.FormatInTimezone(parsed, "America/New_York", "")
	if err != nil {
		t.Fatalf("FormatInTimezone America/New_York: %v", err)
	}
	if ny != "2026-11-21T23:30:15-05:00" {
		t.Fatalf("FormatInTimezone NY = %q, want 2026-11-21T23:30:15-05:00", ny)
	}

	for _, badTZ := range []string{"", "  ", "Invalid/Zone_XYZ"} {
		if _, err := locale.FormatInTimezone(parsed, badTZ, time.RFC3339); err == nil {
			t.Fatalf("FormatInTimezone(%q) expected error", badTZ)
		}
	}
}

func TestICUCatalogFallbackInterpolationAndPlural(t *testing.T) {
	cat := locale.DefaultCatalog()

	// 1. Default id-ID & en-US messages with interpolation + plural
	enOne := cat.Format("en-US", "err.integrity.reference_in_use", map[string]any{
		"target_entity": "org_unit",
		"count":         1,
	})
	if enOne != "org_unit cannot be deleted because it is referenced by 1 other record." {
		t.Fatalf("en-US one = %q", enOne)
	}

	enMany := cat.Format("en-US", "err.integrity.reference_in_use", map[string]any{
		"target_entity": "org_unit",
		"count":         3,
	})
	if enMany != "org_unit cannot be deleted because it is referenced by 3 other records." {
		t.Fatalf("en-US many = %q", enMany)
	}

	idMsg := cat.Format("id-ID", "err.integrity.reference_in_use", map[string]any{
		"target_entity": "org_unit",
		"count":         3,
	})
	if idMsg != "org_unit tidak dapat dihapus karena masih direferensikan oleh 3 entitas lain." {
		t.Fatalf("id-ID msg = %q", idMsg)
	}

	// 2. Fallback chain: id-ID -> id -> en-US -> key
	cat.Register("id", map[string]string{
		"greeting.base": "Halo {name}",
	})
	cat.Register("en-US", map[string]string{
		"only.english": "Hello {name}, {count, plural, =0 {no tickets} one {# ticket} other {# tickets}}",
	})

	// id-ID hits "id"
	if got := cat.Format("id_ID", "greeting.base", map[string]any{"name": "Budi"}); got != "Halo Budi" {
		t.Fatalf("id-ID -> id fallback = %q", got)
	}
	// id-ID falls back to en-US (and uses resolved locale en-US plural rules!)
	if got := cat.Format("id-ID", "only.english", map[string]any{"name": "Sari", "count": 1}); got != "Hello Sari, 1 ticket" {
		t.Fatalf("id-ID -> en-US fallback (count=1) = %q", got)
	}
	if got := cat.Format("id-ID", "only.english", map[string]any{"name": "Sari", "count": 0}); got != "Hello Sari, no tickets" {
		t.Fatalf("id-ID -> en-US fallback (=0) = %q", got)
	}
	if got := cat.Format("fr-FR", "only.english", map[string]any{"name": "Jean", "count": 5}); got != "Hello Jean, 5 tickets" {
		t.Fatalf("fr-FR -> en-US fallback (count=5) = %q", got)
	}
	// Unknown key returns key itself
	if got := cat.Format("id-ID", "unknown.translation.key", nil); got != "unknown.translation.key" {
		t.Fatalf("unknown key = %q", got)
	}

	// Nested placeholder inside plural branch + escaped braces
	cat.Register("en-US", map[string]string{
		"nested.msg": "Hi {user}, '{literal}' and {count, plural, one {{user} has # alert} other {{user} has # alerts}}",
	})
	nestedGot := cat.Format("en-US", "nested.msg", map[string]any{"user": "Ani", "count": 2})
	if nestedGot != "Hi Ani, {literal} and Ani has 2 alerts" {
		t.Fatalf("nested ICU msg = %q", nestedGot)
	}

	// Concurrent Register + Format race test
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cat.Register("id-ID", map[string]string{"race.key": "Nilai {v}"})
			_ = cat.Format("id-ID", "race.key", map[string]any{"v": idx})
		}(i)
	}
	wg.Wait()
}
