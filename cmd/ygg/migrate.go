package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	defaultMigrateDSN       = "postgres://ygg_migrator:ygg_migrator_dev_password@127.0.0.1:5432/yggdrasil?sslmode=disable"
	migrationLockID   int64 = 780102030405
)

type migrationFile struct {
	Version string
	Path    string
}

func runMigrate(args []string, stdout, stderr io.Writer) error {
	fset := flag.NewFlagSet("migrate", flag.ContinueOnError)
	fset.SetOutput(stderr)
	dirFlag := fset.String("dir", ".", "Application root directory")
	dsnFlag := fset.String("dsn", "", "PostgreSQL migrator DSN (or YGG_MIGRATE_DSN / DATABASE_URL)")

	pos, err := parseFlagsAndPositionals(fset, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return errUsage("usage: ygg migrate [--dir <app-dir>] [--dsn <postgres-dsn>]")
	}

	appDir, err := requireExistingDir(*dirFlag)
	if err != nil {
		return err
	}

	dsn := resolveMigrateDSN(*dsnFlag)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	return applyMigrations(ctx, dsn, appDir, stdout)
}

func resolveMigrateDSN(flagVal string) string {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("YGG_MIGRATE_DSN")); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("DATABASE_URL")); v != "" {
		return v
	}
	return defaultMigrateDSN
}

func discoverMigrations(appDir string) ([]migrationFile, error) {
	var files []migrationFile

	coreDir := filepath.Join(appDir, "migrations", "core")
	coreFiles, err := collectSQLFiles(coreDir, "core")
	if err != nil {
		return nil, err
	}
	files = append(files, coreFiles...)

	modulesDir := filepath.Join(appDir, "modules")
	modEntries, err := os.ReadDir(modulesDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return files, nil
		}
		return nil, fmt.Errorf("read modules directory: %w", err)
	}

	var modNames []string
	for _, e := range modEntries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			modNames = append(modNames, e.Name())
		}
	}
	slices.Sort(modNames)

	for _, mod := range modNames {
		modMigDir := filepath.Join(modulesDir, mod, "migrations")
		modFiles, err := collectSQLFiles(modMigDir, "modules/"+mod)
		if err != nil {
			return nil, err
		}
		files = append(files, modFiles...)
	}

	return files, nil
}

func collectSQLFiles(dir, prefix string) ([]migrationFile, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read migrations directory %s: %w", dir, err)
	}

	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".sql") {
			continue
		}
		if e.Type()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("symlink migration file is not allowed: %s", filepath.Join(dir, e.Name()))
		}
		names = append(names, e.Name())
	}
	slices.Sort(names)

	out := make([]migrationFile, 0, len(names))
	for _, name := range names {
		out = append(out, migrationFile{
			Version: prefix + "/" + name,
			Path:    filepath.Join(dir, name),
		})
	}
	return out, nil
}

func applyMigrations(ctx context.Context, dsn, appDir string, stdout io.Writer) error {
	migrations, err := discoverMigrations(appDir)
	if err != nil {
		return err
	}
	if len(migrations) == 0 {
		_, _ = fmt.Fprintln(stdout, "no migrations found")
		return nil
	}

	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect postgres for migrations: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()

	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock($1)`, migrationLockID); err != nil {
		return fmt.Errorf("acquire migration advisory lock: %w", err)
	}
	defer func() {
		_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock($1)`, migrationLockID)
	}()

	if _, err := conn.Exec(ctx, `CREATE SCHEMA IF NOT EXISTS core`); err != nil {
		return fmt.Errorf("ensure core schema: %w", err)
	}
	if _, err := conn.Exec(ctx, `
		CREATE TABLE IF NOT EXISTS core.schema_migrations (
			version TEXT PRIMARY KEY,
			checksum TEXT NOT NULL,
			applied_at TIMESTAMPTZ NOT NULL DEFAULT now()
		)`); err != nil {
		return fmt.Errorf("ensure core.schema_migrations: %w", err)
	}

	appliedCount := 0
	for _, mig := range migrations {
		sqlBytes, err := os.ReadFile(mig.Path)
		if err != nil {
			return fmt.Errorf("read migration %s: %w", mig.Version, err)
		}
		sum := sha256.Sum256(sqlBytes)
		checksum := hex.EncodeToString(sum[:])

		var existingChecksum string
		err = conn.QueryRow(ctx, `SELECT checksum FROM core.schema_migrations WHERE version = $1`, mig.Version).Scan(&existingChecksum)
		if err == nil {
			if existingChecksum != checksum {
				return fmt.Errorf("migration checksum mismatch for %s", mig.Version)
			}
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("query migration state %s: %w", mig.Version, err)
		}

		tx, err := conn.Begin(ctx)
		if err != nil {
			return fmt.Errorf("begin tx for migration %s: %w", mig.Version, err)
		}
		if _, err := tx.Exec(ctx, string(sqlBytes)); err != nil {
			_ = tx.Rollback(context.Background())
			return fmt.Errorf("apply migration %s: %w", mig.Version, err)
		}
		if _, err := tx.Exec(ctx,
			`INSERT INTO core.schema_migrations (version, checksum) VALUES ($1, $2)`,
			mig.Version, checksum,
		); err != nil {
			_ = tx.Rollback(context.Background())
			return fmt.Errorf("record migration %s: %w", mig.Version, err)
		}
		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit migration %s: %w", mig.Version, err)
		}

		appliedCount++
		_, _ = fmt.Fprintf(stdout, "applied %s\n", mig.Version)
	}

	if appliedCount == 0 {
		_, _ = fmt.Fprintln(stdout, "migrations up to date")
	}
	return nil
}
