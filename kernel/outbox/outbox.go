package outbox

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net/http"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	// DefaultChannel is the PostgreSQL LISTEN/NOTIFY channel used by the transactional outbox.
	DefaultChannel = "ygg_outbox_events"

	defaultPollInterval     = 5 * time.Second
	defaultBatchSize        = int32(50)
	defaultMaxAttempts      = int32(5)
	defaultBaseBackoff      = 1 * time.Second
	defaultMaxBackoff       = 5 * time.Minute
	listenConnectTimeout    = 5 * time.Second
	listenReconnectBaseWait = 100 * time.Millisecond
	listenReconnectMaxWait  = 5 * time.Second
	maxStoredErrorLen       = 1024
)

var _ app.Module = (*Dispatcher)(nil)

// Event describes a domain event written transactionally into core.outbox_events.
type Event struct {
	TenantID       uuid.UUID
	Topic          string
	IdempotencyKey string
	Payload        []byte
	TraceID        string
}

// HandlerFunc processes a claimed outbox event within the dispatcher's context.
type HandlerFunc func(ctx context.Context, evt db.CoreOutboxEvent) error

// PublishTx inserts an outbox event into core.outbox_events on tx and queues
// a PostgreSQL NOTIFY on DefaultChannel that fires only if tx commits.
func PublishTx(ctx context.Context, tx pgx.Tx, evt Event) (db.CoreOutboxEvent, error) {
	if ctx == nil {
		return db.CoreOutboxEvent{}, errors.New("outbox: nil context")
	}
	if tx == nil {
		return db.CoreOutboxEvent{}, errors.New("outbox: tx is required")
	}
	if evt.TenantID == uuid.Nil {
		return db.CoreOutboxEvent{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "tenant_id",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	topic := strings.TrimSpace(evt.Topic)
	if topic == "" {
		return db.CoreOutboxEvent{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "topic",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	idempotencyKey := strings.TrimSpace(evt.IdempotencyKey)
	if idempotencyKey == "" {
		return db.CoreOutboxEvent{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "idempotency_key",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	traceID, err := resolveEventTraceID(ctx, evt.TraceID)
	if err != nil {
		return db.CoreOutboxEvent{}, err
	}

	id, err := uuid.NewV7()
	if err != nil {
		return db.CoreOutboxEvent{}, fmt.Errorf("outbox: generate uuidv7: %w", err)
	}

	payload := evt.Payload
	if payload == nil {
		payload = []byte{}
	}

	inserted, err := db.New(tx).EnqueueOutboxEvent(ctx, db.EnqueueOutboxEventParams{
		ID:             id,
		TenantID:       evt.TenantID,
		Topic:          topic,
		IdempotencyKey: idempotencyKey,
		Payload:        payload,
		TraceID:        pgtype.Text{String: traceID, Valid: true},
	})
	if err != nil {
		return db.CoreOutboxEvent{}, fmt.Errorf("outbox: enqueue event: %w", err)
	}

	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, DefaultChannel, inserted.ID.String()); err != nil {
		return db.CoreOutboxEvent{}, fmt.Errorf("outbox: pg_notify: %w", err)
	}
	return inserted, nil
}

func resolveEventTraceID(ctx context.Context, explicit string) (string, error) {
	if explicit != "" {
		if !obs.IsSafeTraceID(explicit) {
			return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "trace_id",
				Code:    "INVALID_FORMAT",
				I18NKey: "err.validation.invalid_trace_id",
			})
		}
		return explicit, nil
	}
	if fromCtx := obs.TraceIDFromContext(ctx); fromCtx != "" {
		if !obs.IsSafeTraceID(fromCtx) {
			return "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "trace_id",
				Code:    "INVALID_FORMAT",
				I18NKey: "err.validation.invalid_trace_id",
			})
		}
		return fromCtx, nil
	}
	return obs.ResolveTraceID("", ""), nil
}

// DispatcherConfig configures an outbox Dispatcher.
type DispatcherConfig struct {
	TxManager    *txmanager.TxManager
	ListenDSN    string
	Channel      string
	TopicPrefix  string // Optional topic prefix filter; empty claims all pending topics.
	PollInterval time.Duration
	BatchSize    int32
	MaxAttempts  int32
	BaseBackoff  time.Duration
	MaxBackoff   time.Duration
	Logger       *slog.Logger
}

// Dispatcher claims and delivers transactional outbox events using PostgreSQL
// LISTEN/NOTIFY with a periodic polling fallback and exponential retry backoff.
type Dispatcher struct {
	txm          *txmanager.TxManager
	listenDSN    string
	channel      string
	topicPrefix  string
	pollInterval time.Duration
	batchSize    int32
	maxAttempts  int32
	baseBackoff  time.Duration
	maxBackoff   time.Duration
	logger       *slog.Logger

	mu       sync.RWMutex
	handlers map[string][]HandlerFunc

	lifecycleMu sync.Mutex
	started     bool
	cancelLoop  context.CancelFunc
	doneCh      chan struct{}
}

// NewDispatcher validates cfg and constructs an outbox Dispatcher.
func NewDispatcher(cfg DispatcherConfig) (*Dispatcher, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("outbox: txmanager is required")
	}

	channel := strings.TrimSpace(cfg.Channel)
	if channel == "" {
		channel = DefaultChannel
	}
	if !isSafeChannelName(channel) {
		return nil, fmt.Errorf("outbox: invalid notification channel %q", channel)
	}

	listenDSN := strings.TrimSpace(cfg.ListenDSN)
	if listenDSN != "" {
		if _, err := pgx.ParseConfig(listenDSN); err != nil {
			return nil, fmt.Errorf("outbox: invalid listen DSN: %w", err)
		}
	}

	pollInterval := cfg.PollInterval
	if pollInterval <= 0 {
		pollInterval = defaultPollInterval
	}
	batchSize := cfg.BatchSize
	if batchSize <= 0 {
		batchSize = defaultBatchSize
	}
	maxAttempts := cfg.MaxAttempts
	if maxAttempts <= 0 {
		maxAttempts = defaultMaxAttempts
	}
	baseBackoff := cfg.BaseBackoff
	if baseBackoff <= 0 {
		baseBackoff = defaultBaseBackoff
	}
	maxBackoff := cfg.MaxBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultMaxBackoff
	}
	if maxBackoff < baseBackoff {
		maxBackoff = baseBackoff
	}

	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	return &Dispatcher{
		txm:          cfg.TxManager,
		listenDSN:    listenDSN,
		channel:      channel,
		topicPrefix:  strings.TrimSpace(cfg.TopicPrefix),
		pollInterval: pollInterval,
		batchSize:    batchSize,
		maxAttempts:  maxAttempts,
		baseBackoff:  baseBackoff,
		maxBackoff:   maxBackoff,
		logger:       logger,
		handlers:     make(map[string][]HandlerFunc),
	}, nil
}

// Name returns the kernel module identifier for app.Module.
func (d *Dispatcher) Name() string {
	return "kernel.outbox"
}

// RegisterRoutes implements app.Module (outbox dispatcher exposes no HTTP/RPC routes).
func (d *Dispatcher) RegisterRoutes(_ *http.ServeMux, _ *connect.Server) error {
	return nil
}

// Subscribe registers fn for events matching topic.
func (d *Dispatcher) Subscribe(topic string, fn HandlerFunc) {
	topic = strings.TrimSpace(topic)
	if topic == "" || fn == nil {
		return
	}
	d.mu.Lock()
	d.handlers[topic] = append(d.handlers[topic], fn)
	d.mu.Unlock()
}

// DispatchOnce claims up to BatchSize pending events under FOR UPDATE SKIP LOCKED
// inside a System transaction, runs subscribed topic handlers, and updates each
// row's status (published or pending/dead_letter with exponential backoff) before commit.
func (d *Dispatcher) DispatchOnce(ctx context.Context) (int, error) {
	if d == nil || d.txm == nil {
		return 0, errors.New("outbox: dispatcher is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	batchTraceID := obs.TraceIDFromContext(ctx)
	if !obs.IsSafeTraceID(batchTraceID) {
		batchTraceID = obs.ResolveTraceID("", "")
	}

	processed := 0
	err := d.txm.WithinSystemTx(ctx, batchTraceID, uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		var (
			events []db.CoreOutboxEvent
			err    error
		)
		if d.topicPrefix != "" {
			events, err = q.ClaimPendingOutboxEventsByTopicPrefix(ctx, db.ClaimPendingOutboxEventsByTopicPrefixParams{
				TopicPrefix: d.topicPrefix,
				BatchLimit:  d.batchSize,
			})
		} else {
			events, err = q.ClaimPendingOutboxEvents(ctx, d.batchSize)
		}
		if err != nil {
			return fmt.Errorf("claim pending outbox events: %w", err)
		}
		if len(events) == 0 {
			return nil
		}

		var dbNow time.Time
		hasDBNow := false

		for _, evt := range events {
			handlers := d.topicHandlers(evt.Topic)
			evtCtx := d.eventContext(ctx, evt)

			if handleErr := d.invokeHandlers(evtCtx, evt, handlers); handleErr != nil {
				if !hasDBNow {
					if scanErr := tx.QueryRow(ctx, `SELECT now()`).Scan(&dbNow); scanErr != nil {
						return fmt.Errorf("query database time for backoff: %w", scanErr)
					}
					hasDBNow = true
				}
				if err := d.recordFailure(ctx, evtCtx, q, evt, dbNow, handleErr); err != nil {
					return err
				}
			} else {
				if err := q.MarkOutboxEventPublished(ctx, evt.ID); err != nil {
					return fmt.Errorf("mark outbox event %s published: %w", evt.ID, err)
				}
			}
			processed++
		}
		return nil
	})
	if err != nil {
		return 0, fmt.Errorf("outbox: dispatch batch: %w", err)
	}
	return processed, nil
}

func (d *Dispatcher) topicHandlers(topic string) []HandlerFunc {
	d.mu.RLock()
	registered := d.handlers[topic]
	copied := slices.Clone(registered)
	d.mu.RUnlock()
	return copied
}

func (d *Dispatcher) eventContext(ctx context.Context, evt db.CoreOutboxEvent) context.Context {
	evtCtx := obs.WithTenantID(ctx, evt.TenantID.String())
	if evt.TraceID.Valid && obs.IsSafeTraceID(evt.TraceID.String) {
		evtCtx = obs.WithTraceID(evtCtx, evt.TraceID.String)
	}
	return evtCtx
}

func (d *Dispatcher) invokeHandlers(ctx context.Context, evt db.CoreOutboxEvent, handlers []HandlerFunc) (retErr error) {
	if len(handlers) == 0 {
		return fmt.Errorf("no handler registered for topic %q", evt.Topic)
	}

	defer func() {
		if r := recover(); r != nil {
			d.logger.ErrorContext(ctx, "outbox handler panicked",
				"event_id", evt.ID.String(),
				"topic", evt.Topic,
				"panic", fmt.Sprint(r),
				"stack", string(debug.Stack()),
			)
			retErr = fmt.Errorf("outbox handler panicked: %v", r)
		}
	}()

	for _, fn := range handlers {
		if err := fn(ctx, evt); err != nil {
			return err
		}
	}
	return nil
}

func (d *Dispatcher) recordFailure(
	txCtx context.Context,
	evtCtx context.Context,
	q *db.Queries,
	evt db.CoreOutboxEvent,
	dbNow time.Time,
	handleErr error,
) error {
	backoff := d.computeBackoff(evt.Attempts)
	nextAttempt := dbNow.UTC().Add(backoff)
	errMsg := truncateString(handleErr.Error(), maxStoredErrorLen)
	nextAttempts := evt.Attempts + 1

	if nextAttempts >= d.maxAttempts {
		d.logger.ErrorContext(evtCtx, "outbox event moved to dead_letter",
			"event_id", evt.ID.String(),
			"topic", evt.Topic,
			"attempt", nextAttempts,
			"max_attempts", d.maxAttempts,
			"error", errMsg,
		)
	} else {
		d.logger.WarnContext(evtCtx, "outbox event dispatch failed, scheduled retry",
			"event_id", evt.ID.String(),
			"topic", evt.Topic,
			"attempt", nextAttempts,
			"max_attempts", d.maxAttempts,
			"next_attempt_at", nextAttempt.Format(time.RFC3339Nano),
			"error", errMsg,
		)
	}

	if err := q.MarkOutboxEventFailed(txCtx, db.MarkOutboxEventFailedParams{
		ID:            evt.ID,
		Attempts:      d.maxAttempts,
		NextAttemptAt: pgtype.Timestamptz{Time: nextAttempt, Valid: true},
		LastError:     pgtype.Text{String: errMsg, Valid: true},
	}); err != nil {
		return fmt.Errorf("mark outbox event %s failed: %w", evt.ID, err)
	}
	return nil
}

func (d *Dispatcher) computeBackoff(attempts int32) time.Duration {
	if attempts <= 0 {
		return min(d.baseBackoff, d.maxBackoff)
	}
	delay := d.baseBackoff
	for range attempts {
		if delay >= d.maxBackoff || delay > math.MaxInt64/2 {
			return d.maxBackoff
		}
		delay *= 2
	}
	return min(delay, d.maxBackoff)
}

// Start begins the background outbox worker loop combining PostgreSQL LISTEN/NOTIFY
// (when ListenDSN is configured) with periodic polling fallback.
func (d *Dispatcher) Start(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	d.lifecycleMu.Lock()
	if d.started {
		d.lifecycleMu.Unlock()
		return nil
	}

	loopCtx, cancelLoop := context.WithCancel(ctx)
	doneCh := make(chan struct{})
	notifyCh := make(chan struct{}, 1)
	listenReady := make(chan struct{})

	d.started = true
	d.cancelLoop = cancelLoop
	d.doneCh = doneCh
	d.lifecycleMu.Unlock()

	var wg sync.WaitGroup
	if d.listenDSN != "" {
		wg.Go(func() {
			d.runListenLoop(loopCtx, notifyCh, listenReady)
		})
	} else {
		close(listenReady)
	}

	wg.Go(func() {
		d.runDispatchLoop(ctx, loopCtx, notifyCh)
	})

	go func() {
		wg.Wait()
		close(doneCh)
	}()

	// Wait for the initial LISTEN registration (or first connection failure fallback)
	// so callers immediately publishing events after Start receive instant wake-ups.
	select {
	case <-listenReady:
	case <-loopCtx.Done():
	}
	return nil
}

// Stop signals the background worker loop to exit and waits for clean shutdown.
func (d *Dispatcher) Stop(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	d.lifecycleMu.Lock()
	if !d.started {
		d.lifecycleMu.Unlock()
		return nil
	}
	cancelLoop := d.cancelLoop
	doneCh := d.doneCh
	d.lifecycleMu.Unlock()

	cancelLoop()

	select {
	case <-doneCh:
		d.lifecycleMu.Lock()
		d.started = false
		d.cancelLoop = nil
		d.doneCh = nil
		d.lifecycleMu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (d *Dispatcher) runDispatchLoop(workCtx, loopCtx context.Context, notifyCh <-chan struct{}) {
	d.drain(workCtx, loopCtx)

	ticker := time.NewTicker(d.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-loopCtx.Done():
			return
		case <-notifyCh:
			d.drain(workCtx, loopCtx)
		case <-ticker.C:
			d.drain(workCtx, loopCtx)
		}
	}
}

func (d *Dispatcher) drain(workCtx, loopCtx context.Context) {
	for loopCtx.Err() == nil {
		n, err := d.DispatchOnce(workCtx)
		if err != nil {
			if loopCtx.Err() == nil && workCtx.Err() == nil {
				d.logger.ErrorContext(workCtx, "outbox dispatch cycle failed", "error", err)
			}
			return
		}
		if n < int(d.batchSize) {
			return
		}
	}
}

func (d *Dispatcher) runListenLoop(loopCtx context.Context, notifyCh chan<- struct{}, listenReady chan struct{}) {
	var readyOnce sync.Once
	signalReady := func() {
		readyOnce.Do(func() {
			close(listenReady)
		})
	}
	defer signalReady()

	backoff := listenReconnectBaseWait
	listenSQL := "LISTEN " + pgx.Identifier{d.channel}.Sanitize()

	for loopCtx.Err() == nil {
		conn, err := d.connectAndListen(loopCtx, listenSQL)
		signalReady()
		if err != nil {
			if loopCtx.Err() != nil {
				return
			}
			d.logger.Warn("outbox listen connection failed, retrying with polling fallback active",
				"channel", d.channel,
				"retry_in", backoff.String(),
				"error", err.Error(),
			)
			if !sleepWithContext(loopCtx, backoff) {
				return
			}
			backoff = min(backoff*2, listenReconnectMaxWait)
			continue
		}

		backoff = listenReconnectBaseWait
		// Drain anything committed before LISTEN took effect or while reconnecting.
		signalNotify(notifyCh)

		if err := d.waitNotifications(loopCtx, conn, notifyCh); err != nil && loopCtx.Err() == nil {
			d.logger.Warn("outbox listen connection dropped, reconnecting",
				"channel", d.channel,
				"error", err.Error(),
			)
		}
		closeConn(conn)
	}
}

func (d *Dispatcher) connectAndListen(loopCtx context.Context, listenSQL string) (*pgx.Conn, error) {
	connCtx, cancel := context.WithTimeout(loopCtx, listenConnectTimeout)
	defer cancel()

	conn, err := pgx.Connect(connCtx, d.listenDSN)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(connCtx, listenSQL); err != nil {
		closeConn(conn)
		return nil, err
	}
	return conn, nil
}

func (d *Dispatcher) waitNotifications(loopCtx context.Context, conn *pgx.Conn, notifyCh chan<- struct{}) error {
	for loopCtx.Err() == nil {
		if _, err := conn.WaitForNotification(loopCtx); err != nil {
			return err
		}
		signalNotify(notifyCh)
	}
	return loopCtx.Err()
}

func closeConn(conn *pgx.Conn) {
	if conn == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_ = conn.Close(closeCtx)
}

func signalNotify(ch chan<- struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func sleepWithContext(ctx context.Context, d time.Duration) bool {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

func isSafeChannelName(ch string) bool {
	if len(ch) == 0 || len(ch) > 63 {
		return false
	}
	for i := 0; i < len(ch); i++ {
		b := ch[i]
		isAlpha := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
		isDigit := b >= '0' && b <= '9'
		if i == 0 && !isAlpha {
			return false
		}
		if !isAlpha && !isDigit {
			return false
		}
	}
	return true
}

func truncateString(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	// Back off from mid-rune UTF-8 slices so stored errors remain valid UTF-8.
	n := maxBytes
	for n > 0 && (s[n]&0xc0) == 0x80 {
		n--
	}
	return s[:n]
}
