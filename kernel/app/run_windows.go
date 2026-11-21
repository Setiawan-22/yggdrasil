//go:build windows

package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/Setiawan-22/yggdrasil/kernel/obs"
)

// Run starts the HTTP server on Windows with graceful connection draining and
// module shutdown on os.Interrupt / SIGTERM.
func Run(ctx context.Context, cfg RunConfig) error {
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	drainTimeout := cfg.DrainTimeout
	if drainTimeout <= 0 {
		drainTimeout = defaultDrain
	}

	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", cfg.Addr)
	if err != nil {
		return fmt.Errorf("app: listen %s: %w", cfg.Addr, err)
	}

	handler := cfg.Handler
	if cfg.App != nil {
		if err := cfg.App.Start(ctx); err != nil {
			_ = ln.Close()
			return err
		}
		if handler == nil {
			handler, err = cfg.App.Handler()
			if err != nil {
				_ = ln.Close()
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

	// Windows does not support SIGUSR2 or socket FD duplication across processes;
	// dev mode provides graceful in-flight draining on Ctrl+C / SIGTERM.
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("server ready",
		"pid", os.Getpid(),
		"version", cfg.Version,
		"addr", ln.Addr().String(),
		"handover_supported", false,
	)

	select {
	case err := <-serveErrCh:
		if cfg.App != nil {
			stopCtx, cancel := context.WithTimeout(context.Background(), drainTimeout)
			stopErr := cfg.App.Stop(stopCtx)
			cancel()
			if err != nil {
				return err
			}
			return stopErr
		}
		return err
	case <-sigCtx.Done():
		logger.Info("received shutdown signal, draining active connections", "pid", os.Getpid(), "version", cfg.Version)
		drainCtx, cancel := context.WithTimeout(context.Background(), drainTimeout)
		defer cancel()

		shutdownErr := srv.Shutdown(drainCtx)
		serveErr := <-serveErrCh

		var stopErr error
		if cfg.App != nil {
			stopErr = cfg.App.Stop(drainCtx)
		}
		if shutdownErr != nil {
			return fmt.Errorf("app: graceful shutdown: %w", shutdownErr)
		}
		if serveErr != nil {
			return serveErr
		}
		if stopErr != nil {
			return stopErr
		}
	}

	logger.Info("server exited cleanly", "pid", os.Getpid(), "version", cfg.Version)
	return nil
}
