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
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/refregistry"
	"github.com/Setiawan-22/yggdrasil/kernel/sequence"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/uischema"
	"github.com/Setiawan-22/yggdrasil/ui"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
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

	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		logger.Error("failed to connect postgres", "error", err)
		os.Exit(1)
	}
	defer pool.Close()

	if err := pool.Ping(ctx); err != nil {
		logger.Error("failed to ping postgres", "error", err)
		os.Exit(1)
	}

	tm, err := txmanager.New(pool, logger)
	if err != nil {
		logger.Error("failed to initialize txmanager", "error", err)
		os.Exit(1)
	}

	jwtSecret, err := resolveJWTSecret(logger)
	if err != nil {
		logger.Error("failed to resolve jwt secret", "error", err)
		os.Exit(1)
	}

	cedarEng, err := helpdesk.NewCedarEngine()
	if err != nil {
		logger.Error("failed to initialize helpdesk cedar engine", "error", err)
		os.Exit(1)
	}

	authSvc, err := iam.NewAuthService(iam.AuthServiceConfig{
		TxManager: tm,
		Cedar:     cedarEng,
		JWTSecret: jwtSecret,
		Logger:    logger,
	})
	if err != nil {
		logger.Error("failed to initialize auth service", "error", err)
		os.Exit(1)
	}

	storageDriver, err := storage.NewLocalDriver(storageDir)
	if err != nil {
		logger.Error("failed to initialize local storage driver", "error", err)
		os.Exit(1)
	}
	defer func() { _ = storageDriver.Close() }()

	fileSvc, err := storage.NewFileService(tm, storageDriver, logger)
	if err != nil {
		logger.Error("failed to initialize file service", "error", err)
		os.Exit(1)
	}

	seqSvc, err := sequence.New(tm)
	if err != nil {
		logger.Error("failed to initialize sequence service", "error", err)
		os.Exit(1)
	}

	refSvc, err := refregistry.New(tm)
	if err != nil {
		logger.Error("failed to initialize reference registry", "error", err)
		os.Exit(1)
	}

	dispatcher, err := outbox.NewDispatcher(outbox.DispatcherConfig{
		TxManager:    tm,
		ListenDSN:    dsn,
		TopicPrefix:  "helpdesk.",
		PollInterval: 2 * time.Second,
		Logger:       logger,
	})
	if err != nil {
		logger.Error("failed to initialize outbox dispatcher", "error", err)
		os.Exit(1)
	}
	if err := helpdesk.RegisterOutboxHandlers(dispatcher, logger); err != nil {
		logger.Error("failed to register outbox handlers", "error", err)
		os.Exit(1)
	}

	jobSvc, err := jobs.New(jobs.Config{
		Pool:              pool,
		Schema:            "core",
		Queues:            map[string]river.QueueConfig{helpdesk.QueueHelpdesk: {MaxWorkers: 4}},
		Logger:            logger,
		FetchCooldown:     50 * time.Millisecond,
		FetchPollInterval: 250 * time.Millisecond,
	})
	if err != nil {
		logger.Error("failed to initialize jobs service", "error", err)
		os.Exit(1)
	}
	if err := jobs.RegisterWorker(jobSvc, helpdesk.NewTicketCreatedNotifyWorker(helpdesk.NotifierConfig{
		SMTPAddr: smtpAddr,
		FromAddr: smtpFrom,
		Logger:   logger,
	})); err != nil {
		logger.Error("failed to register ticket notify worker", "error", err)
		os.Exit(1)
	}

	if err := helpdesk.SeedDemoData(ctx, tm, logger); err != nil {
		logger.Error("failed to seed demo data", "error", err)
		os.Exit(1)
	}

	helpdeskSvc, err := helpdesk.NewService(helpdesk.ServiceConfig{
		TxManager:   tm,
		Cedar:       cedarEng,
		Sequence:    seqSvc,
		RefRegistry: refSvc,
		FileService: fileSvc,
		Jobs:        jobSvc,
		Logger:      logger,
	})
	if err != nil {
		logger.Error("failed to initialize helpdesk service", "error", err)
		os.Exit(1)
	}

	schemas := uischema.NewRegistry()
	helpdeskMod, err := helpdesk.NewModule(helpdeskSvc, schemas)
	if err != nil {
		logger.Error("failed to initialize helpdesk module", "error", err)
		os.Exit(1)
	}

	application, err := app.New(app.Config{
		AppName:        "Yggdrasil Helpdesk",
		ServerVersion:  "0.1.0",
		AllowedOrigins: parseAllowedOrigins(),
		TxManager:      tm,
		Cedar:          cedarEng,
		AuthConfig: &iam.AuthConfig{
			TxManager: tm,
			JWTSecret: jwtSecret,
			Logger:    logger,
		},
		AuthService:    authSvc,
		NavItems:       helpdesk.DefaultNavItems(),
		ActionProbes:   helpdesk.ActionProbes(),
		SchemaRegistry: schemas,
		UIFS:           ui.FS(),
		Logger:         logger,
	})
	if err != nil {
		logger.Error("failed to initialize app", "error", err)
		os.Exit(1)
	}
	if err := application.Register(dispatcher, jobSvc, helpdeskMod); err != nil {
		logger.Error("failed to register app modules", "error", err)
		os.Exit(1)
	}

	if err := app.Run(ctx, app.RunConfig{
		Addr:         listenAddr,
		Version:      "0.1.0",
		DrainTimeout: 15 * time.Second,
		Logger:       logger,
		App:          application,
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
