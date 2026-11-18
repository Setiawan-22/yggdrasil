//go:build unix

package main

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

	"github.com/cloudflare/tableflip"

	"yggdrasil/spikes/01-handover/internal/server"
)

const (
	supervisorChildEnv = "YGG_SUPERVISOR_CHILD"
	drainTimeout       = 15 * time.Second
	upgradeTimeout     = 15 * time.Second
)

func runServer(ctx context.Context, addr, pidFile, ver string, slowDuration time.Duration, logger *slog.Logger) error {
	// In containers where this binary is PID 1, run a lightweight supervisor so
	// tableflip parent exits do not tear down the container PID namespace.
	if os.Getpid() == 1 && os.Getenv(supervisorChildEnv) != "1" {
		return supervisePID1(ctx, pidFile, ver, logger)
	}

	if pidFile != "" {
		if err := os.MkdirAll(filepath.Dir(pidFile), 0o755); err != nil {
			return fmt.Errorf("create pid directory: %w", err)
		}
	}

	upg, err := tableflip.New(tableflip.Options{
		PIDFile:        pidFile,
		UpgradeTimeout: upgradeTimeout,
	})
	if err != nil {
		return fmt.Errorf("create tableflip upgrader: %w", err)
	}
	defer upg.Stop()

	ln, err := upg.Listen("tcp", addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", addr, err)
	}

	srv := server.NewHTTPServer(addr, server.NewHandler(ver, slowDuration, logger))
	serveErrCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			serveErrCh <- fmt.Errorf("http serve: %w", err)
			return
		}
		serveErrCh <- nil
	}()

	sigCh := make(chan os.Signal, 8)
	signal.Notify(sigCh, syscall.SIGUSR2, syscall.SIGHUP, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigCh)

	var upgrading atomic.Bool
	go func() {
		for {
			select {
			case <-ctx.Done():
				upg.Stop()
				return
			case <-upg.Exit():
				return
			case sig := <-sigCh:
				switch sig {
				case syscall.SIGUSR2, syscall.SIGHUP:
					if !upgrading.CompareAndSwap(false, true) {
						logger.Warn("upgrade already in progress, ignoring duplicate signal", "signal", sig.String(), "pid", os.Getpid())
						continue
					}
					go func(s os.Signal) {
						defer upgrading.Store(false)
						logger.Info("received reload signal, starting handover", "signal", s.String(), "pid", os.Getpid(), "version", ver)
						if err := upg.Upgrade(); err != nil {
							if strings.Contains(err.Error(), "parent hasn't exited") {
								logger.Warn("upgrade deferred while previous parent drains", "signal", s.String(), "pid", os.Getpid(), "error", err.Error())
								return
							}
							logger.Error("graceful upgrade failed", "signal", s.String(), "pid", os.Getpid(), "error", err.Error())
						}
					}(sig)
				case syscall.SIGINT, syscall.SIGTERM:
					logger.Info("received shutdown signal", "signal", sig.String(), "pid", os.Getpid(), "version", ver)
					upg.Stop()
					return
				}
			}
		}
	}()

	if err := upg.Ready(); err != nil {
		return fmt.Errorf("signal tableflip ready: %w", err)
	}
	logger.Info("server ready", "pid", os.Getpid(), "version", ver, "addr", ln.Addr().String(), "has_parent", upg.HasParent())

	select {
	case err := <-serveErrCh:
		if err != nil {
			return err
		}
	case <-upg.Exit():
		logger.Info("draining active connections before exit", "pid", os.Getpid(), "version", ver)
		drainCtx, cancel := context.WithTimeout(context.Background(), drainTimeout)
		defer cancel()
		if err := srv.Shutdown(drainCtx); err != nil {
			return fmt.Errorf("graceful shutdown: %w", err)
		}
		if err := <-serveErrCh; err != nil {
			return err
		}
	}

	logger.Info("server exited cleanly", "pid", os.Getpid(), "version", ver)
	return nil
}

func supervisePID1(ctx context.Context, pidFile, ver string, logger *slog.Logger) error {
	if pidFile != "" {
		if err := os.MkdirAll(filepath.Dir(pidFile), 0o755); err != nil {
			return fmt.Errorf("supervisor create pid directory: %w", err)
		}
		if err := os.Remove(pidFile); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("supervisor remove stale pid file: %w", err)
		}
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
		return fmt.Errorf("supervisor start child: %w", err)
	}
	activePID := cmd.Process.Pid
	_ = cmd.Process.Release()

	logger.Info("pid1 supervisor started child", "supervisor_pid", os.Getpid(), "child_pid", activePID, "version", ver)

	shuttingDown := false
	var shutdownTimer *time.Timer
	var shutdownDeadline <-chan time.Time

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-shutdownDeadline:
			logger.Warn("supervisor shutdown deadline reached", "active_pid", activePID)
			return nil
		case sig := <-sigCh:
			switch sig {
			case syscall.SIGCHLD:
				activeExited, exitCode, noChildren := reapChildren(logger, pidFile, &activePID)
				if shuttingDown && noChildren {
					logger.Info("supervisor all children exited", "exit_code", exitCode)
					if shutdownTimer != nil {
						shutdownTimer.Stop()
					}
					return nil
				}
				if activeExited && !shuttingDown {
					if exitCode != 0 {
						return fmt.Errorf("active server pid %d exited with status %d", activePID, exitCode)
					}
					return nil
				}
			case syscall.SIGUSR2, syscall.SIGHUP:
				if shuttingDown {
					continue
				}
				target := readPIDFile(pidFile, activePID)
				activePID = target
				if err := syscall.Kill(target, sig.(syscall.Signal)); err != nil {
					logger.Warn("supervisor failed to forward reload signal", "signal", sig.String(), "target_pid", target, "error", err.Error())
				} else {
					logger.Info("supervisor forwarded reload signal", "signal", sig.String(), "target_pid", target)
				}
			case syscall.SIGTERM, syscall.SIGINT:
				if !shuttingDown {
					shuttingDown = true
					shutdownTimer = time.NewTimer(drainTimeout + 5*time.Second)
					shutdownDeadline = shutdownTimer.C
				}
				target := readPIDFile(pidFile, activePID)
				activePID = target
				logger.Info("supervisor forwarding shutdown signal", "signal", sig.String(), "target_pid", target)
				if err := syscall.Kill(target, syscall.SIGTERM); err != nil && !errors.Is(err, syscall.ESRCH) {
					logger.Warn("supervisor failed to forward shutdown signal", "target_pid", target, "error", err.Error())
				}
				_, _, noChildren := reapChildren(logger, pidFile, &activePID)
				if noChildren {
					if shutdownTimer != nil {
						shutdownTimer.Stop()
					}
					return nil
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
