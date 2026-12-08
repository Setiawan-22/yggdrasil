package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/Setiawan-22/yggdrasil/examples/helpdesk"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/ui"
)

const (
	defaultDatabaseURL = "postgres://ygg_app:ygg_app_dev_password@127.0.0.1:5432/yggdrasil?sslmode=disable"
	defaultListenAddr  = "127.0.0.1:8080"
	defaultSMTPAddr    = "127.0.0.1:1025"
	defaultSMTPFrom    = "helpdesk@yggdrasil.local"
	defaultStorageDir  = ".ygg-tmp/helpdesk-uploads"
)

func main() {
	logger := obs.NewLogger(os.Stdout, slog.LevelInfo)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	dsn := envOrDefault("DATABASE_URL", defaultDatabaseURL)
	listenAddr := envOrDefault("YGG_LISTEN_ADDR", defaultListenAddr)
	smtpAddr := envOrDefault("YGG_SMTP_ADDR", defaultSMTPAddr)
	smtpFrom := envOrDefault("YGG_SMTP_FROM", defaultSMTPFrom)
	storageDir := envOrDefault("YGG_STORAGE_DIR", defaultStorageDir)

	jwtSecret, err := resolveJWTSecret(logger)
	if err != nil {
		logger.Error("failed to resolve jwt secret", "error", err)
		os.Exit(1)
	}

	rt, err := helpdesk.BuildServerRuntime(ctx, helpdesk.ServerRuntimeConfig{
		DSN:            dsn,
		ServerVersion:  "0.2.0",
		JWTSecret:      jwtSecret,
		AllowedOrigins: parseAllowedOrigins(),
		SMTPAddr:       smtpAddr,
		SMTPFrom:       smtpFrom,
		StorageDir:     storageDir,
		UIFS:           ui.FS(),
		SeedDemo:       true,
		EnableLease:    true,
		Logger:         logger,
	})
	if err != nil {
		logger.Error("failed to initialize helpdesk runtime", "error", err)
		os.Exit(1)
	}
	defer rt.Close()

	rt.StartLeaderLoop(ctx, 9*time.Second)

	if err := app.Run(ctx, app.RunConfig{
		Addr:         listenAddr,
		Version:      "0.2.0",
		DrainTimeout: 15 * time.Second,
		Logger:       logger,
		App:          rt.App,
	}); err != nil {
		logger.Error("helpdesk server exited with error", "error", err)
		os.Exit(1)
	}
}

func resolveJWTSecret(logger *slog.Logger) ([]byte, error) {
	if raw := os.Getenv("YGG_JWT_SECRET"); raw != "" {
		return []byte(raw), nil
	}
	var buf [32]byte
	if _, err := rand.Read(buf[:]); err != nil {
		return nil, err
	}
	logger.Warn("YGG_JWT_SECRET not set; generated ephemeral dev signing bytes")
	return []byte(hex.EncodeToString(buf[:])), nil
}

func parseAllowedOrigins() []string {
	raw := os.Getenv("YGG_ALLOWED_ORIGINS")
	if strings.TrimSpace(raw) == "" {
		return []string{
			"http://127.0.0.1:5173",
			"http://localhost:5173",
			"http://127.0.0.1:8080",
			"http://localhost:8080",
			"http://127.0.0.1:18080",
			"http://localhost:18080",
		}
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

func envOrDefault(envName, fallback string) string {
	if v := os.Getenv(envName); v != "" {
		return v
	}
	return fallback
}
