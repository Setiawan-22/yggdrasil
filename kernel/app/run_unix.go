//go:build unix

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/cloudflare/tableflip"
)

const (
	supervisorChildEnv = "YGG_SUPERVISOR_CHILD"
	upgradeTimeout     = 15 * time.Second
)

// Run starts the HTTP server with zero-downtime tableflip handover on Unix,
// and an embedded PID 1 supervisor when running as container PID 1.
func Run(ctx context.Context, cfg RunConfig) error {
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	drainTimeout := cfg.DrainTimeout
	if drainTimeout <= 0 {
		drainTimeout = defaultDrain
	}

	if os.Getpid() == 1 && os.Getenv(supervisorChildEnv) != "1" {
		return supervisePID1(ctx, cfg.PIDFile, cfg.Version, drainTimeout, logger)
	}

	if cfg.PIDFile != "" {
		if err := os.MkdirAll(filepath.Dir(cfg.PIDFile), 0o755); err != nil {
			return fmt.Errorf("app: create pid directory: %w", err)
		}
	}

	upg, err := tableflip.New(tableflip.Options{
		PIDFile:        cfg.PIDFile,
		UpgradeTimeout: upgradeTimeout,
	})
	if err != nil {
		return fmt.Errorf("app: create tableflip upgrader: %w", err)
	}
	defer upg.Stop()

	ln, err := upg.Listen("tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("app: listen %s: %w", cfg.Addr, err)
	}

	handler := cfg.Handler
	if cfg.App != nil {
		if err := cfg.App.Start(ctx); err != nil {
			return err
		}
		if handler == nil {
			handler, err = cfg.App.Handler()
			if err != nil {
				_ = cfg.App.Stop(context.Background())
				return err
			}
		}
	}
	if handler == nil {
		handler = http.NotFoundHandler()
	}

	srv := NewHTTPServer(cfg.Addr, handler)
	serveErrCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErrCh <- fmt.Errorf("app: http serve: %w", err)
			return
		}
		serveErrCh <- nil
	}()

	sigCh := make(chan os.Signal, 8)
	signal.Notify(sigCh, syscall.SIGUSR2, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	go runSignalLoop(ctx, upg, sigCh, cfg.Version, logger)

	if err := upg.Ready(); err != nil {
		if cfg.App != nil {
			stopCtx, cancel := context.WithTimeout(context.Background(), drainTimeout)
			_ = cfg.App.Stop(stopCtx)
			cancel()
		}
		return fmt.Errorf("app: signal tableflip ready: %w", err)
	}
	logger.Info("server ready",
		"pid", os.Getpid(),
		"version", cfg.Version,
		"addr", ln.Addr().String(),
		"has_parent", upg.HasParent(),
	)

	if err := awaitExitAndDrain(srv, serveErrCh, upg, cfg.App, cfg.Version, drainTimeout, logger); err != nil {
		return err
	}
	logger.Info("server exited cleanly", "pid", os.Getpid(), "version", cfg.Version)
	return nil
}

func runSignalLoop(ctx context.Context, upg *tableflip.Upgrader, sigCh <-chan os.Signal, version string, logger *slog.Logger) {
	var upgrading atomic.Bool
	for {
		select {
		case <-ctx.Done():
			upg.Stop()
			return
		case <-upg.Exit():
			return
		case sig := <-sigCh:
			if handleServerSignal(upg, &upgrading, sig, version, logger) {
				return
			}
		}
	}
}

func handleServerSignal(upg *tableflip.Upgrader, upgrading *atomic.Bool, sig os.Signal, version string, logger *slog.Logger) (shouldReturn bool) {
	switch sig {
	case syscall.SIGUSR2, syscall.SIGHUP:
		handleUpgradeSignal(upg, upgrading, sig, version, logger)
		return false
	case syscall.SIGINT, syscall.SIGTERM:
		logger.Info("received shutdown signal", "signal", sig.String(), "pid", os.Getpid(), "version", version)
		upg.Stop()
		return true
	default:
		return false
	}
}

func handleUpgradeSignal(upg *tableflip.Upgrader, upgrading *atomic.Bool, sig os.Signal, version string, logger *slog.Logger) {
	if !upgrading.CompareAndSwap(false, true) {
		logger.Warn("upgrade already in progress, ignoring duplicate signal", "signal", sig.String(), "pid", os.Getpid())
		return
	}
	go func() {
		defer upgrading.Store(false)
		logger.Info("received reload signal, starting handover", "signal", sig.String(), "pid", os.Getpid(), "version", version)
		err := upg.Upgrade()
		if err == nil {
			return
		}
		if strings.Contains(err.Error(), "parent hasn't exited") {
			logger.Warn("upgrade deferred while previous parent drains", "signal", sig.String(), "pid", os.Getpid(), "error", err.Error())
			return
		}
		logger.Error("graceful upgrade failed", "signal", sig.String(), "pid", os.Getpid(), "error", err.Error())
	}()
}

func awaitExitAndDrain(
	srv *http.Server,
	serveErrCh <-chan error,
	upg *tableflip.Upgrader,
	application *App,
	version string,
	drainTimeout time.Duration,
	logger *slog.Logger,
) error {
	select {
	case err := <-serveErrCh:
		if err != nil {
			return err
		}
		if application != nil {
			stopCtx, cancel := context.WithTimeout(context.Background(), drainTimeout)
			defer cancel()
			return application.Stop(stopCtx)
		}
		return nil
	case <-upg.Exit():
		logger.Info("draining active connections before exit", "pid", os.Getpid(), "version", version)
		drainCtx, cancel := context.WithTimeout(context.Background(), drainTimeout)
		defer cancel()

		shutdownErr := srv.Shutdown(drainCtx)
		serveErr := <-serveErrCh

		var stopErr error
		if application != nil {
			stopErr = application.Stop(drainCtx)
		}
		if shutdownErr != nil {
			return fmt.Errorf("app: graceful shutdown: %w", shutdownErr)
		}
		if serveErr != nil {
			return serveErr
		}
		return stopErr
	}
}

func supervisePID1(ctx context.Context, pidFile, ver string, drainTimeout time.Duration, logger *slog.Logger) error {
	if err := prepareSupervisorPIDFile(pidFile); err != nil {
		return err
	}

	// Register signals before starting child so early SIGCHLD cannot be missed.
	sigCh := make(chan os.Signal, 32)
	signal.Notify(sigCh, syscall.SIGCHLD, syscall.SIGUSR2, syscall.SIGHUP, syscall.SIGTERM, syscall.SIGINT)
	defer signal.Stop(sigCh)

	cmd := exec.Command(os.Args[0], os.Args[1:]...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(), supervisorChildEnv+"=1")
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("app: supervisor start child: %w", err)
	}
	activePID := cmd.Process.Pid
	if err := cmd.Process.Release(); err != nil {
		logger.Warn("supervisor failed to release child process handle", "child_pid", activePID, "error", err.Error())
	}

	logger.Info("pid1 supervisor started child", "supervisor_pid", os.Getpid(), "child_pid", activePID, "version", ver)
	return supervisorLoop(ctx, sigCh, pidFile, activePID, drainTimeout, logger)
}

func prepareSupervisorPIDFile(pidFile string) error {
	if pidFile == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(pidFile), 0o755); err != nil {
		return fmt.Errorf("app: supervisor create pid directory: %w", err)
	}
	if err := os.Remove(pidFile); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("app: supervisor remove stale pid file: %w", err)
	}
	return nil
}

type supervisorState struct {
	pidFile          string
	activePID        int
	drainTimeout     time.Duration
	shuttingDown     bool
	shutdownTimer    *time.Timer
	shutdownDeadline <-chan time.Time
	logger           *slog.Logger
}

func supervisorLoop(
	ctx context.Context,
	sigCh <-chan os.Signal,
	pidFile string,
	initialPID int,
	drainTimeout time.Duration,
	logger *slog.Logger,
) error {
	st := &supervisorState{
		pidFile:      pidFile,
		activePID:    initialPID,
		drainTimeout: drainTimeout,
		logger:       logger,
	}
	defer func() {
		if st.shutdownTimer != nil {
			st.shutdownTimer.Stop()
		}
	}()

	for {
		select {
		case <-ctx.Done():
			shutdownAndReapChildren(st, sigCh)
			return nil
		case <-st.shutdownDeadline:
			logger.Warn("supervisor shutdown deadline reached", "active_pid", st.activePID)
			return nil
		case sig := <-sigCh:
			done, err := handleSupervisorSignal(st, sig)
			if err != nil || done {
				return err
			}
		}
	}
}

func handleSupervisorSignal(st *supervisorState, sig os.Signal) (bool, error) {
	switch sig {
	case syscall.SIGCHLD:
		return handleSupervisorSIGCHLD(st)
	case syscall.SIGUSR2, syscall.SIGHUP:
		if st.shuttingDown {
			return false, nil
		}
		target := readPIDFile(st.pidFile, st.activePID)
		st.activePID = target
		if err := syscall.Kill(target, sig.(syscall.Signal)); err != nil {
			st.logger.Warn("supervisor failed to forward reload signal", "signal", sig.String(), "target_pid", target, "error", err.Error())
		} else {
			st.logger.Info("supervisor forwarded reload signal", "signal", sig.String(), "target_pid", target)
		}
		return false, nil
	case syscall.SIGTERM, syscall.SIGINT:
		beginSupervisorShutdown(st, sig.String())
		_, _, noChildren := reapChildren(st.logger, st.pidFile, &st.activePID)
		return noChildren, nil
	default:
		return false, nil
	}
}

func handleSupervisorSIGCHLD(st *supervisorState) (bool, error) {
	activeExited, exitCode, noChildren := reapChildren(st.logger, st.pidFile, &st.activePID)
	if st.shuttingDown && noChildren {
		st.logger.Info("supervisor all children exited", "exit_code", exitCode)
		return true, nil
	}
	if activeExited && !st.shuttingDown {
		if exitCode != 0 {
			return true, fmt.Errorf("app: active server pid %d exited with status %d", st.activePID, exitCode)
		}
		return true, nil
	}
	return false, nil
}

func beginSupervisorShutdown(st *supervisorState, signalName string) {
	if !st.shuttingDown {
		st.shuttingDown = true
		st.shutdownTimer = time.NewTimer(st.drainTimeout + 5*time.Second)
		st.shutdownDeadline = st.shutdownTimer.C
	}
	target := readPIDFile(st.pidFile, st.activePID)
	st.activePID = target
	st.logger.Info("supervisor forwarding shutdown signal", "signal", signalName, "target_pid", target)
	if err := syscall.Kill(target, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
		st.logger.Warn("supervisor failed to forward shutdown signal", "target_pid", target, "error", err.Error())
	}
}

// shutdownAndReapChildren handles context cancellation by terminating the active
// child and reaping all descendants before returning (NBH-02).
func shutdownAndReapChildren(st *supervisorState, sigCh <-chan os.Signal) {
	beginSupervisorShutdown(st, "context_cancel")
	_, _, noChildren := reapChildren(st.logger, st.pidFile, &st.activePID)
	if noChildren {
		return
	}
	for {
		select {
		case <-st.shutdownDeadline:
			st.logger.Warn("supervisor context-cancel reap deadline reached", "active_pid", st.activePID)
			return
		case sig := <-sigCh:
			if sig == syscall.SIGCHLD {
				_, _, done := reapChildren(st.logger, st.pidFile, &st.activePID)
				if done {
					return
				}
			}
		}
	}
}

func reapChildren(logger *slog.Logger, pidFile string, activePID *int) (activeExited bool, exitCode int, noChildren bool) {
	for {
		var ws syscall.WaitStatus
		pid, err := syscall.Wait4(-1, &ws, syscall.WNOHANG, nil)
		if pid <= 0 {
			if errors.Is(err, syscall.ECHILD) {
				noChildren = true
			}
			return activeExited, exitCode, noChildren
		}

		// tableflip writes the new child PID to PIDFile before signaling the old parent to exit.
		*activePID = readPIDFile(pidFile, *activePID)
		if pid == *activePID {
			activeExited = true
			switch {
			case ws.Exited():
				exitCode = ws.ExitStatus()
			case ws.Signaled():
				exitCode = 128 + int(ws.Signal())
			default:
				exitCode = 1
			}
		} else {
			logger.Info("supervisor reaped exited parent process", "reaped_pid", pid, "active_pid", *activePID)
		}
	}
}

func readPIDFile(pidFile string, fallback int) int {
	if pidFile == "" {
		return fallback
	}
	data, err := os.ReadFile(pidFile)
	if err != nil {
		return fallback
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 {
		return fallback
	}
	return pid
}
