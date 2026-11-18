package main

import (
	"context"
	"flag"
	"log/slog"
	"os"

	"yggdrasil/spikes/01-handover/internal/server"
)

var version = "v1.0.0"

func main() {
	listenAddr := flag.String("listen", ":8080", "HTTP listen address")
	pidFile := flag.String("pid-file", "/var/run/ygg/server.pid", "PID file path for Unix tableflip handover")
	slowDuration := flag.Duration("slow-duration", server.DefaultSlowDuration, "Simulated /slow request duration")
	flag.Parse()

	logger := slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{
		Level: slog.LevelInfo,
	}))

	if err := runServer(context.Background(), *listenAddr, *pidFile, version, *slowDuration, logger); err != nil {
		logger.Error("server terminated with error", "pid", os.Getpid(), "version", version, "error", err.Error())
		os.Exit(1)
	}
}
