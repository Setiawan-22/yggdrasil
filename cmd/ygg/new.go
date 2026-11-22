package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/token"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"text/template"
	"unicode"
)

var (
	appNamePattern    = regexp.MustCompile(`^[a-z][a-z0-9-]{1,62}$`)
	moduleNamePattern = regexp.MustCompile(`^[a-z][a-z0-9_]{1,31}$`)
	goModPathPattern  = regexp.MustCompile(`^[a-zA-Z0-9._-]+(/[a-zA-Z0-9._-]+)*$`)
)

type appTemplateData struct {
	AppName  string
	Module   string
	PkgIdent string
}

type moduleTemplateData struct {
	ModuleName string
	PascalName string
}

func runNew(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("new", flag.ContinueOnError)
	fs.SetOutput(stderr)
	moduleFlag := fs.String("module", "", "Go module import path (defaults to app name)")
	dirFlag := fs.String("dir", ".", "Parent directory where the app directory will be created")

	pos, err := parseFlagsAndPositionals(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errUsage("usage: ygg new <app> [--module <go-module>] [--dir <parent-dir>]")
	}

	appName := pos[0]
	if !appNamePattern.MatchString(appName) {
		return fmt.Errorf("invalid app name %q: must match ^[a-z][a-z0-9-]{1,62}$", appName)
	}

	modPath := strings.TrimSpace(*moduleFlag)
	if modPath == "" {
		modPath = appName
	}
	if !isValidGoModulePath(modPath) {
		return fmt.Errorf("invalid Go module path %q", modPath)
	}

	parentDir, err := validateDirArg(*dirFlag)
	if err != nil {
		return err
	}

	targetDir := filepath.Join(parentDir, appName)
	if err := ensureFreshTargetDir(targetDir); err != nil {
		return err
	}

	data := appTemplateData{
		AppName:  appName,
		Module:   modPath,
		PkgIdent: toGoPackageIdent(appName),
	}

	files := []struct {
		rel  string
		tmpl string
	}{
		{"go.mod", appGoModTemplate},
		{"embed.go", appEmbedGoTemplate},
		{"cmd/server/main.go", appMainGoTemplate},
		{"buf.yaml", appBufYamlTemplate},
		{"buf.gen.yaml", appBufGenYamlTemplate},
		{"sqlc.yaml", appSqlcYamlTemplate},
		{"docker-compose.yml", appDockerComposeTemplate},
		{".gitignore", appGitignoreTemplate},
		{"ui/package.json", uiPackageJSONTemplate},
		{"ui/svelte.config.js", uiSvelteConfigTemplate},
		{"ui/vite.config.ts", uiViteConfigTemplate},
		{"ui/tsconfig.json", uiTsconfigTemplate},
		{"ui/src/app.html", uiAppHTMLTemplate},
		{"ui/src/app.css", uiAppCSSTemplate},
		{"ui/src/routes/+layout.ts", uiLayoutTSTemplate},
		{"ui/src/routes/+page.svelte", uiPageSvelteTemplate},
		{"ui/build/index.html", uiBuildStubHTMLTemplate},
		{"migrations/core/.gitkeep", ""},
		{"sql/queries/.gitkeep", ""},
		{"modules/.gitkeep", ""},
		{"proto/.gitkeep", ""},
		{"gen/go/.gitkeep", ""},
		{"gen/ts/.gitkeep", ""},
	}

	for _, f := range files {
		if err := renderToFile(targetDir, f.rel, f.tmpl, data); err != nil {
			return err
		}
	}

	if err := generateComponentRegistry(targetDir); err != nil {
		return fmt.Errorf("generate initial component registry: %w", err)
	}

	_, _ = fmt.Fprintf(stdout, "scaffolded Yggdrasil app %q at %s\n", appName, targetDir)
	return nil
}

func runModule(args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errUsage("usage: ygg module new <name> [--dir <app-dir>]")
	}
	switch args[0] {
	case "new":
		return runModuleNew(args[1:], stdout, stderr)
	default:
		return errUsage("unknown module subcommand %q (expected 'new')", args[0])
	}
}

func runModuleNew(args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("module new", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dirFlag := fs.String("dir", ".", "Application root directory")

	pos, err := parseFlagsAndPositionals(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 1 {
		return errUsage("usage: ygg module new <name> [--dir <app-dir>]")
	}

	modName := pos[0]
	if !moduleNamePattern.MatchString(modName) || token.IsKeyword(modName) {
		return fmt.Errorf("invalid module name %q: must match ^[a-z][a-z0-9_]{1,31}$ and not be a Go keyword", modName)
	}

	appDir, err := requireExistingDir(*dirFlag)
	if err != nil {
		return err
	}

	modRoot := filepath.Join(appDir, "modules", modName)
	if _, err := os.Stat(modRoot); err == nil {
		return fmt.Errorf("module %q already exists at %s", modName, modRoot)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("check module path: %w", err)
	}

	data := moduleTemplateData{
		ModuleName: modName,
		PascalName: snakeToPascal(modName),
	}

	files := []struct {
		rel  string
		tmpl string
	}{
		{filepath.Join("proto", modName, "v1", modName+".proto"), moduleProtoTemplate},
		{filepath.Join("migrations", "001_init.sql"), moduleMigrationSQLTemplate},
		{filepath.Join("sql", "queries", modName+".sql"), moduleSQLQueriesTemplate},
		{"module.go", moduleGoTemplate},
	}

	for _, f := range files {
		if err := renderToFile(modRoot, f.rel, f.tmpl, data); err != nil {
			return err
		}
	}

	if err := registerModuleInBufYaml(appDir, modName); err != nil {
		return err
	}

	_, _ = fmt.Fprintf(stdout, "scaffolded module %q at %s\n", modName, modRoot)
	return nil
}

func registerModuleInBufYaml(appDir, modName string) error {
	bufYamlPath := filepath.Join(appDir, "buf.yaml")
	raw, err := os.ReadFile(bufYamlPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("read buf.yaml: %w", err)
	}
	entry := "  - path: modules/" + modName + "/proto"
	text := string(raw)
	if strings.Contains(text, entry) {
		return nil
	}
	const anchor = "modules:\n"
	idx := strings.Index(text, anchor)
	if idx < 0 {
		return nil
	}
	insertAt := idx + len(anchor)
	updated := text[:insertAt] + entry + "\n" + text[insertAt:]
	if err := os.WriteFile(bufYamlPath, []byte(updated), 0o644); err != nil {
		return fmt.Errorf("update buf.yaml: %w", err)
	}
	return nil
}

func isValidGoModulePath(p string) bool {
	if p == "" || len(p) > 256 || !goModPathPattern.MatchString(p) {
		return false
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func toGoPackageIdent(appName string) string {
	ident := strings.ReplaceAll(appName, "-", "_")
	if ident == "" || token.IsKeyword(ident) {
		return ident + "_app"
	}
	return ident
}

func snakeToPascal(s string) string {
	var b strings.Builder
	for part := range strings.SplitSeq(s, "_") {
		if part == "" {
			continue
		}
		for i, r := range part {
			if i == 0 {
				b.WriteRune(unicode.ToUpper(r))
			} else {
				b.WriteRune(r)
			}
		}
	}
	return b.String()
}

func validateDirArg(raw string) (string, error) {
	if raw == "" {
		raw = "."
	}
	if strings.ContainsRune(raw, '\x00') || strings.ContainsAny(raw, "\r\n") {
		return "", errors.New("invalid directory path")
	}
	return filepath.Clean(raw), nil
}

func requireExistingDir(raw string) (string, error) {
	dir, err := validateDirArg(raw)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", fmt.Errorf("directory %q: %w", dir, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%q is not a directory", dir)
	}
	return dir, nil
}

func ensureFreshTargetDir(targetDir string) error {
	info, err := os.Stat(targetDir)
	if errors.Is(err, os.ErrNotExist) {
		return os.MkdirAll(targetDir, 0o755)
	}
	if err != nil {
		return fmt.Errorf("check target directory: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("target path %q already exists and is not a directory", targetDir)
	}
	entries, err := os.ReadDir(targetDir)
	if err != nil {
		return fmt.Errorf("read target directory: %w", err)
	}
	if len(entries) > 0 {
		return fmt.Errorf("target directory %q already exists and is not empty", targetDir)
	}
	return nil
}

func renderToFile(rootDir, relPath, tmplText string, data any) error {
	cleanRel := filepath.Clean(relPath)
	if filepath.IsAbs(cleanRel) || cleanRel == ".." || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("unsafe relative output path %q", relPath)
	}

	var content []byte
	if tmplText != "" {
		t, err := template.New(cleanRel).Parse(tmplText)
		if err != nil {
			return fmt.Errorf("parse template %s: %w", cleanRel, err)
		}
		var buf bytes.Buffer
		if err := t.Execute(&buf, data); err != nil {
			return fmt.Errorf("execute template %s: %w", cleanRel, err)
		}
		content = buf.Bytes()
	}

	fullPath := filepath.Join(rootDir, cleanRel)
	if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
		return fmt.Errorf("create parent dir for %s: %w", cleanRel, err)
	}
	if err := os.WriteFile(fullPath, content, 0o644); err != nil {
		return fmt.Errorf("write %s: %w", cleanRel, err)
	}
	return nil
}
