package ha

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	// DefaultChannel is the PostgreSQL LISTEN/NOTIFY channel used for kernel HA broadcasts.
	DefaultChannel = "ygg_ha_bus"

	// TopicConfigInvalidate invalidates cached dynamic configuration keys across instances.
	TopicConfigInvalidate = "invalidate.config"
	// TopicIAMInvalidate invalidates cached RBAC/Cedar policy snapshots across instances.
	TopicIAMInvalidate = "invalidate.iam"
	// TopicApprovalPolicyInvalidate invalidates cached approval policies across instances.
	TopicApprovalPolicyInvalidate = "invalidate.approval_policies"
	// TopicTenantStatusInvalidate invalidates cached tenant lifecycle status across instances.
	TopicTenantStatusInvalidate = "invalidate.tenant_status"
	// TopicSSEEvent relays scoped realtime SSE events across instances (K1 + K4).
	TopicSSEEvent = "sse.event"

	maxNotifyPayloadBytes   = 7500
	listenConnectTimeout    = 5 * time.Second
	listenReconnectBaseWait = 100 * time.Millisecond
	listenReconnectMaxWait  = 5 * time.Second
)

var _ app.Module = (*Bus)(nil)

// Message represents a JSON payload broadcast over PostgreSQL LISTEN/NOTIFY.
type Message struct {
	Topic    string          `json:"topic"`
	TenantID string          `json:"tenant_id,omitempty"`
	Key      string          `json:"key,omitempty"`
	SenderID string          `json:"sender_id,omitempty"`
	TraceID  string          `json:"trace_id,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
}

// HandlerFunc handles an incoming HA broadcast message.
type HandlerFunc func(ctx context.Context, msg Message)

// BusConfig configures a cross-instance PostgreSQL LISTEN/NOTIFY broadcast Bus.
type BusConfig struct {
	TxManager  *txmanager.TxManager
	ListenDSN  string
	Channel    string
	InstanceID string
	Logger     *slog.Logger
}

// Bus implements app.Module to publish transactional HA invalidation/relay messages
// and dispatch PostgreSQL NOTIFY events to in-process subscribers across cluster nodes.
type Bus struct {
	txm        *txmanager.TxManager
	listenDSN  string
	channel    string
	instanceID string
	logger     *slog.Logger

	subMu  sync.RWMutex
	nextID atomic.Uint64
	subs   map[string]map[uint64]HandlerFunc

	lifecycleMu sync.Mutex
	started     bool
	cancelLoop  context.CancelFunc
	doneCh      chan struct{}
}

// NewBus validates cfg and constructs a cross-instance Bus.
func NewBus(cfg BusConfig) (*Bus, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("ha: txmanager is required")
	}

	channel := strings.TrimSpace(cfg.Channel)
	if channel == "" {
		channel = DefaultChannel
	}
	if !isSafeChannelName(channel) {
		return nil, fmt.Errorf("ha: invalid notification channel %q", channel)
	}

	listenDSN := strings.TrimSpace(cfg.ListenDSN)
	if listenDSN != "" {
		if _, err := pgx.ParseConfig(listenDSN); err != nil {
			return nil, fmt.Errorf("ha: invalid listen dsn: %w", err)
		}
	}

	instanceID := strings.TrimSpace(cfg.InstanceID)
	if instanceID == "" {
		uid, err := uuid.NewV7()
		if err != nil {
			return nil, fmt.Errorf("ha: generate instance id: %w", err)
		}
		instanceID = "inst-" + uid.String()
	}

	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	return &Bus{
		txm:        cfg.TxManager,
		listenDSN:  listenDSN,
		channel:    channel,
		instanceID: instanceID,
		logger:     logger,
		subs:       make(map[string]map[uint64]HandlerFunc),
	}, nil
}

// Name returns the kernel module identifier for app.Module.
func (b *Bus) Name() string {
	return "kernel.ha.bus"
}

// RegisterRoutes implements app.Module (HA bus exposes no HTTP/RPC endpoints).
func (b *Bus) RegisterRoutes(_ *http.ServeMux, _ *connect.Server) error {
	return nil
}

// InstanceID returns the unique instance identifier stamped on published messages.
func (b *Bus) InstanceID() string {
	if b == nil {
		return ""
	}
	return b.instanceID
}

// Subscribe registers fn for topic (or "*" for all topics) and returns an unsubscribe closure.
func (b *Bus) Subscribe(topic string, fn HandlerFunc) func() {
	if b == nil || fn == nil {
		return func() {}
	}
	normTopic := strings.TrimSpace(topic)
	if normTopic == "" {
		return func() {}
	}

	id := b.nextID.Add(1)

	b.subMu.Lock()
	if b.subs == nil {
		b.subs = make(map[string]map[uint64]HandlerFunc)
	}
	byID := b.subs[normTopic]
	if byID == nil {
		byID = make(map[uint64]HandlerFunc)
		b.subs[normTopic] = byID
	}
	byID[id] = fn
	b.subMu.Unlock()

	return func() {
		b.subMu.Lock()
		defer b.subMu.Unlock()
		if handlers, ok := b.subs[normTopic]; ok {
			delete(handlers, id)
			if len(handlers) == 0 {
				delete(b.subs, normTopic)
			}
		}
	}
}

// PublishTx emits msg over PostgreSQL pg_notify inside tx so notifications fire
// atomically only when tx commits.
func (b *Bus) PublishTx(ctx context.Context, tx pgx.Tx, msg Message) error {
	if b == nil {
		return errors.New("ha: bus is not initialized")
	}
	if ctx == nil {
		return errors.New("ha: nil context")
	}
	if tx == nil {
		return errors.New("ha: tx is required")
	}

	rawPayload, err := b.preparePayload(ctx, msg)
	if err != nil {
		return err
	}

	if _, err := tx.Exec(ctx, `SELECT pg_notify($1, $2)`, b.channel, string(rawPayload)); err != nil {
		return fmt.Errorf("ha: pg_notify on %q: %w", b.channel, err)
	}
	return nil
}

// Publish broadcasts msg via a short WithinSystemTx transaction.
// Callers performing DB mutations should prefer PublishTx on the active transaction.
func (b *Bus) Publish(ctx context.Context, msg Message) error {
	if b == nil || b.txm == nil {
		return errors.New("ha: bus is not initialized")
	}
	if ctx == nil {
		return errors.New("ha: nil context")
	}

	traceID := resolveHATraceID(ctx, "ha-bus")
	return b.txm.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
		return b.PublishTx(ctx, tx, msg)
	})
}

func (b *Bus) preparePayload(ctx context.Context, msg Message) ([]byte, error) {
	msg.Topic = strings.TrimSpace(msg.Topic)
	if msg.Topic == "" {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "topic",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	if strings.TrimSpace(msg.SenderID) == "" {
		msg.SenderID = b.instanceID
	}
	if strings.TrimSpace(msg.TraceID) == "" {
		msg.TraceID = resolveHATraceID(ctx, "ha-bus")
	} else if !obs.IsSafeTraceID(msg.TraceID) {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "trace_id",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.validation.invalid_trace_id",
		})
	}
	if len(msg.Payload) > 0 && !json.Valid(msg.Payload) {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "payload",
			Code:    "INVALID_JSON",
			I18NKey: "err.validation.invalid_json",
		})
	}

	raw, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("ha: marshal bus message: %w", err)
	}
	if len(raw) > maxNotifyPayloadBytes {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "payload",
			Code:    "PAYLOAD_TOO_LARGE",
			I18NKey: "err.ha.payload_too_large",
		})
	}
	return raw, nil
}

// Start begins listening on the configured PostgreSQL notification channel.
// It waits until the initial LISTEN subscription is active (or ListenDSN is empty).
func (b *Bus) Start(ctx context.Context) error {
	if b == nil {
		return errors.New("ha: bus is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	b.lifecycleMu.Lock()
	if b.started {
		b.lifecycleMu.Unlock()
		return nil
	}

	loopCtx, cancelLoop := context.WithCancel(context.WithoutCancel(ctx))
	doneCh := make(chan struct{})
	listenReady := make(chan struct{})

	b.started = true
	b.cancelLoop = cancelLoop
	b.doneCh = doneCh
	b.lifecycleMu.Unlock()

	if b.listenDSN == "" {
		close(listenReady)
		close(doneCh)
		return nil
	}

	go func() {
		defer close(doneCh)
		b.runListenLoop(loopCtx, listenReady)
	}()

	select {
	case <-listenReady:
		return nil
	case <-ctx.Done():
		_ = b.Stop(context.Background())
		return ctx.Err()
	}
}

// Stop terminates the background LISTEN loop and waits for clean shutdown.
func (b *Bus) Stop(ctx context.Context) error {
	if b == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	b.lifecycleMu.Lock()
	if !b.started {
		b.lifecycleMu.Unlock()
		return nil
	}
	cancelLoop := b.cancelLoop
	doneCh := b.doneCh
	b.lifecycleMu.Unlock()

	cancelLoop()

	select {
	case <-doneCh:
		b.lifecycleMu.Lock()
		b.started = false
		b.cancelLoop = nil
		b.doneCh = nil
		b.lifecycleMu.Unlock()
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (b *Bus) runListenLoop(loopCtx context.Context, listenReady chan struct{}) {
	var readyOnce sync.Once
	signalReady := func() {
		readyOnce.Do(func() {
			close(listenReady)
		})
	}
	defer signalReady()

	backoff := listenReconnectBaseWait
	listenSQL := "LISTEN " + pgx.Identifier{b.channel}.Sanitize()

	for loopCtx.Err() == nil {
		conn, err := b.connectAndListen(loopCtx, listenSQL)
		signalReady()
		if err != nil {
			if loopCtx.Err() != nil {
				return
			}
			b.logger.WarnContext(loopCtx, "ha bus listen connection failed, retrying",
				"channel", b.channel,
				"retry_in", backoff.String(),
				"error", err,
			)
			if !sleepContext(loopCtx, backoff) {
				return
			}
			backoff = min(backoff*2, listenReconnectMaxWait)
			continue
		}

		backoff = listenReconnectBaseWait
		if err := b.waitLoop(loopCtx, conn); err != nil && loopCtx.Err() == nil {
			b.logger.WarnContext(loopCtx, "ha bus listen connection dropped, reconnecting",
				"channel", b.channel,
				"error", err,
			)
		}
		closePGConn(conn)
	}
}

func (b *Bus) connectAndListen(loopCtx context.Context, listenSQL string) (*pgx.Conn, error) {
	connCtx, cancel := context.WithTimeout(loopCtx, listenConnectTimeout)
	defer cancel()

	conn, err := pgx.Connect(connCtx, b.listenDSN)
	if err != nil {
		return nil, err
	}
	if _, err := conn.Exec(connCtx, listenSQL); err != nil {
		closePGConn(conn)
		return nil, err
	}
	return conn, nil
}

func (b *Bus) waitLoop(loopCtx context.Context, conn *pgx.Conn) error {
	for loopCtx.Err() == nil {
		notif, err := conn.WaitForNotification(loopCtx)
		if err != nil {
			return err
		}
		if notif == nil || notif.Payload == "" {
			continue
		}
		b.handleRawNotification(loopCtx, notif.Payload)
	}
	return loopCtx.Err()
}

func (b *Bus) handleRawNotification(ctx context.Context, raw string) {
	var msg Message
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		b.logger.WarnContext(ctx, "ha bus ignored malformed payload",
			"channel", b.channel,
			"error", err,
		)
		return
	}

	msg.Topic = strings.TrimSpace(msg.Topic)
	if msg.Topic == "" {
		return
	}

	msgCtx := ctx
	if msg.TenantID != "" {
		msgCtx = obs.WithTenantID(msgCtx, msg.TenantID)
	}
	if obs.IsSafeTraceID(msg.TraceID) {
		msgCtx = obs.WithTraceID(msgCtx, msg.TraceID)
	}

	handlers := b.matchingHandlers(msg.Topic)
	for _, fn := range handlers {
		b.invokeHandlerSafely(msgCtx, msg, fn)
	}
}

func (b *Bus) matchingHandlers(topic string) []HandlerFunc {
	b.subMu.RLock()
	defer b.subMu.RUnlock()

	var out []HandlerFunc
	for _, fn := range b.subs[topic] {
		out = append(out, fn)
	}
	for _, fn := range b.subs["*"] {
		out = append(out, fn)
	}
	return out
}

func (b *Bus) invokeHandlerSafely(ctx context.Context, msg Message, fn HandlerFunc) {
	defer func() {
		if r := recover(); r != nil {
			b.logger.ErrorContext(ctx, "ha bus subscriber panicked",
				"topic", msg.Topic,
				"panic", fmt.Sprint(r),
				"stack", string(debug.Stack()),
			)
		}
	}()
	fn(ctx, msg)
}

func closePGConn(conn *pgx.Conn) {
	if conn == nil {
		return
	}
	closeCtx, cancel := context.WithTimeout(context.Background(), releaseTimeout)
	defer cancel()
	_ = conn.Close(closeCtx)
}

func resolveHATraceID(ctx context.Context, prefix string) string {
	if existing := obs.TraceIDFromContext(ctx); existing != "" && obs.IsSafeTraceID(existing) {
		return existing
	}
	uid, err := uuid.NewV7()
	if err != nil {
		return obs.ResolveTraceID("", "")
	}
	return prefix + "-" + strings.ReplaceAll(uid.String(), "-", "")[:16]
}

func sleepContext(ctx context.Context, d time.Duration) bool {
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
