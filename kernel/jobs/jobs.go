package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riverpgxv5"
	"github.com/riverqueue/river/rivertype"
)

const (
	defaultSchema     = "core"
	defaultMaxWorkers = 10
)

var _ app.Module = (*Service)(nil)

// Config configures the River-backed transactional job service.
// Pool is used solely by River's internal engine; business mutations must enqueue
// via EnqueueTx using a TxManager transaction.
type Config struct {
	Pool              *pgxpool.Pool
	Schema            string
	Queues            map[string]river.QueueConfig
	Logger            *slog.Logger
	MaxAttempts       int
	FetchCooldown     time.Duration
	FetchPollInterval time.Duration
	TestOnly          bool
}

// Service wraps a River client as an app.Module supporting transactional job
// enqueueing (before and after Start) and background worker execution.
type Service struct {
	cfg               Config
	schema            string
	logger            *slog.Logger
	fetchCooldown     time.Duration
	fetchPollInterval time.Duration
	workers           *river.Workers
	insertClient      *river.Client[pgx.Tx]

	lifecycleMu sync.Mutex
	workerCount int
	started     bool

	clientMu sync.RWMutex
	client   *river.Client[pgx.Tx]
}

// New validates cfg and constructs a Service. If cfg.Pool is nil, the Service is
// initialized in insert-only mode using riverpgxv5.New(nil) for EnqueueTx.
func New(cfg Config) (*Service, error) {
	schema := strings.TrimSpace(cfg.Schema)
	if schema == "" {
		schema = defaultSchema
	}

	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	fetchCooldown := cfg.FetchCooldown
	fetchPollInterval := cfg.FetchPollInterval
	if fetchPollInterval > 0 && fetchCooldown == 0 && fetchPollInterval < river.FetchCooldownDefault {
		fetchCooldown = max(fetchPollInterval, river.FetchCooldownMin)
	}

	workers := river.NewWorkers()

	// Validate configuration early (including schema, queue names, cooldowns, and max attempts).
	if cfg.Pool != nil && len(cfg.Queues) > 0 {
		if _, err := river.NewClient(riverpgxv5.New(cfg.Pool), &river.Config{
			Schema:            schema,
			Queues:            maps.Clone(cfg.Queues),
			Workers:           workers,
			Logger:            logger,
			MaxAttempts:       cfg.MaxAttempts,
			FetchCooldown:     fetchCooldown,
			FetchPollInterval: fetchPollInterval,
			TestOnly:          cfg.TestOnly,
		}); err != nil {
			return nil, fmt.Errorf("jobs: invalid config: %w", err)
		}
	}

	insertClient, err := river.NewClient(riverpgxv5.New(nil), &river.Config{
		Schema:              schema,
		Logger:              logger,
		MaxAttempts:         cfg.MaxAttempts,
		SkipUnknownJobCheck: true,
		TestOnly:            cfg.TestOnly,
	})
	if err != nil {
		return nil, fmt.Errorf("jobs: init insert-only river client: %w", err)
	}

	cfgCopy := cfg
	cfgCopy.Queues = maps.Clone(cfg.Queues)

	return &Service{
		cfg:               cfgCopy,
		schema:            schema,
		logger:            logger,
		fetchCooldown:     fetchCooldown,
		fetchPollInterval: fetchPollInterval,
		workers:           workers,
		insertClient:      insertClient,
	}, nil
}

// Name returns the kernel module identifier for app.Module.
func (s *Service) Name() string {
	return "kernel.jobs"
}

// RegisterRoutes implements app.Module (jobs service exposes no HTTP/RPC routes).
func (s *Service) RegisterRoutes(_ *http.ServeMux, _ *connect.Server) error {
	return nil
}

// RegisterWorker registers a typed River worker prior to Start.
func RegisterWorker[T river.JobArgs](s *Service, worker river.Worker[T]) error {
	if s == nil {
		return errors.New("jobs: service is required")
	}
	if isNilWorker(worker) {
		return errors.New("jobs: worker is required")
	}

	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	if s.started {
		return errors.New("jobs: cannot register worker after service has started")
	}
	if err := river.AddWorkerSafely(s.workers, worker); err != nil {
		return fmt.Errorf("jobs: register worker: %w", err)
	}
	s.workerCount++
	return nil
}

// EnqueueTx inserts a River job on tx using the active client or the insert-only
// client before Start, ensuring commit/rollback atomicity with caller SQL work.
func (s *Service) EnqueueTx(
	ctx context.Context,
	tx pgx.Tx,
	args river.JobArgs,
	opts *river.InsertOpts,
) (*rivertype.JobInsertResult, error) {
	if s == nil {
		return nil, errors.New("jobs: service is not initialized")
	}
	if ctx == nil {
		return nil, errors.New("jobs: nil context")
	}
	if tx == nil {
		return nil, errors.New("jobs: tx is required")
	}
	if args == nil {
		return nil, errors.New("jobs: job args are required")
	}

	s.clientMu.RLock()
	client := s.client
	s.clientMu.RUnlock()
	if client == nil {
		client = s.insertClient
	}

	res, err := client.InsertTx(ctx, tx, args, opts)
	if err != nil {
		return nil, fmt.Errorf("jobs: enqueue tx: %w", err)
	}
	return res, nil
}

// Start initializes and starts River's worker engine on cfg.Pool.
func (s *Service) Start(ctx context.Context) error {
	if s == nil {
		return errors.New("jobs: service is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	if s.started {
		return nil
	}
	if s.cfg.Pool == nil {
		return errors.New("jobs: pgxpool.Pool is required to start workers")
	}

	queues := maps.Clone(s.cfg.Queues)
	if len(queues) == 0 && s.workerCount > 0 {
		queues = map[string]river.QueueConfig{
			river.QueueDefault: {MaxWorkers: defaultMaxWorkers},
		}
	}

	client, err := river.NewClient(riverpgxv5.New(s.cfg.Pool), &river.Config{
		Schema:            s.schema,
		Queues:            queues,
		Workers:           s.workers,
		Logger:            s.logger,
		MaxAttempts:       s.cfg.MaxAttempts,
		FetchCooldown:     s.fetchCooldown,
		FetchPollInterval: s.fetchPollInterval,
		TestOnly:          s.cfg.TestOnly,
	})
	if err != nil {
		return fmt.Errorf("jobs: create river client: %w", err)
	}

	if err := client.Start(ctx); err != nil {
		return fmt.Errorf("jobs: start river client: %w", err)
	}

	s.clientMu.Lock()
	s.client = client
	s.clientMu.Unlock()
	s.started = true
	return nil
}

// Stop gracefully shuts down the River worker engine, waiting for active jobs
// until ctx expires before escalating to StopAndCancel if needed.
func (s *Service) Stop(ctx context.Context) error {
	if s == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	s.lifecycleMu.Lock()
	defer s.lifecycleMu.Unlock()

	if !s.started {
		return nil
	}

	s.clientMu.RLock()
	client := s.client
	s.clientMu.RUnlock()

	if client == nil {
		s.started = false
		return nil
	}

	if err := client.Stop(ctx); err != nil {
		return fmt.Errorf("jobs: stop river client: %w", err)
	}

	s.clientMu.Lock()
	s.client = nil
	s.clientMu.Unlock()
	s.started = false
	return nil
}

func isNilWorker[T river.JobArgs](w river.Worker[T]) bool {
	if w == nil {
		return true
	}
	v := reflect.ValueOf(w)
	switch v.Kind() {
	case reflect.Ptr, reflect.Interface, reflect.Slice, reflect.Map, reflect.Func, reflect.Chan:
		return v.IsNil()
	default:
		return false
	}
}
