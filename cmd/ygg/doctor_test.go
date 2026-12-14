package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestValidateVaultMasterKeyFormat(t *testing.T) {
	valid := "1:" + strings.Repeat("ab", 32)
	if err := validateVaultMasterKeyFormat(valid); err != nil {
		t.Fatalf("expected valid key, got %v", err)
	}
	if err := validateVaultMasterKeyFormat("bad-key"); err == nil {
		t.Fatal("expected error for malformed key")
	}
	if err := validateVaultMasterKeyFormat("0:" + strings.Repeat("ab", 32)); err == nil {
		t.Fatal("expected error for version < 1")
	}
	if err := validateVaultMasterKeyFormat("1:abcd"); err == nil {
		t.Fatal("expected error for short key material")
	}
}

func TestRunDoctor_SkipDBJSON(t *testing.T) {
	t.Setenv("YGG_VAULT_MASTER_KEY", "1:"+strings.Repeat("01", 32))
	var out, errOut bytes.Buffer
	if err := runDoctor([]string{"--skip-db", "--json"}, &out, &errOut); err != nil {
		t.Fatalf("runDoctor failed: %v (stderr=%s)", err, errOut.String())
	}

	var parsed struct {
		OK     bool          `json:"ok"`
		Checks []doctorCheck `json:"checks"`
	}
	if err := json.Unmarshal(out.Bytes(), &parsed); err != nil {
		t.Fatalf("decode JSON output: %v\nraw=%s", err, out.String())
	}
	if !parsed.OK || len(parsed.Checks) == 0 {
		t.Fatalf("unexpected doctor JSON payload: %+v", parsed)
	}
}
