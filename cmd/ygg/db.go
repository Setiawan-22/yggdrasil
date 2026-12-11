package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/backup"
)

func runDB(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errUsage("usage: ygg db <backup|restore> [flags]")
	}
	switch args[0] {
	case "backup":
		return runDBBackup(args[1:], stdout, stderr)
	case "restore":
		return runDBRestore(args[1:], stdout, stderr)
	default:
		return errUsage("unknown db subcommand %q (expected backup or restore)", args[0])
	}
}

func runDBBackup(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("db backup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dsnFlag := fs.String("dsn", "", "PostgreSQL connection DSN (defaults to YGG_DATABASE_URL)")
	outFlag := fs.String("out", "", "Output archive file path (default: backups/ygg-<timestamp>.dump)")
	if _, err := parseFlagsAndPositionals(fs, args); err != nil {
		return err
	}

	dsn := resolveDBDSN(*dsnFlag)
	if dsn == "" {
		return fmt.Errorf("missing --dsn or YGG_DATABASE_URL")
	}

	outPath := strings.TrimSpace(*outFlag)
	if outPath == "" {
		outPath = filepath.Join("backups", fmt.Sprintf("ygg-%s.dump", time.Now().UTC().Format("20060102-150405")))
	}
	if err := os.MkdirAll(filepath.Dir(outPath), 0o750); err != nil {
		return fmt.Errorf("create backup directory: %w", err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	runner := backup.ExecRunner{}
	pgVer, err := runner.Dump(ctx, dsn, outPath)
	if err != nil {
		return err
	}
	sum, size, err := fileSHA256(outPath)
	if err != nil {
		return err
	}

	_, _ = fmt.Fprintf(stdout, "backup completed: file=%s size=%d sha256=%s pg_version=%s\n", outPath, size, sum, pgVer)
	return nil
}

func runDBRestore(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("db restore", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dsnFlag := fs.String("dsn", "", "PostgreSQL connection DSN (defaults to YGG_DATABASE_URL)")
	fileFlag := fs.String("file", "", "Path to .dump archive file")
	shaFlag := fs.String("sha256", "", "Expected SHA-256 hex checksum")
	confirmFlag := fs.Bool("confirm", false, "Confirm destructive database restore")
	if _, err := parseFlagsAndPositionals(fs, args); err != nil {
		return err
	}

	if !*confirmFlag {
		return errUsage("restore requires --confirm flag")
	}
	inPath := strings.TrimSpace(*fileFlag)
	if inPath == "" {
		return errUsage("restore requires --file <path>")
	}
	dsn := resolveDBDSN(*dsnFlag)
	if dsn == "" {
		return fmt.Errorf("missing --dsn or YGG_DATABASE_URL")
	}

	actualSHA, _, err := fileSHA256(inPath)
	if err != nil {
		return err
	}
	if exp := strings.TrimSpace(*shaFlag); exp != "" && !strings.EqualFold(actualSHA, exp) {
		return fmt.Errorf("checksum mismatch: got %s, want %s", actualSHA, exp)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Minute)
	defer cancel()

	if err := (backup.ExecRunner{}).Restore(ctx, dsn, inPath); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(stdout, "restore completed: file=%s sha256=%s\n", inPath, actualSHA)
	return nil
}

func resolveDBDSN(flagVal string) string {
	if v := strings.TrimSpace(flagVal); v != "" {
		return v
	}
	if v := strings.TrimSpace(os.Getenv("YGG_DATABASE_URL")); v != "" {
		return v
	}
	return strings.TrimSpace(os.Getenv("DATABASE_URL"))
}

func fileSHA256(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}
