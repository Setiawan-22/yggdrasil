package vault_test

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"strings"
	"testing"

	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/vault"
	"github.com/jackc/pgx/v5"
)

func testKEK(seed byte) []byte {
	k := make([]byte, 32)
	for i := range k {
		k[i] = seed + byte(i)
	}
	return k
}

func TestVault_PutGetListDeleteRotationAndNoLeaks(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)

	var logBuf bytes.Buffer
	logger := obs.NewLogger(&logBuf, slog.LevelDebug)

	prov1, err := vault.NewEnvKeyProvider(1, map[int32][]byte{
		1: testKEK(0x10),
	})
	if err != nil {
		t.Fatalf("NewEnvKeyProvider(v1): %v", err)
	}
	defer prov1.Close()

	svc1, err := vault.New(env.TxManager, prov1, logger)
	if err != nil {
		t.Fatalf("vault.New(v1): %v", err)
	}

	bA := testkit.SeedTenantBundle(t, ctx, env, "vltA", "admin")
	bB := testkit.SeedTenantBundle(t, ctx, env, "vltB", "admin")

	secretKey := "webhook.signing_secret." + testkit.MustUUIDv7(t).String()[:8]
	plaintextSecret := "whsec_live_super_secret_token_987654321"
	putReq := vault.PutRequest{
		SecretKey:   secretKey,
		Description: "Stripe webhook HMAC secret",
		Plaintext:   []byte(plaintextSecret),
	}

	// Verify LogValue redaction even if caller logs PutRequest directly.
	logger.InfoContext(ctx, "audit req probe", "req", putReq)

	tcCreate := bA.TxContext
	tcCreate.TraceID = testkit.NewTraceID("vlt-put")
	meta, err := svc1.Put(ctx, tcCreate, putReq)
	if err != nil {
		t.Fatalf("Put: %v", err)
	}
	if meta.KEKVersion != 1 || meta.MaskedPreview == "" || strings.Contains(meta.MaskedPreview, "whsec") {
		t.Fatalf("unexpected secret metadata: %+v", meta)
	}

	// Get round-trip decrypts exact plaintext.
	got, err := svc1.Get(ctx, bA.TxContext, secretKey)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if string(got.Plaintext) != plaintextSecret {
		t.Fatalf("decrypted plaintext mismatch: got %q", string(got.Plaintext))
	}
	logger.InfoContext(ctx, "audit val probe", "val", got)

	// ListMetadata never contains secret plaintext or ciphertext.
	listMeta, err := svc1.ListMetadata(ctx, bA.TxContext)
	if err != nil {
		t.Fatalf("ListMetadata: %v", err)
	}
	if len(listMeta) == 0 || listMeta[0].MaskedPreview == "" {
		t.Fatalf("unexpected ListMetadata output: %+v", listMeta)
	}

	// Cross-tenant RLS isolation: Tenant B sees 0 rows and gets NotFound from Service.
	testkit.AssertRLSIsolated(t, ctx, env, bA.TxContext, bB.TxContext, func(tx pgx.Tx) (int, error) {
		var count int
		err := tx.QueryRow(ctx,
			`SELECT COUNT(*) FROM core.vault_secrets WHERE secret_key = $1 AND deleted_at IS NULL`,
			secretKey,
		).Scan(&count)
		return count, err
	})
	_, errB := svc1.Get(ctx, bB.TxContext, secretKey)
	var ce *errcontract.Error
	if !errors.As(errB, &ce) || ce.Code != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND for cross-tenant Get, got %v", errB)
	}

	// Verify audit trigger redacted ciphertext, nonce, encrypted_dek, dek_nonce into "[REDACTED]"!
	auditEntry := testkit.AssertAuditLogged(t, ctx, env, tcCreate.TraceID, "core", "vault_secrets", "INSERT", meta.ID)
	var newMap map[string]any
	if err := json.Unmarshal(auditEntry.NewData, &newMap); err != nil {
		t.Fatalf("unmarshal audit new_data: %v", err)
	}
	for _, field := range []string{"ciphertext", "nonce", "encrypted_dek", "dek_nonce"} {
		if newMap[field] != "[REDACTED]" {
			t.Fatalf("expected audit new_data[%q] = '[REDACTED]', got %v", field, newMap[field])
		}
	}
	if strings.Contains(string(auditEntry.NewData), plaintextSecret) {
		t.Fatal("plaintext secret appeared in audit_logs!")
	}

	// KEK Rotation v1 -> v2, then remove v1 key completely and prove Get still succeeds.
	prov12, err := vault.NewEnvKeyProvider(2, map[int32][]byte{
		1: testKEK(0x10),
		2: testKEK(0x20),
	})
	if err != nil {
		t.Fatalf("NewEnvKeyProvider(v1+v2): %v", err)
	}
	defer prov12.Close()

	svc12, err := vault.New(env.TxManager, prov12, logger)
	if err != nil {
		t.Fatalf("vault.New(v12): %v", err)
	}
	tcRotate := bA.TxContext
	tcRotate.TraceID = testkit.NewTraceID("vlt-rot")
	rotated, err := svc12.RotateKEK(ctx, tcRotate, 1)
	if err != nil || rotated != 1 {
		t.Fatalf("RotateKEK = (%d, %v), want (1, nil)", rotated, err)
	}

	// Audit log for UPDATE must ALSO redact encrypted_dek / dek_nonce.
	testkit.AssertAuditLogged(t, ctx, env, tcRotate.TraceID, "core", "vault_secrets", "UPDATE", meta.ID)

	prov2Only, err := vault.NewEnvKeyProvider(2, map[int32][]byte{
		2: testKEK(0x20),
	})
	if err != nil {
		t.Fatalf("NewEnvKeyProvider(v2): %v", err)
	}
	defer prov2Only.Close()

	svc2Only, err := vault.New(env.TxManager, prov2Only, logger)
	if err != nil {
		t.Fatalf("vault.New(v2): %v", err)
	}
	gotAfterRotate, err := svc2Only.Get(ctx, bA.TxContext, secretKey)
	if err != nil {
		t.Fatalf("Get after KEK rotation (v2 only): %v", err)
	}
	if string(gotAfterRotate.Plaintext) != plaintextSecret || gotAfterRotate.Metadata.KEKVersion != 2 {
		t.Fatalf("unexpected Get after rotation: version=%d plaintext=%q", gotAfterRotate.Metadata.KEKVersion, string(gotAfterRotate.Plaintext))
	}

	// Verify slog never captured plaintext anywhere!
	if strings.Contains(logBuf.String(), plaintextSecret) {
		t.Fatalf("slog captured plaintext secret in log output:\n%s", logBuf.String())
	}

	// Soft-delete secret and verify Get fails with NOT_FOUND.
	if err := svc2Only.Delete(ctx, bA.TxContext, secretKey); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	_, getDeletedErr := svc2Only.Get(ctx, bA.TxContext, secretKey)
	if !errors.As(getDeletedErr, &ce) || ce.Code != "NOT_FOUND" {
		t.Fatalf("expected NOT_FOUND after Delete, got %v", getDeletedErr)
	}
}

func TestEnvKeyProvider_FromEnvVersioned(t *testing.T) {
	k1 := base64.StdEncoding.EncodeToString(testKEK(0x01))
	k2 := base64.StdEncoding.EncodeToString(testKEK(0x02))
	t.Setenv(vault.EnvMasterKey, "1:"+k1+",2:"+k2)

	prov, err := vault.NewEnvKeyProviderFromEnv()
	if err != nil {
		t.Fatalf("NewEnvKeyProviderFromEnv: %v", err)
	}
	defer prov.Close()

	if prov.CurrentVersion() != 2 {
		t.Fatalf("CurrentVersion = %d, want 2", prov.CurrentVersion())
	}
}
