package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

func defaultBuildOutPath() string {
	if runtime.GOOS == "windows" {
		return filepath.Join("bin", "ygg-app.exe")
	}
	return filepath.Join("bin", "ygg-app")
}

func runBuild(args []string, stdout, stderr io.Writer) error {
	fset := flag.NewFlagSet("build", flag.ContinueOnError)
	fset.SetOutput(stderr)
	dirFlag := fset.String("dir", ".", "Application root directory")
	outFlag := fset.String("out", defaultBuildOutPath(), "Output binary path")
	mainFlag := fset.String("main", "./cmd/server", "Go main package target")

	pos, err := parseFlagsAndPositionals(fset, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return errUsage("usage: ygg build [--dir <app-dir>] [--out <binary-path>] [--main <package>]")
	}

	appDir, err := requireExistingDir(*dirFlag)
	if err != nil {
		return err
	}
	mainPkg, err := validateGoPackageTarget(*mainFlag)
	if err != nil {
		return err
	}
	resolvedOut, err := validateBuildOutputPath(appDir, *outFlag)
	if err != nil {
		return err
	}

	if !fileExists(filepath.Join(appDir, "go.mod")) {
		return fmt.Errorf("go.mod not found in %s", appDir)
	}
	uiDir := filepath.Join(appDir, "ui")
	if !fileExists(filepath.Join(uiDir, "package.json")) {
		return fmt.Errorf("ui/package.json not found in %s", appDir)
	}

	ctx := context.Background()
	if err := runCmdInDir(ctx, appDir, stdout, stderr, "pnpm", "--dir", uiDir, "build"); err != nil {
		return fmt.Errorf("pnpm ui build: %w", err)
	}

	if err := os.MkdirAll(filepath.Dir(resolvedOut), 0o755); err != nil {
		return fmt.Errorf("create output directory: %w", err)
	}
	if err := runCmdInDir(ctx, appDir, stdout, stderr, "go", "build", "-trimpath", "-o", resolvedOut, mainPkg); err != nil {
		return fmt.Errorf("go build: %w", err)
	}

	_, _ = fmt.Fprintf(stdout, "built binary %s\n", resolvedOut)
	return nil
}

func validateGoPackageTarget(raw string) (string, error) {
	pkg := strings.TrimSpace(raw)
	if pkg == "" {
		return "", errors.New("invalid --main: package target is required")
	}
	if strings.ContainsRune(pkg, '\x00') || strings.ContainsAny(pkg, "\r\n") {
		return "", errors.New("invalid --main: contains control characters")
	}
	if strings.HasPrefix(pkg, "-") {
		return "", fmt.Errorf("invalid --main %q: must not start with '-'", pkg)
	}
	for seg := range strings.SplitSeq(filepath.ToSlash(pkg), "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid --main %q: traversal '..' is not allowed", pkg)
		}
	}
	return pkg, nil
}

func validateBuildOutputPath(appDir, raw string) (string, error) {
	out := strings.TrimSpace(raw)
	if out == "" {
		return "", errors.New("invalid --out: output path is required")
	}
	if strings.ContainsRune(out, '\x00') || strings.ContainsAny(out, "\r\n") {
		return "", errors.New("invalid --out: contains control characters")
	}
	if strings.HasPrefix(out, "-") {
		return "", fmt.Errorf("invalid --out %q: must not start with '-'", out)
	}

	cleaned := filepath.Clean(out)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid --out %q: path escapes application directory", out)
	}

	if filepath.IsAbs(cleaned) {
		return cleaned, nil
	}
	absApp, err := filepath.Abs(appDir)
	if err != nil {
		return "", fmt.Errorf("resolve app directory: %w", err)
	}
	joined := filepath.Join(absApp, cleaned)
	rel, err := filepath.Rel(absApp, joined)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("invalid --out %q: path escapes application directory", out)
	}
	return joined, nil
}
