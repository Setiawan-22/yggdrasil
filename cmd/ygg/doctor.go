package main

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type doctorStatus string

const (
	doctorOK   doctorStatus = "OK"
	doctorWarn doctorStatus = "WARN"
	doctorFail doctorStatus = "FAIL"
)

type doctorCheck struct {
	Name    string       `json:"name"`
	Status  doctorStatus `json:"status"`
	Details string       `json:"details"`
}

func runDoctor(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dsnFlag := fs.String("dsn", "", "PostgreSQL DSN (defaults to YGG_MIGRATE_DSN / DATABASE_URL / local dev DSN)")
	jsonFlag := fs.Bool("json", false, "Emit diagnostics as JSON")
	skipDB := fs.Bool("skip-db", false, "Skip PostgreSQL connectivity and schema checks")

	pos, err := parseFlagsAndPositionals(fs, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return errUsage("usage: ygg doctor [--dsn <postgres-dsn>] [--json] [--skip-db]")
	}

	checks := runToolchainChecks()
	checks = append(checks, checkVaultMasterKey(os.Getenv("YGG_VAULT_MASTER_KEY")))

	if !*skipDB {
		dsn := resolveMigrateDSN(*dsnFlag)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		checks = append(checks, runPostgresDiagnostics(ctx, dsn)...)
	}

	hasFail := false
	for _, c := range checks {
		if c.Status == doctorFail {
			hasFail = true
		}
	}

	if *jsonFlag {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(map[string]any{
			"ok":     !hasFail,
			"checks": checks,
		}); err != nil {
			return err
		}
	} else {
		_, _ = fmt.Fprintln(stdout, "Yggdrasil Doctor Diagnostics")
		_, _ = fmt.Fprintln(stdout, "----------------------------")
		for _, c := range checks {
			_, _ = fmt.Fprintf(stdout, "[%-4s] %-26s %s\n", c.Status, c.Name, c.Details)
		}
	}

	if hasFail {
		return errors.New("doctor detected one or more failing checks")
	}
	return nil
}

func runToolchainChecks() []doctorCheck {
	tools := []struct {
		bin      string
		required bool
	}{
		{"go", true},
		{"sqlc", false},
		{"buf", false},
		{"pnpm", false},
		{"pg_dump", false},
	}

	out := make([]doctorCheck, 0, len(tools))
	for _, t := range tools {
		path, err := exec.LookPath(t.bin)
		if err == nil {
			out = append(out, doctorCheck{Name: "tool:" + t.bin, Status: doctorOK, Details: path})
			continue
		}
		st := doctorWarn
		if t.required {
			st = doctorFail
		}
		out = append(out, doctorCheck{Name: "tool:" + t.bin, Status: st, Details: "not found in PATH"})
	}
	return out
}

func checkVaultMasterKey(raw string) doctorCheck {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return doctorCheck{
			Name:    "env:YGG_VAULT_MASTER_KEY",
			Status:  doctorWarn,
			Details: "unset (required for vault & privacy DEK wrapping in production)",
		}
	}
	if err := validateVaultMasterKeyFormat(trimmed); err != nil {
		return doctorCheck{
			Name:    "env:YGG_VAULT_MASTER_KEY",
			Status:  doctorFail,
			Details: err.Error(),
		}
	}
	return doctorCheck{
		Name:    "env:YGG_VAULT_MASTER_KEY",
		Status:  doctorOK,
		Details: "valid versioned 32-byte key format",
	}
}

func validateVaultMasterKeyFormat(raw string) error {
	first := strings.Split(raw, ",")[0]
	parts := strings.SplitN(strings.TrimSpace(first), ":", 2)
	if len(parts) != 2 {
		return errors.New("invalid format: expected <version>:<64-hex-chars>")
	}
	ver, err := strconv.Atoi(strings.TrimSpace(parts[0]))
	if err != nil || ver < 1 {
		return errors.New("invalid key version: must be >= 1")
	}
	keyBytes, err := hex.DecodeString(strings.TrimSpace(parts[1]))
	if err != nil || len(keyBytes) != 32 {
		return errors.New("invalid key material: expected 32 bytes (64 hex chars)")
	}
	return nil
}

func runPostgresDiagnostics(ctx context.Context, dsn string) []doctorCheck {
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return []doctorCheck{{
			Name:    "db:connection",
			Status:  doctorFail,
			Details: fmt.Sprintf("connect failed: %v", err),
		}}
	}
	defer func() { _ = conn.Close(context.Background()) }()

	var checks []doctorCheck
	var pgVer string
	if err := conn.QueryRow(ctx, "SHOW server_version").Scan(&pgVer); err != nil {
		checks = append(checks, doctorCheck{Name: "db:connection", Status: doctorFail, Details: err.Error()})
		return checks
	}
	checks = append(checks, doctorCheck{Name: "db:connection", Status: doctorOK, Details: "PostgreSQL " + pgVer})

	for _, ext := range []string{"ltree", "pg_trgm"} {
		var installed bool
		if err := conn.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM pg_extension WHERE extname = $1)", ext).Scan(&installed); err != nil {
			checks = append(checks, doctorCheck{Name: "db:ext:" + ext, Status: doctorWarn, Details: err.Error()})
		} else if !installed {
			checks = append(checks, doctorCheck{Name: "db:ext:" + ext, Status: doctorWarn, Details: "extension not installed"})
		} else {
			checks = append(checks, doctorCheck{Name: "db:ext:" + ext, Status: doctorOK, Details: "installed"})
		}
	}

	rows, err := conn.Query(ctx, `
		SELECT n.nspname || '.' || c.relname AS fqname,
		       c.relrowsecurity,
		       c.relforcerowsecurity,
		       (n.nspname = 'core' AND c.relname IN (
		           'auth_tokens', 'seeder_history', 'audit_logs', 'outbox_events',
		           'notifications', 'webhook_deliveries', 'report_runs', 'bulk_jobs',
		           'entity_activities', 'entity_attachments', 'reference_registry',
		           'sequences', 'tenant_usage_metrics'
		       )) AS is_system_or_append_only,
		       EXISTS (
		           SELECT 1 FROM pg_trigger t
		           WHERE t.tgrelid = c.oid AND NOT t.tgisinternal AND t.tgname LIKE '%audit%'
		       ) AS has_audit
		FROM pg_class c
		JOIN pg_namespace n ON n.oid = c.relnamespace
		WHERE c.relkind = 'r'
		  AND NOT c.relispartition
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema', 'pg_toast')
		  AND EXISTS (
		      SELECT 1 FROM pg_attribute a
		      WHERE a.attrelid = c.oid AND a.attname = 'tenant_id' AND NOT a.attisdropped
		  )
		ORDER BY fqname`)
	if err != nil {
		checks = append(checks, doctorCheck{Name: "db:rls_audit", Status: doctorWarn, Details: err.Error()})
		return checks
	}
	defer rows.Close()

	var totalTenantTables int
	var missingRLS []string
	var missingAudit []string
	for rows.Next() {
		var fq string
		var rls, forceRLS, isSysAppendOnly, hasAudit bool
		if scanErr := rows.Scan(&fq, &rls, &forceRLS, &isSysAppendOnly, &hasAudit); scanErr != nil {
			continue
		}
		if fq == "core.auth_tokens" || fq == "core.seeder_history" {
			continue
		}
		totalTenantTables++
		if !rls || !forceRLS {
			missingRLS = append(missingRLS, fq)
		}
		if !isSysAppendOnly && !hasAudit {
			missingAudit = append(missingAudit, fq)
		}
	}
	if len(missingRLS) > 0 {
		checks = append(checks, doctorCheck{
			Name:    "db:tenant_rls",
			Status:  doctorFail,
			Details: "missing ENABLE+FORCE RLS on: " + strings.Join(missingRLS, ", "),
		})
	} else {
		checks = append(checks, doctorCheck{
			Name:    "db:tenant_rls",
			Status:  doctorOK,
			Details: fmt.Sprintf("%d tenant-scoped table(s) enforce RLS", totalTenantTables),
		})
	}

	if len(missingAudit) > 0 {
		checks = append(checks, doctorCheck{
			Name:    "db:audit_triggers",
			Status:  doctorWarn,
			Details: "no audit trigger found on: " + strings.Join(missingAudit, ", "),
		})
	} else {
		checks = append(checks, doctorCheck{
			Name:    "db:audit_triggers",
			Status:  doctorOK,
			Details: fmt.Sprintf("%d tenant-scoped table(s) have audit triggers", totalTenantTables),
		})
	}

	return checks
}
