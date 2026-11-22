package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestRun_RouterHelpVersionAndErrors(t *testing.T) {
	t.Parallel()

	var out, errOut bytes.Buffer
	if code := run(nil, &out, &errOut); code != 2 {
		t.Fatalf("empty args exit code = %d, want 2", code)
	}
	if !strings.Contains(out.String(), "Usage:") {
		t.Fatalf("expected usage in stdout, got %q", out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := run([]string{"--help"}, &out, &errOut); code != 0 {
		t.Fatalf("--help exit code = %d, want 0", code)
	}

	out.Reset()
	errOut.Reset()
	if code := run([]string{"version"}, &out, &errOut); code != 0 || !strings.Contains(out.String(), cliVersion) {
		t.Fatalf("version exit=%d out=%q", code, out.String())
	}

	out.Reset()
	errOut.Reset()
	if code := run([]string{"unknown-cmd"}, &out, &errOut); code != 2 {
		t.Fatalf("unknown cmd exit code = %d, want 2", code)
	}
}

func TestNewAndModuleNew_ScaffoldAndValidation(t *testing.T) {
	t.Parallel()

	parent := t.TempDir()
	var out, errOut bytes.Buffer

	// Support flags after positional app name.
	code := run([]string{"new", "my-helpdesk", "--module", "github.com/acme/my-helpdesk", "--dir", parent}, &out, &errOut)
	if code != 0 {
		t.Fatalf("ygg new failed (code=%d): stderr=%s", code, errOut.String())
	}

	appRoot := filepath.Join(parent, "my-helpdesk")
	requiredFiles := []string{
		"go.mod",
		"embed.go",
		"cmd/server/main.go",
		"buf.yaml",
		"buf.gen.yaml",
		"sqlc.yaml",
		"docker-compose.yml",
		"ui/package.json",
		"ui/svelte.config.js",
		"ui/vite.config.ts",
		"ui/src/routes/+layout.ts",
		"ui/src/routes/+page.svelte",
		"ui/src/lib/component-registry.ts",
		"ui/build/index.html",
	}
	for _, rel := range requiredFiles {
		if _, err := os.Stat(filepath.Join(appRoot, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing scaffolded file %s: %v", rel, err)
		}
	}

	goMod, _ := os.ReadFile(filepath.Join(appRoot, "go.mod"))
	if !strings.Contains(string(goMod), "module github.com/acme/my-helpdesk") ||
		!strings.Contains(string(goMod), "github.com/Setiawan-22/yggdrasil") {
		t.Fatalf("unexpected go.mod:\n%s", goMod)
	}

	embedGo, _ := os.ReadFile(filepath.Join(appRoot, "embed.go"))
	if !strings.Contains(string(embedGo), "package my_helpdesk") || !strings.Contains(string(embedGo), "//go:embed all:ui/build") {
		t.Fatalf("unexpected embed.go:\n%s", embedGo)
	}

	mainGo, _ := os.ReadFile(filepath.Join(appRoot, "cmd", "server", "main.go"))
	if !strings.Contains(string(mainGo), `my_helpdesk "github.com/acme/my-helpdesk"`) ||
		!strings.Contains(string(mainGo), `"github.com/Setiawan-22/yggdrasil/kernel/app"`) {
		t.Fatalf("unexpected cmd/server/main.go:\n%s", mainGo)
	}

	composeBytes, _ := os.ReadFile(filepath.Join(appRoot, "docker-compose.yml"))
	composeText := string(composeBytes)
	if !strings.Contains(composeText, `"127.0.0.1:5432:5432"`) ||
		!strings.Contains(composeText, `"127.0.0.1:1025:1025"`) ||
		!strings.Contains(composeText, `"127.0.0.1:8025:8025"`) {
		t.Fatalf("docker-compose.yml missing strict 127.0.0.1 binds:\n%s", composeText)
	}
	if regexp.MustCompile(`"0\.0\.0\.0:|"\d+:\d+"`).MatchString(composeText) {
		t.Fatalf("docker-compose.yml contains non-loopback bind:\n%s", composeText)
	}

	// Reject re-creating existing non-empty app dir.
	out.Reset()
	errOut.Reset()
	if code := run([]string{"new", "my-helpdesk", "--dir", parent}, &out, &errOut); code == 0 {
		t.Fatal("expected error overwriting existing non-empty app directory")
	}

	// Reject invalid app names & traversal.
	for _, bad := range []string{"a", "MyApp", "bad_name", "../escape", "a/b", "9app", "-app"} {
		out.Reset()
		errOut.Reset()
		if code := run([]string{"new", bad, "--dir", parent}, &out, &errOut); code == 0 {
			t.Fatalf("expected rejection for invalid app name %q", bad)
		}
	}

	// Reject invalid Go module paths.
	for _, badMod := range []string{"../evil", "bad module", "/leading"} {
		out.Reset()
		errOut.Reset()
		if code := run([]string{"new", "clean-app", "--module", badMod, "--dir", parent}, &out, &errOut); code == 0 {
			t.Fatalf("expected rejection for invalid module path %q", badMod)
		}
	}

	// Scaffold a module inside the newly created app.
	out.Reset()
	errOut.Reset()
	if code := run([]string{"module", "new", "ticket_ops", "--dir", appRoot}, &out, &errOut); code != 0 {
		t.Fatalf("ygg module new failed (code=%d): stderr=%s", code, errOut.String())
	}

	modRoot := filepath.Join(appRoot, "modules", "ticket_ops")
	modFiles := []string{
		"proto/ticket_ops/v1/ticket_ops.proto",
		"migrations/001_init.sql",
		"sql/queries/ticket_ops.sql",
		"module.go",
	}
	for _, rel := range modFiles {
		if _, err := os.Stat(filepath.Join(modRoot, filepath.FromSlash(rel))); err != nil {
			t.Fatalf("missing module file %s: %v", rel, err)
		}
	}

	migSQL, _ := os.ReadFile(filepath.Join(modRoot, "migrations", "001_init.sql"))
	migText := string(migSQL)
	for _, mustContain := range []string{
		"ENABLE ROW LEVEL SECURITY",
		"FORCE ROW LEVEL SECURITY",
		"NULLIF(pg_catalog.current_setting('app.tenant_id', true), '')::uuid",
		"core.uuidv7()",
		"core.audit_trigger_func()",
	} {
		if !strings.Contains(migText, mustContain) {
			t.Fatalf("module migration missing %q:\n%s", mustContain, migText)
		}
	}

	modGo, _ := os.ReadFile(filepath.Join(modRoot, "module.go"))
	if !strings.Contains(string(modGo), "var _ app.Module = (*Module)(nil)") ||
		!strings.Contains(string(modGo), `return "ticket_ops"`) {
		t.Fatalf("unexpected module.go:\n%s", modGo)
	}

	bufYaml, _ := os.ReadFile(filepath.Join(appRoot, "buf.yaml"))
	if !strings.Contains(string(bufYaml), "  - path: modules/ticket_ops/proto") {
		t.Fatalf("expected buf.yaml to register module proto path:\n%s", bufYaml)
	}

	// Reject duplicate module creation.
	out.Reset()
	errOut.Reset()
	if code := run([]string{"module", "new", "ticket_ops", "--dir", appRoot}, &out, &errOut); code == 0 {
		t.Fatal("expected error creating duplicate module")
	}

	// Reject invalid module names & traversal & Go keywords.
	for _, badMod := range []string{"a", "Tickets", "bad-name", "../evil", "a/b", "func", "0mod"} {
		out.Reset()
		errOut.Reset()
		if code := run([]string{"module", "new", badMod, "--dir", appRoot}, &out, &errOut); code == 0 {
			t.Fatalf("expected rejection for invalid module name %q", badMod)
		}
	}
}

func TestGen_ComponentRegistryEmptyAndWithBuiltins(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	var out, errOut bytes.Buffer

	// 1. Empty workspace produces valid empty registry with fallback null check.
	if code := run([]string{"gen", "--dir", root, "--skip-external"}, &out, &errOut); code != 0 {
		t.Fatalf("ygg gen empty failed (code=%d): %s", code, errOut.String())
	}

	regPath := filepath.Join(root, "ui", "src", "lib", "component-registry.ts")
	rawEmpty, err := os.ReadFile(regPath)
	if err != nil {
		t.Fatalf("read generated registry: %v", err)
	}
	emptyText := string(rawEmpty)
	for _, mustHave := range []string{
		`export type LazyComponentLoader = () => Promise<{ default: Component<any> }>;`,
		`export const builtinRegistry: Record<string, LazyComponentLoader> = {};`,
		`export async function loadBuiltinComponent(key: string): Promise<Component<any> | null>`,
		`Object.hasOwn(builtinRegistry, trimmed)`,
		`return null;`,
	} {
		if !strings.Contains(emptyText, mustHave) {
			t.Fatalf("empty registry missing %q:\n%s", mustHave, emptyText)
		}
	}

	// 2. Populate modules/*/ui/*.svelte and ui/src/lib/builtins/*.svelte.
	svelteStub := "<script lang=\"ts\">let { name = '' } = $props();</script><div>{name}</div>\n"
	mustWriteFile(t, filepath.Join(root, "modules", "z_billing", "ui", "InvoiceView.svelte"), svelteStub)
	mustWriteFile(t, filepath.Join(root, "modules", "a_tickets", "ui", "QueueSummary.svelte"), svelteStub)
	mustWriteFile(t, filepath.Join(root, "ui", "src", "lib", "builtins", "StatusBanner.svelte"), svelteStub)

	out.Reset()
	errOut.Reset()
	if code := run([]string{"gen", "--dir", root, "--skip-external"}, &out, &errOut); code != 0 {
		t.Fatalf("ygg gen with builtins failed (code=%d): %s", code, errOut.String())
	}

	rawPopulated, err := os.ReadFile(regPath)
	if err != nil {
		t.Fatalf("read populated registry: %v", err)
	}
	popText := string(rawPopulated)

	if strings.Contains(popText, `\`) {
		t.Fatalf("component-registry.ts must use POSIX slashes only, got:\n%s", popText)
	}

	wantLines := []string{
		`"a_tickets/QueueSummary": () => import("../../../modules/a_tickets/ui/QueueSummary.svelte")`,
		`"builtins/StatusBanner": () => import("./builtins/StatusBanner.svelte")`,
		`"z_billing/InvoiceView": () => import("../../../modules/z_billing/ui/InvoiceView.svelte")`,
	}
	lastIdx := -1
	for _, line := range wantLines {
		idx := strings.Index(popText, line)
		if idx < 0 {
			t.Fatalf("populated registry missing %s:\n%s", line, popText)
		}
		if idx <= lastIdx {
			t.Fatalf("registry keys not sorted: %s appeared at %d <= %d\n%s", line, idx, lastIdx, popText)
		}
		lastIdx = idx
	}
}

func TestBuildAndDevAndMigrate_ArgValidationAndDiscovery(t *testing.T) {
	t.Parallel()

	// Build arg validation.
	appDir := t.TempDir()
	mustWriteFile(t, filepath.Join(appDir, "go.mod"), "module example.com/test\n\ngo 1.26.0\n")
	mustWriteFile(t, filepath.Join(appDir, "ui", "package.json"), "{}\n")

	invalidBuildCases := [][]string{
		{"build", "--dir", filepath.Join(appDir, "nonexistent")},
		{"build", "--dir", appDir, "extra-positional"},
		{"build", "--dir", appDir, "--main", "-mod=readonly"},
		{"build", "--dir", appDir, "--main", "../escape"},
		{"build", "--dir", appDir, "--out", "-evil"},
		{"build", "--dir", appDir, "--out", "../escape"},
		{"build", "--dir", appDir, "--out", "."},
		{"build", "--dir", appDir, "--out", "bad\x00bin"},
	}
	for _, args := range invalidBuildCases {
		var out, errOut bytes.Buffer
		if code := run(args, &out, &errOut); code == 0 {
			t.Fatalf("expected ygg %v to fail validation", args)
		}
	}

	// Missing go.mod / ui/package.json fails before executing external tools.
	bareDir := t.TempDir()
	var out, errOut bytes.Buffer
	if code := run([]string{"build", "--dir", bareDir}, &out, &errOut); code == 0 {
		t.Fatal("expected ygg build in directory without go.mod to fail")
	}

	// Dev arg validation.
	invalidDevCases := [][]string{
		{"dev", "--dir", appDir, "--ui-port", "0"},
		{"dev", "--dir", appDir, "--ui-port", "70000"},
		{"dev", "--dir", appDir, "--api-addr", "invalid-no-port"},
		{"dev", "--dir", appDir, "--main", "../evil"},
		{"dev", "--dir", appDir, "extra"},
	}
	for _, args := range invalidDevCases {
		out.Reset()
		errOut.Reset()
		if code := run(args, &out, &errOut); code == 0 {
			t.Fatalf("expected ygg %v to fail validation", args)
		}
	}

	// Migration discovery deterministic sorting: core before modules (sorted).
	migRoot := t.TempDir()
	mustWriteFile(t, filepath.Join(migRoot, "migrations", "core", "002_tables.sql"), "SELECT 2;")
	mustWriteFile(t, filepath.Join(migRoot, "migrations", "core", "001_roles.sql"), "SELECT 1;")
	mustWriteFile(t, filepath.Join(migRoot, "modules", "zeta", "migrations", "001_init.sql"), "SELECT 3;")
	mustWriteFile(t, filepath.Join(migRoot, "modules", "alpha", "migrations", "002_idx.sql"), "SELECT 4;")
	mustWriteFile(t, filepath.Join(migRoot, "modules", "alpha", "migrations", "001_init.sql"), "SELECT 5;")

	found, err := discoverMigrations(migRoot)
	if err != nil {
		t.Fatalf("discoverMigrations: %v", err)
	}
	gotVersions := make([]string, len(found))
	for i, m := range found {
		gotVersions[i] = m.Version
	}
	wantVersions := []string{
		"core/001_roles.sql",
		"core/002_tables.sql",
		"modules/alpha/001_init.sql",
		"modules/alpha/002_idx.sql",
		"modules/zeta/001_init.sql",
	}
	if !slices.Equal(gotVersions, wantVersions) {
		t.Fatalf("discovered migrations = %v, want %v", gotVersions, wantVersions)
	}
}

func mustWriteFile(t *testing.T, p, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", p, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", p, err)
	}
}
