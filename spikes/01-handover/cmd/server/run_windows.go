//go:build windows

package main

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
	"time"

	"yggdrasil/spikes/01-handover/internal/server"
)

const drainTimeout = 15 * time.Second

func runServer(ctx context.Context, addr, _ string, ver string, slowDuration time.Duration, logger *slog.Logger) error {
	lc := net.ListenConfig{}
	ln, err := lc.Listen(ctx, "tcp", addr)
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

	// Windows does not support SIGUSR2 or socket FD duplication across processes;
	// dev mode provides graceful in-flight draining on Ctrl+C / SIGTERM.
	sigCtx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	logger.Info("server ready", "pid", os.Getpid(), "version", ver, "addr", ln.Addr().String(), "handover_supported", false)

	select {
	case err := <-serveErrCh:
		return err
	case <-sigCtx.Done():
		logger.Info("received shutdown signal, draining active connections", "pid", os.Getpid(), "version", ver)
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
