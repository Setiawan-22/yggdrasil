package testkit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

var forbiddenAuditCredentialFields = map[string]struct{}{
	"password_hash":      {},
	"token_hash":         {},
	"refresh_token_hash": {},
	"csrf_token_hash":    {},
	"key_hash":           {},
}

var maskedAuditSecretFields = map[string]struct{}{
	"ciphertext":    {},
	"nonce":         {},
	"encrypted_dek": {},
	"dek_nonce":     {},
}

// AssertRLSIsolated verifies strict PostgreSQL Row-Level Security isolation:
//  1. tenantATx sees > 0 rows
//  2. tenantBTx sees 0 rows
//  3. WithinSystemTx (empty app.tenant_id) sees 0 rows
//  4. raw env.Pool transaction without app.tenant_id sees 0 rows (fail-closed)
func AssertRLSIsolated(
	t *testing.T,
	ctx context.Context,
	env *Env,
	tenantATx, tenantBTx txmanager.TxContext,
	countVisible func(tx pgx.Tx) (int, error),
) {
	t.Helper()
	requireEnv(t, env)
	ctx = nonNilCtx(ctx)

	if countVisible == nil {
		t.Fatalf("testkit.AssertRLSIsolated: countVisible callback is required")
	}
	if tenantATx.TenantID == uuid.Nil || tenantBTx.TenantID == uuid.Nil {
		t.Fatalf("testkit.AssertRLSIsolated: both tenantATx and tenantBTx must have non-nil TenantID")
	}
	if tenantATx.TenantID == tenantBTx.TenantID {
		t.Fatalf("testkit.AssertRLSIsolated: tenantATx and tenantBTx must have distinct TenantIDs (%s)", tenantATx.TenantID)
	}

	var countA int
	if err := env.TxManager.WithinTx(ctx, tenantATx, func(tx pgx.Tx) error {
		var err error
		countA, err = countVisible(tx)
		return err
	}); err != nil {
		t.Fatalf("testkit.AssertRLSIsolated: tenantA query failed: %v", err)
	}
	if countA <= 0 {
		t.Fatalf("testkit.AssertRLSIsolated: expected tenantA (%s) to see > 0 rows, got %d", tenantATx.TenantID, countA)
	}

	var countB int
	if err := env.TxManager.WithinTx(ctx, tenantBTx, func(tx pgx.Tx) error {
		var err error
		countB, err = countVisible(tx)
		return err
	}); err != nil {
		t.Fatalf("testkit.AssertRLSIsolated: tenantB query failed: %v", err)
	}
	if countB != 0 {
		t.Fatalf("testkit.AssertRLSIsolated: CROSS-TENANT LEAK: tenantB (%s) saw %d rows from tenantA (%s)", tenantBTx.TenantID, countB, tenantATx.TenantID)
	}

	var countSys int
	if err := env.TxManager.WithinSystemTx(ctx, NewTraceID("rls-sys"), uuid.Nil, func(tx pgx.Tx) error {
		var err error
		countSys, err = countVisible(tx)
		return err
	}); err != nil {
		t.Fatalf("testkit.AssertRLSIsolated: WithinSystemTx query failed: %v", err)
	}
	if countSys != 0 {
		t.Fatalf("testkit.AssertRLSIsolated: FAIL-OPEN LEAK: WithinSystemTx saw %d tenant-scoped rows, want 0", countSys)
	}

	rawTx, err := env.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("testkit.AssertRLSIsolated: begin raw pool tx: %v", err)
	}
	defer func() {
		_ = rawTx.Rollback(context.WithoutCancel(ctx))
	}()

	countRaw, err := countVisible(rawTx)
	if err != nil {
		t.Fatalf("testkit.AssertRLSIsolated: raw pool query without app.tenant_id failed: %v", err)
	}
	if countRaw != 0 {
		t.Fatalf("testkit.AssertRLSIsolated: FAIL-OPEN LEAK: raw pool query without app.tenant_id saw %d rows, want 0", countRaw)
	}
}

// AssertAuditLogged queries core.audit_logs via WithinSystemTx, asserts a matching audit
// entry exists for (traceID, schemaName, tableName, action, recordID), and verifies zero
// credential fields appear anywhere in old_data or new_data JSONB.
func AssertAuditLogged(
	t *testing.T,
	ctx context.Context,
	env *Env,
	traceID, schemaName, tableName, action string,
	recordID uuid.UUID,
) db.CoreAuditLog {
	t.Helper()
	requireEnv(t, env)
	ctx = nonNilCtx(ctx)

	if traceID == "" {
		t.Fatalf("testkit.AssertAuditLogged: traceID is required")
	}
	if schemaName == "" || tableName == "" || action == "" {
		t.Fatalf("testkit.AssertAuditLogged: schemaName, tableName, and action are required")
	}
	if recordID == uuid.Nil {
		t.Fatalf("testkit.AssertAuditLogged: recordID must not be uuid.Nil")
	}

	var logs []db.CoreAuditLog
	if err := env.TxManager.WithinSystemTx(ctx, NewTraceID("audit-chk"), uuid.Nil, func(tx pgx.Tx) error {
		var err error
		logs, err = db.New(tx).ListAuditLogsByTraceID(ctx, pgtype.Text{String: traceID, Valid: true})
		return err
	}); err != nil {
		t.Fatalf("testkit.AssertAuditLogged: query core.audit_logs: %v", err)
	}

	var matched []db.CoreAuditLog
	for _, entry := range logs {
		if entry.SchemaName == schemaName &&
			entry.TableName == tableName &&
			entry.Action == action &&
			entry.RecordID.Valid &&
			entry.RecordID.UUID == recordID {
			matched = append(matched, entry)
		}
	}
	if len(matched) == 0 {
		t.Fatalf(
			"testkit.AssertAuditLogged: no matching audit log for trace_id=%q schema=%q table=%q action=%q record_id=%s (found %d logs for trace)",
			traceID, schemaName, tableName, action, recordID, len(logs),
		)
	}

	for _, entry := range matched {
		if err := checkAuditPayloadRedaction("old_data", entry.OldData); err != nil {
			t.Fatalf("testkit.AssertAuditLogged (seq=%d): %v", entry.Seq, err)
		}
		if err := checkAuditPayloadRedaction("new_data", entry.NewData); err != nil {
			t.Fatalf("testkit.AssertAuditLogged (seq=%d): %v", entry.Seq, err)
		}
	}

	return matched[len(matched)-1]
}

func checkAuditPayloadRedaction(column string, raw []byte) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil
	}

	var decoded any
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		return fmt.Errorf("unmarshal %s JSONB: %w", column, err)
	}

	if leakedKey, found := findForbiddenJSONKey(decoded); found {
		return fmt.Errorf("credential field %q leaked in %s JSONB", leakedKey, column)
	}
	return nil
}

func findForbiddenJSONKey(v any) (string, bool) {
	switch node := v.(type) {
	case map[string]any:
		for k, child := range node {
			lowerKey := strings.ToLower(k)
			if _, forbidden := forbiddenAuditCredentialFields[lowerKey]; forbidden {
				return k, true
			}
			if _, masked := maskedAuditSecretFields[lowerKey]; masked {
				strVal, isStr := child.(string)
				if !isStr || strVal != "[REDACTED]" {
					return k, true
				}
				continue
			}
			if leaked, ok := findForbiddenJSONKey(child); ok {
				return leaked, true
			}
		}
	case []any:
		for _, child := range node {
			if leaked, ok := findForbiddenJSONKey(child); ok {
				return leaked, true
			}
		}
	}
	return "", false
}
