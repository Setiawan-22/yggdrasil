package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	defaultDevAPIAddr   = "127.0.0.1:8080"
	defaultDevUIPort    = 5173
	devPollInterval     = 500 * time.Millisecond
	devDebounceWindow   = 150 * time.Millisecond
	postgresWaitTimeout = 30 * time.Second
)

func runDev(args []string, stdout, stderr io.Writer) error {
	fset := flag.NewFlagSet("dev", flag.ContinueOnError)
	fset.SetOutput(stderr)
	dirFlag := fset.String("dir", ".", "Application root directory")
	noDocker := fset.Bool("no-docker", false, "Skip starting docker compose services")
	apiAddrFlag := fset.String("api-addr", defaultDevAPIAddr, "Go API server listen address")
	uiPortFlag := fset.Int("ui-port", defaultDevUIPort, "Vite dev server port")
	dsnFlag := fset.String("dsn", "", "PostgreSQL migrator DSN override")
	mainFlag := fset.String("main", "./cmd/server", "Go main package path")

	pos, err := parseFlagsAndPositionals(fset, args)
	if err != nil {
		return err
	}
	if len(pos) > 0 {
		return errUsage("usage: ygg dev [--dir <app-dir>] [--no-docker] [--api-addr <host:port>] [--ui-port <port>]")
	}

	appDir, err := requireExistingDir(*dirFlag)
	if err != nil {
		return err
	}
	apiAddr := strings.TrimSpace(*apiAddrFlag)
	if err := validateListenAddr(apiAddr); err != nil {
		return err
	}
	if *uiPortFlag < 1 || *uiPortFlag > 65535 {
		return fmt.Errorf("invalid --ui-port %d: must be 1..65535", *uiPortFlag)
	}
	mainPkg, err := validateGoPackageTarget(*mainFlag)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if !*noDocker && hasComposeFile(appDir) {
		_, _ = fmt.Fprintln(stdout, "starting docker compose services...")
		if err := runCmdInDir(ctx, appDir, stdout, stderr, "docker", "compose", "up", "-d"); err != nil {
			return fmt.Errorf("docker compose up -d: %w", err)
		}
	}

	migrations, err := discoverMigrations(appDir)
	if err != nil {
		return err
	}
	dsn := resolveMigrateDSN(*dsnFlag)
	if !*noDocker || len(migrations) > 0 {
		_, _ = fmt.Fprintln(stdout, "waiting for PostgreSQL...")
		if err := waitForPostgres(ctx, dsn, postgresWaitTimeout); err != nil {
			return err
		}
		if err := applyMigrations(ctx, dsn, appDir, stdout); err != nil {
			return err
		}
	}

	devCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var wg sync.WaitGroup
	errCh := make(chan error, 2)

	wg.Add(1)
	go func() {
		defer wg.Done()
		if err := runGoWatchLoop(devCtx, appDir, mainPkg, apiAddr, stdout, stderr); err != nil && !errors.Is(err, context.Canceled) {
			errCh <- err
			cancel()
		}
	}()

	if fileExists(filepath.Join(appDir, "ui", "package.json")) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := runViteDevServer(devCtx, appDir, *uiPortFlag, stdout, stderr); err != nil && !errors.Is(err, context.Canceled) {
				errCh <- err
				cancel()
			}
		}()
	}

	wg.Wait()
	close(errCh)

	var errs []error
	for e := range errCh {
		errs = append(errs, e)
	}
	return errors.Join(errs...)
}

func validateListenAddr(addr string) error {
	if addr == "" || strings.ContainsRune(addr, '\x00') {
		return errors.New("invalid --api-addr: must not be empty")
	}
	_, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("invalid --api-addr %q: %w", addr, err)
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 0 || port > 65535 {
		return fmt.Errorf("invalid --api-addr port %q", portStr)
	}
	return nil
}

func hasComposeFile(appDir string) bool {
	return fileExists(filepath.Join(appDir, "docker-compose.yml")) ||
		fileExists(filepath.Join(appDir, "compose.yaml"))
}

func waitForPostgres(ctx context.Context, dsn string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	for {
		attemptCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
		conn, err := pgx.Connect(attemptCtx, dsn)
		if err == nil {
			pingErr := conn.Ping(attemptCtx)
			_ = conn.Close(context.Background())
			cancel()
			if pingErr == nil {
				return nil
			}
			err = pingErr
		} else {
			cancel()
		}

		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("postgres did not become ready within %s: %w", timeout, err)
		}

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func runViteDevServer(ctx context.Context, appDir string, uiPort int, stdout, stderr io.Writer) error {
	uiDir := filepath.Join(appDir, "ui")
	cmd := exec.CommandContext(ctx, "pnpm", "--dir", uiDir, "dev", "--port", strconv.Itoa(uiPort), "--strictPort")
	cmd.Dir = appDir
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	configureGracefulTermination(cmd)

	err := cmd.Run()
	if ctx.Err() != nil {
		return context.Canceled
	}
	if err != nil {
		return fmt.Errorf("vite dev server: %w", err)
	}
	return nil
}

type runningChild struct {
	cancel context.CancelFunc
	done   chan struct{}
	bin    string
}

func (c *runningChild) stop() {
	if c == nil {
		return
	}
	c.cancel()
	<-c.done
	if c.bin != "" {
		_ = os.Remove(c.bin)
	}
}

func runGoWatchLoop(ctx context.Context, appDir, mainPkg, apiAddr string, stdout, stderr io.Writer) error {
	tmpDir, err := os.MkdirTemp("", "ygg-dev-*")
	if err != nil {
		return fmt.Errorf("create dev temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	var (
		seq   int
		child *runningChild
	)
	defer func() {
		if child != nil {
			child.stop()
		}
	}()

	rebuildAndRestart := func() {
		seq++
		binName := fmt.Sprintf("server-%d", seq)
		if runtime.GOOS == "windows" {
			binName += ".exe"
		}
		binPath := filepath.Join(tmpDir, binName)

		buildCmd := exec.CommandContext(ctx, "go", "build", "-o", binPath, mainPkg)
		buildCmd.Dir = appDir
		buildCmd.Stdout = stdout
		buildCmd.Stderr = stderr
		if err := buildCmd.Run(); err != nil {
			if ctx.Err() == nil {
				_, _ = fmt.Fprintf(stderr, "go build failed: %v\n", err)
			}
			_ = os.Remove(binPath)
			return
		}

		if child != nil {
			child.stop()
			child = nil
		}

		child = startServerBinary(ctx, appDir, binPath, apiAddr, stdout, stderr)
	}

	snap := snapshotGoFiles(appDir)
	rebuildAndRestart()

	ticker := time.NewTicker(devPollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return context.Canceled
		case <-ticker.C:
			nextSnap := snapshotGoFiles(appDir)
			if maps.Equal(snap, nextSnap) {
				continue
			}
			select {
			case <-ctx.Done():
				return context.Canceled
			case <-time.After(devDebounceWindow):
			}
			snap = snapshotGoFiles(appDir)
			_, _ = fmt.Fprintln(stdout, "rebuilding Go server...")
			rebuildAndRestart()
		}
	}
}

func startServerBinary(parentCtx context.Context, appDir, binPath, apiAddr string, stdout, stderr io.Writer) *runningChild {
	childCtx, cancel := context.WithCancel(parentCtx)
	cmd := exec.CommandContext(childCtx, binPath)
	cmd.Dir = appDir
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	cmd.Env = append(os.Environ(), "LISTEN_ADDR="+apiAddr, "YGG_API_ADDR="+apiAddr)
	configureGracefulTermination(cmd)

	done := make(chan struct{})
	if err := cmd.Start(); err != nil {
		if parentCtx.Err() == nil {
			_, _ = fmt.Fprintf(stderr, "start server failed: %v\n", err)
		}
		cancel()
		close(done)
		return &runningChild{cancel: cancel, done: done, bin: binPath}
	}

	go func() {
		defer close(done)
		if err := cmd.Wait(); err != nil && childCtx.Err() == nil {
			_, _ = fmt.Fprintf(stderr, "server exited: %v\n", err)
		}
	}()

	return &runningChild{cancel: cancel, done: done, bin: binPath}
}

func configureGracefulTermination(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		if runtime.GOOS == "windows" {
			return cmd.Process.Kill()
		}
		return cmd.Process.Signal(syscall.SIGTERM)
	}
	cmd.WaitDelay = 3 * time.Second
}

type fileStamp struct {
	modUnix int64
	size    int64
}

func snapshotGoFiles(appDir string) map[string]fileStamp {
	out := make(map[string]fileStamp)
	_ = filepath.WalkDir(appDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		name := d.Name()
		if d.IsDir() {
			switch name {
			case ".git", "node_modules", ".svelte-kit", "build", "bin", ".ygg-tmp":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".go") || name == "go.mod" || name == "go.sum" {
			if info, statErr := d.Info(); statErr == nil {
				out[p] = fileStamp{
					modUnix: info.ModTime().UnixNano(),
					size:    info.Size(),
				}
			}
		}
		return nil
	})
	return out
}
