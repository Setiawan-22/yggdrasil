package main

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"
)

func TestRunServerStartsAndShutsDownOnContextCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	logger := slog.New(slog.NewJSONHandler(io.Discard, nil))
	pidFile := filepath.Join(t.TempDir(), "server.pid")

	errCh := make(chan error, 1)
	go func() {
		errCh <- runServer(ctx, "127.0.0.1:0", pidFile, "v-test", 50*time.Millisecond, logger)
	}()

	time.Sleep(100 * time.Millisecond)
	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("runServer returned unexpected error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for runServer shutdown")
	}
}
