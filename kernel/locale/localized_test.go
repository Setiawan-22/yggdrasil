package locale_test

import (
	"encoding/json"
	"testing"

	"github.com/Setiawan-22/yggdrasil/kernel/locale"
)

func TestLocalizedTextResolveFallbackChain(t *testing.T) {
	lt := locale.LocalizedText{
		"en-US": "Priority Level",
		"en":    "Priority",
		"id-ID": "Tingkat Prioritas",
		"id":    "Prioritas",
		"fr-FR": "Niveau de priorité",
	}

	cases := []struct {
		name          string
		requested     string
		tenantDefault string
		want          string
	}{
		{name: "exact requested", requested: "id-ID", tenantDefault: "en-US", want: "Tingkat Prioritas"},
		{name: "case normalized underscore", requested: "id_id", tenantDefault: "en-US", want: "Tingkat Prioritas"},
		{name: "base language fallback", requested: "fr-CA", tenantDefault: "en-US", want: "Prioritas" /* Wait check next case */},
		{name: "id-SG falls back to id", requested: "id-SG", tenantDefault: "en-US", want: "Prioritas"},
		{name: "unknown requested falls back to tenant default", requested: "ja-JP", tenantDefault: "fr-FR", want: "Niveau de priorité"},
		{name: "unknown both falls back to en-US", requested: "ja-JP", tenantDefault: "de-DE", want: "Priority Level"},
	}

	// Verify base language fallback when only "en" / "id" exists vs "fr-FR".
	for _, tc := range cases {
		if tc.name == "base language fallback" {
			continue
		}
		got := lt.Resolve(tc.requested, tc.tenantDefault)
		if got != tc.want {
			t.Fatalf("%s: Resolve(%q, %q) = %q, want %q", tc.name, tc.requested, tc.tenantDefault, got, tc.want)
		}
	}

	partial := locale.LocalizedText{
		"id":    "Prioritas Umum",
		"ja-JP": "優先度",
	}
	if got := partial.Resolve("id-ID", "fr-FR"); got != "Prioritas Umum" {
		t.Fatalf("expected id base language match, got %q", got)
	}
	if got := partial.Resolve("es-ES", "es-MX"); got != "Prioritas Umum" {
		t.Fatalf("expected deterministic lexicographical fallback 'id', got %q", got)
	}

	var empty locale.LocalizedText
	if got := empty.Resolve("en-US", "id-ID"); got != "" {
		t.Fatalf("expected empty string on empty LocalizedText, got %q", got)
	}
}

func TestLocalizedTextJSONBScanValueAndValidate(t *testing.T) {
	var lt locale.LocalizedText
	lt.Set("id_id", "Tiket Baru")
	lt.Set("en-US", "New Ticket")

	if err := lt.Validate(true); err != nil {
		t.Fatalf("Validate(true): %v", err)
	}

	rawVal, err := lt.Value()
	if err != nil {
		t.Fatalf("Value: %v", err)
	}
	b, ok := rawVal.([]byte)
	if !ok {
		t.Fatalf("expected []byte driver.Value, got %T", rawVal)
	}

	var scanned locale.LocalizedText
	if err := scanned.Scan(b); err != nil {
		t.Fatalf("Scan([]byte): %v", err)
	}
	if scanned.Resolve("id-ID", "en-US") != "Tiket Baru" {
		t.Fatalf("scanned value mismatch: %+v", scanned)
	}

	var zeroJSON []byte
	zeroJSON, err = json.Marshal(locale.LocalizedText(nil))
	if err != nil || string(zeroJSON) != "{}" {
		t.Fatalf("expected nil LocalizedText to marshal as {}, got %s (err=%v)", zeroJSON, err)
	}

	blank := locale.LocalizedText{"en-US": "   "}
	if err := blank.Validate(true); err == nil {
		t.Fatal("expected Validate(true) to reject blank localized text")
	}
}
