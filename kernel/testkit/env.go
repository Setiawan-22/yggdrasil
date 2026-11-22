// Package testkit provides PostgreSQL 17 integration test harnesses, fixture builders,
// and fail-closed RLS / audit-log redaction security assertions for Yggdrasil tests.
package testkit

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"io"
	"log/slog"
	"os"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"
)

// DefaultTestAppDSN connects as the least-privilege ygg_app runtime role (NOBYPASSRLS).
const DefaultTestAppDSN = "postgres://ygg_app:ygg_app_dev_password@127.0.0.1:5432/yggdrasil?sslmode=disable"

const (
	defaultMaxConns  int32 = 8
	connectTimeout         = 10 * time.Second
	maxTraceIDLen          = 64
	traceSuffixBytes       = 8 // 16 hex chars
	defaultTracePref       = "test"
)

// Env holds the test database pool, TxManager, structured logger, and resolved DSN.
type Env struct {
	// Pool is exposed strictly for test-harness operations (such as fail-closed RLS
	// verification without session GUCs and River's internal engine). Business
	// queries must always go through TxManager.
	Pool      *pgxpool.Pool
	TxManager *txmanager.TxManager
	Logger    *slog.Logger
	DSN       string
}

type envConfig struct {
	dsn      string
	maxConns int32
	logger   *slog.Logger
}

// EnvOption customizes NewEnv.
type EnvOption func(*envConfig)

// WithMaxConns sets the maximum pgxpool connections for the test environment.
func WithMaxConns(n int32) EnvOption {
	return func(c *envConfig) {
		if n > 0 {
			c.maxConns = n
		}
	}
}

// WithDSN overrides the PostgreSQL DSN instead of reading YGG_TEST_APP_DSN.
func WithDSN(dsn string) EnvOption {
	return func(c *envConfig) {
		if trimmed := strings.TrimSpace(dsn); trimmed != "" {
			c.dsn = trimmed
		}
	}
}

// WithLogger injects a custom slog.Logger into Env and TxManager.
func WithLogger(logger *slog.Logger) EnvOption {
	return func(c *envConfig) {
		if logger != nil {
			c.logger = logger
		}
	}
}

// NewEnv connects to PostgreSQL using YGG_TEST_APP_DSN (falling back to DefaultTestAppDSN),
// pings the database, initializes TxManager, and registers pool.Close with t.Cleanup.
func NewEnv(t *testing.T, opts ...EnvOption) *Env {
	t.Helper()

	cfg := envConfig{
		dsn:      strings.TrimSpace(os.Getenv("YGG_TEST_APP_DSN")),
		maxConns: defaultMaxConns,
		logger:   obs.NewLogger(io.Discard, slog.LevelInfo),
	}
	if cfg.dsn == "" {
		cfg.dsn = DefaultTestAppDSN
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	poolCfg, err := pgxpool.ParseConfig(cfg.dsn)
	if err != nil {
		t.Fatalf("testkit: parse pool config: %v", err)
	}
	poolCfg.MaxConns = cfg.maxConns
	poolCfg.MinConns = 1

	ctx, cancel := context.WithTimeout(context.Background(), connectTimeout)
	defer cancel()

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("testkit: create pgxpool: %v", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatalf("testkit: ping postgres: %v", err)
	}

	tm, err := txmanager.New(pool, cfg.logger)
	if err != nil {
		pool.Close()
		t.Fatalf("testkit: init txmanager: %v", err)
	}

	t.Cleanup(pool.Close)

	return &Env{
		Pool:      pool,
		TxManager: tm,
		Logger:    cfg.logger,
		DSN:       cfg.dsn,
	}
}

// MustUUIDv7 generates a new UUIDv7 or fails the test immediately.
func MustUUIDv7(t *testing.T) uuid.UUID {
	t.Helper()
	id, err := uuid.NewV7()
	if err != nil {
		t.Fatalf("testkit: generate UUIDv7: %v", err)
	}
	return id
}

// NewTraceID returns a unique trace ID guaranteed to satisfy obs.IsSafeTraceID
// (1..64 printable ASCII bytes in 0x21..0x7e).
func NewTraceID(prefix string) string {
	clean := sanitizeTracePrefix(prefix)
	suffix := randomTraceSuffix()

	maxPrefixLen := maxTraceIDLen - 1 - len(suffix)
	if maxPrefixLen < 1 {
		return suffix[:min(len(suffix), maxTraceIDLen)]
	}
	if len(clean) > maxPrefixLen {
		clean = clean[:maxPrefixLen]
	}
	return clean + "-" + suffix
}

func sanitizeTracePrefix(raw string) string {
	var b strings.Builder
	b.Grow(len(raw))
	for i := 0; i < len(raw); i++ {
		ch := raw[i]
		if ch >= 0x21 && ch <= 0x7e {
			b.WriteByte(ch)
		} else if ch == ' ' || ch == '\t' {
			b.WriteByte('-')
		}
	}
	clean := strings.Trim(b.String(), "-")
	if clean == "" {
		return defaultTracePref
	}
	return clean
}

func randomTraceSuffix() string {
	buf := make([]byte, traceSuffixBytes)
	if _, err := rand.Read(buf); err != nil {
		return strconv.FormatInt(time.Now().UnixNano(), 16)
	}
	return hex.EncodeToString(buf)
}
