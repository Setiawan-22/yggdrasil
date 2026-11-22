package testkit

import (
	"strings"
	"testing"
)

func TestCheckAuditPayloadRedaction(t *testing.T) {
	cleanPayloads := [][]byte{
		nil,
		[]byte("null"),
		[]byte(`{"id":"123","email":"a@b.test","meta":{"nested":"safe","items":[{"label":"password_hint"}]}}`),
	}
	for _, raw := range cleanPayloads {
		if err := checkAuditPayloadRedaction("new_data", raw); err != nil {
			t.Fatalf("expected clean payload %q to pass, got %v", string(raw), err)
		}
	}

	forbiddenKeys := []string{
		"password_hash",
		"token_hash",
		"refresh_token_hash",
		"csrf_token_hash",
		"key_hash",
	}
	for _, key := range forbiddenKeys {
		top := `{"` + key + `":"secret"}`
		if err := checkAuditPayloadRedaction("new_data", []byte(top)); err == nil || !strings.Contains(err.Error(), key) {
			t.Fatalf("expected top-level %q to fail, got err=%v", key, err)
		}
		nested := `{"outer":{"arr":[{"` + strings.ToUpper(key) + `":"secret"}]}}`
		if err := checkAuditPayloadRedaction("old_data", []byte(nested)); err == nil || !strings.Contains(strings.ToLower(err.Error()), key) {
			t.Fatalf("expected nested %q to fail, got err=%v", key, err)
		}
	}
}
