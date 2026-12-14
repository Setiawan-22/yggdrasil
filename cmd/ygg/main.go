// Command ygg provides the developer CLI for Yggdrasil Engine applications:
// scaffolding apps and modules, running codegen/component registries, applying
// PostgreSQL migrations, orchestrating local dev servers, and building single binaries.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const cliVersion = "v0.1.0"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	if len(args) == 0 {
		printUsage(stdout)
		return 2
	}

	switch args[0] {
	case "-h", "--help", "help":
		printUsage(stdout)
		return 0
	case "-v", "--version", "version":
		_, _ = fmt.Fprintf(stdout, "ygg %s\n", cliVersion)
		return 0
	case "new":
		return exitCodeFor(runNew(args[1:], stdout, stderr), stderr)
	case "module":
		return exitCodeFor(runModule(args[1:], stdout, stderr), stderr)
	case "gen":
		return exitCodeFor(runGen(args[1:], stdout, stderr), stderr)
	case "migrate":
		return exitCodeFor(runMigrate(args[1:], stdout, stderr), stderr)
	case "dev":
		return exitCodeFor(runDev(args[1:], stdout, stderr), stderr)
	case "build":
		return exitCodeFor(runBuild(args[1:], stdout, stderr), stderr)
	case "db":
		return exitCodeFor(runDB(args[1:], stdout, stderr), stderr)
	case "doctor":
		return exitCodeFor(runDoctor(args[1:], stdout, stderr), stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "ygg: unknown command %q\n\n", args[0])
		printUsage(stderr)
		return 2
	}
}

type usageError struct {
	err error
}

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func errUsage(format string, a ...any) error {
	return usageError{err: fmt.Errorf(format, a...)}
}

func exitCodeFor(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	_, _ = fmt.Fprintf(stderr, "error: %v\n", err)
	var ue usageError
	if errors.As(err, &ue) {
		return 2
	}
	return 1
}

func printUsage(w io.Writer) {
	_, _ = io.WriteString(w, `ygg - Yggdrasil Engine developer CLI

Usage:
  ygg <command> [flags] [arguments]

Commands:
  new <app>           Scaffold a new Yggdrasil application
  module new <name>   Scaffold a new domain module under modules/<name>/
  gen                 Run buf/sqlc codegen and generate UI component-registry.ts
  migrate             Apply sorted SQL migrations to PostgreSQL
  dev                 Start Postgres/Mailpit, migrate, and run Go + Vite HMR
  build               Build SvelteKit SPA and compile single Go binary
  db <backup|restore> Backup or restore PostgreSQL archives with SHA-256 verification
  doctor              Run self-diagnostics (toolchain, env, PostgreSQL, RLS & audit triggers)
  version             Print CLI version
`)
}

type boolFlag interface {
	IsBoolFlag() bool
}

// parseFlagsAndPositionals parses flags even when positional arguments appear
// before flags (e.g., "ygg new demo --dir /tmp"), preserving "--" termination.
func parseFlagsAndPositionals(fs *flag.FlagSet, args []string) ([]string, error) {
	var flagArgs []string
	var posArgs []string

	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			posArgs = append(posArgs, args[i+1:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || arg == "-" {
			posArgs = append(posArgs, arg)
			continue
		}

		name := strings.TrimLeft(arg, "-")
		if eqIdx := strings.IndexByte(name, '='); eqIdx >= 0 {
			flagArgs = append(flagArgs, arg)
			continue
		}

		flagArgs = append(flagArgs, arg)
		f := fs.Lookup(name)
		if f == nil {
			continue
		}
		if bf, ok := f.Value.(boolFlag); ok && bf.IsBoolFlag() {
			continue
		}
		if i+1 < len(args) {
			i++
			flagArgs = append(flagArgs, args[i])
		}
	}

	if err := fs.Parse(flagArgs); err != nil {
		return nil, errUsage("%w", err)
	}
	posArgs = append(posArgs, fs.Args()...)
	return posArgs, nil
}
