// Package realtime provides the authenticated Server-Sent Events (SSE) hub (K1)
// with strict tenant/org_unit/user scoping, bounded Last-Event-ID replay,
// keepalive heartbeats, graceful draining, and cross-instance relay via kernel/ha.
package realtime

import (
	"container/list"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	// DefaultSSEPath is the authenticated SSE endpoint mounted on the HTTP mux.
	DefaultSSEPath = "/api/v1/realtime/events"

	defaultHeartbeatInterval = 20 * time.Second
	defaultReplayBufferSize  = 256
	defaultMaxConnsPerUser   = 8
	defaultMaxConnsPerTenant = 256
	defaultSubscriberBufSize = 64
	defaultRetryHintMillis   = 3000
	maxEventTypeLen          = 128
	maxSeenEventIDs          = 2048
)

var _ app.Module = (*Hub)(nil)

// Event represents a tenant-scoped realtime notification broadcast over SSE.
type Event struct {
	ID           string          `json:"id"`
	Type         string          `json:"type"`
	TenantID     uuid.UUID       `json:"tenant_id"`
	OrgUnitID    uuid.NullUUID   `json:"org_unit_id,omitempty"`
	UserID       uuid.NullUUID   `json:"user_id,omitempty"`
	MembershipID uuid.NullUUID   `json:"membership_id,omitempty"`
	Payload      json.RawMessage `json:"payload,omitempty"`
	TraceID      string          `json:"trace_id,omitempty"`
	CreatedAt    time.Time       `json:"created_at"`
}

// HubConfig configures the SSE Event Hub and optional HA cross-instance relay.
type HubConfig struct {
	Bus               *ha.Bus
	AuthConfig        *iam.AuthConfig
	HeartbeatInterval time.Duration
	ReplayBufferSize  int
	MaxConnsPerUser   int
	MaxConnsPerTenant int
	Logger            *slog.Logger
}

type subscriber struct {
	id        uint64
	principal iam.Principal
	ch        chan Event
	drainCh   chan struct{}
	drainOnce sync.Once
}

func (s *subscriber) signalDrain() {
	s.drainOnce.Do(func() {
		close(s.drainCh)
	})
}

type tenantHistory struct {
	events []Event
}

// Hub manages authenticated SSE connections, tenant-scoped fan-out, replay buffers,
// graceful draining, and cross-instance event relay over PostgreSQL LISTEN/NOTIFY.
type Hub struct {
	bus               *ha.Bus
	authCfg           *iam.AuthConfig
	heartbeatInterval time.Duration
	replayBufferSize  int
	maxConnsPerUser   int
	maxConnsPerTenant int
	logger            *slog.Logger

	draining atomic.Bool
	nextSub  atomic.Uint64

	mu       sync.RWMutex
	subs     map[uuid.UUID]map[uint64]*subscriber
	byUser   map[string]int
	history  map[uuid.UUID]*tenantHistory
	seenList *list.List
	seenMap  map[string]*list.Element

	subBusMu sync.Mutex
	unsubBus func()

	connWG sync.WaitGroup
}

// New constructs a Hub and subscribes to ha.TopicSSEEvent when cfg.Bus is provided.
func New(cfg HubConfig) *Hub {
	hb := cfg.HeartbeatInterval
	if hb <= 0 {
		hb = defaultHeartbeatInterval
	}
	replay := cfg.ReplayBufferSize
	if replay <= 0 {
		replay = defaultReplayBufferSize
	}
	perUser := cfg.MaxConnsPerUser
	if perUser <= 0 {
		perUser = defaultMaxConnsPerUser
	}
	perTenant := cfg.MaxConnsPerTenant
	if perTenant <= 0 {
		perTenant = defaultMaxConnsPerTenant
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	var authCopy *iam.AuthConfig
	if cfg.AuthConfig != nil {
		c := *cfg.AuthConfig
		if c.Logger == nil {
			c.Logger = logger
		}
		authCopy = &c
	}

	h := &Hub{
		bus:               cfg.Bus,
		authCfg:           authCopy,
		heartbeatInterval: hb,
		replayBufferSize:  replay,
		maxConnsPerUser:   perUser,
		maxConnsPerTenant: perTenant,
		logger:            logger,
		subs:              make(map[uuid.UUID]map[uint64]*subscriber),
		byUser:            make(map[string]int),
		history:           make(map[uuid.UUID]*tenantHistory),
		seenList:          list.New(),
		seenMap:           make(map[string]*list.Element),
	}
	h.ensureBusSubscribed()
	return h
}

func (h *Hub) ensureBusSubscribed() {
	if h == nil || h.bus == nil {
		return
	}
	h.subBusMu.Lock()
	defer h.subBusMu.Unlock()
	if h.unsubBus != nil {
		return
	}
	h.unsubBus = h.bus.Subscribe(ha.TopicSSEEvent, h.handleBusMessage)
}

func (h *Hub) handleBusMessage(ctx context.Context, msg ha.Message) {
	if len(msg.Payload) == 0 {
		return
	}
	var evt Event
	if err := json.Unmarshal(msg.Payload, &evt); err != nil {
		h.logger.WarnContext(ctx, "realtime: ignore invalid bus event payload", "error", err)
		return
	}
	if evt.TenantID == uuid.Nil || evt.Type == "" {
		return
	}
	h.dispatchLocal(evt)
}

// Name implements app.Module.
func (h *Hub) Name() string {
	return "kernel.realtime"
}

// RegisterRoutes mounts GET /api/v1/realtime/events onto mux, wrapping with
// iam.AuthMiddleware whenever AuthConfig is configured.
func (h *Hub) RegisterRoutes(mux *http.ServeMux, _ *connect.Server) error {
	if mux == nil {
		return errors.New("realtime: mux is required")
	}
	var handler http.Handler = h
	if h.authCfg != nil {
		handler = iam.AuthMiddleware(*h.authCfg, h)
	}
	mux.Handle("GET "+DefaultSSEPath, handler)
	return nil
}

// Start enables SSE connections and ensures the HA relay subscription is active.
func (h *Hub) Start(context.Context) error {
	if h == nil {
		return errors.New("realtime: hub is not initialized")
	}
	h.draining.Store(false)
	h.ensureBusSubscribed()
	return nil
}

// Stop initiates graceful SSE draining: emits event: system.reconnect to connected clients,
// waits for stream handlers to exit before ctx expires, and unsubscribes from HA bus.
func (h *Hub) Stop(ctx context.Context) error {
	if h == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	h.draining.Store(true)

	h.subBusMu.Lock()
	if h.unsubBus != nil {
		h.unsubBus()
		h.unsubBus = nil
	}
	h.subBusMu.Unlock()

	h.mu.RLock()
	for _, tenantSubs := range h.subs {
		for _, s := range tenantSubs {
			s.signalDrain()
		}
	}
	h.mu.RUnlock()

	done := make(chan struct{})
	go func() {
		h.connWG.Wait()
		close(done)
	}()

	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Publish dispatches evt to local matching subscribers immediately and relays it
// across instances via ha.Bus when configured.
func (h *Hub) Publish(ctx context.Context, evt Event) error {
	if h == nil {
		return errors.New("realtime: hub is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	norm, busMsg, err := prepareEventAndBusMessage(ctx, evt)
	if err != nil {
		return err
	}

	h.dispatchLocal(norm)
	if h.bus != nil {
		if err := h.bus.Publish(ctx, busMsg); err != nil {
			return err
		}
	}
	return nil
}

// PublishTx emits evt transactionally over ha.Bus inside tx so SSE delivery
// happens strictly upon transaction commit and reaches every cluster instance.
func (h *Hub) PublishTx(ctx context.Context, tx pgx.Tx, evt Event) error {
	if h == nil {
		return errors.New("realtime: hub is not initialized")
	}
	if ctx == nil {
		return errors.New("realtime: nil context")
	}
	if tx == nil {
		return errors.New("realtime: tx is required")
	}
	norm, busMsg, err := prepareEventAndBusMessage(ctx, evt)
	if err != nil {
		return err
	}
	if h.bus != nil {
		return h.bus.PublishTx(ctx, tx, busMsg)
	}
	h.dispatchLocal(norm)
	return nil
}

func prepareEventAndBusMessage(ctx context.Context, evt Event) (Event, ha.Message, error) {
	if evt.TenantID == uuid.Nil {
		return Event{}, ha.Message{}, errcontract.ValidationFailed("err.validation.failed")
	}
	evtType := strings.TrimSpace(evt.Type)
	if evtType == "" || len(evtType) > maxEventTypeLen || strings.ContainsAny(evtType, "\r\n") {
		return Event{}, ha.Message{}, errcontract.ValidationFailed("err.validation.failed")
	}
	evt.Type = evtType

	if strings.TrimSpace(evt.ID) == "" {
		uid, err := uuid.NewV7()
		if err != nil {
			return Event{}, ha.Message{}, fmt.Errorf("realtime: generate event id: %w", err)
		}
		evt.ID = uid.String()
	} else {
		evt.ID = strings.TrimSpace(evt.ID)
	}
	if evt.CreatedAt.IsZero() {
		evt.CreatedAt = time.Now().UTC()
	} else {
		evt.CreatedAt = evt.CreatedAt.UTC()
	}
	if strings.TrimSpace(evt.TraceID) == "" {
		evt.TraceID = obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	}
	if len(evt.Payload) == 0 {
		evt.Payload = json.RawMessage("{}")
	} else if !json.Valid(evt.Payload) {
		return Event{}, ha.Message{}, errcontract.ValidationFailed("err.validation.failed")
	}

	raw, err := json.Marshal(evt)
	if err != nil {
		return Event{}, ha.Message{}, fmt.Errorf("realtime: marshal event: %w", err)
	}
	msg := ha.Message{
		Topic:    ha.TopicSSEEvent,
		TenantID: evt.TenantID.String(),
		Key:      evt.Type,
		TraceID:  evt.TraceID,
		Payload:  raw,
	}
	return evt, msg, nil
}

func (h *Hub) dispatchLocal(evt Event) {
	if h == nil || evt.TenantID == uuid.Nil || evt.ID == "" {
		return
	}

	h.mu.Lock()
	if _, already := h.seenMap[evt.ID]; already {
		h.mu.Unlock()
		return
	}
	elem := h.seenList.PushBack(evt.ID)
	h.seenMap[evt.ID] = elem
	for h.seenList.Len() > maxSeenEventIDs {
		oldest := h.seenList.Front()
		if oldest == nil {
			break
		}
		if idStr, ok := oldest.Value.(string); ok {
			delete(h.seenMap, idStr)
		}
		h.seenList.Remove(oldest)
	}

	hist := h.history[evt.TenantID]
	if hist == nil {
		hist = &tenantHistory{}
		h.history[evt.TenantID] = hist
	}
	hist.events = append(hist.events, cloneEvent(evt))
	if len(hist.events) > h.replayBufferSize {
		hist.events = slices.Clone(hist.events[len(hist.events)-h.replayBufferSize:])
	}

	var targets []*subscriber
	for _, s := range h.subs[evt.TenantID] {
		if matchesPrincipal(evt, s.principal) {
			targets = append(targets, s)
		}
	}
	h.mu.Unlock()

	for _, s := range targets {
		select {
		case s.ch <- evt:
		default:
			h.logger.Warn("realtime: drop slow subscriber event",
				"tenant_id", evt.TenantID.String(),
				"user_id", s.principal.UserID.String(),
				"event_type", evt.Type,
			)
		}
	}
}

func cloneEvent(evt Event) Event {
	if evt.Payload != nil {
		evt.Payload = slices.Clone(evt.Payload)
	}
	return evt
}

func matchesPrincipal(evt Event, p iam.Principal) bool {
	if evt.TenantID == uuid.Nil || evt.TenantID != p.TenantID {
		return false
	}
	if evt.MembershipID.Valid && evt.MembershipID.UUID != p.MembershipID {
		return false
	}
	if evt.UserID.Valid && evt.UserID.UUID != p.UserID {
		return false
	}
	if evt.OrgUnitID.Valid {
		if p.OrgUnitID == uuid.Nil {
			return isTenantWidePrincipal(p)
		}
		if evt.OrgUnitID.UUID != p.OrgUnitID {
			return false
		}
	}
	return true
}

func isTenantWidePrincipal(p iam.Principal) bool {
	if p.PrincipalType == txmanager.PrincipalSystem {
		return true
	}
	return slices.Contains(p.Roles, "admin") ||
		slices.Contains(p.Roles, "tenant_admin") ||
		slices.Contains(p.Roles, "super_admin")
}

// ServeHTTP handles GET /api/v1/realtime/events for an authenticated Principal.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		writeSSEJSONError(w, r.Context(), http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", "err.http.method_not_allowed", false)
		return
	}
	if h == nil {
		writeSSEJSONError(w, r.Context(), http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "err.resiliency.unavailable", true)
		return
	}
	if h.draining.Load() {
		w.Header().Set("Retry-After", "2")
		writeSSEJSONError(w, r.Context(), http.StatusServiceUnavailable, "SERVICE_UNAVAILABLE", "err.realtime.draining", true)
		return
	}

	p := iam.PrincipalFromContext(r.Context())
	if !p.Authenticated || p.TenantID == uuid.Nil {
		writeSSEJSONError(w, r.Context(), http.StatusUnauthorized, "UNAUTHENTICATED", "err.iam.unauthenticated", false)
		return
	}

	lastEventID := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	sub, replay, limitErr := h.registerSubscriber(p, lastEventID)
	if limitErr != nil {
		w.Header().Set("Retry-After", "5")
		writeSSEJSONError(w, r.Context(), http.StatusTooManyRequests, "RATE_LIMITED", "err.resiliency.rate_limited", true)
		return
	}

	h.connWG.Add(1)
	defer func() {
		h.unregisterSubscriber(p, sub.id)
		h.connWG.Done()
	}()

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{})

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-store")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	if _, err := fmt.Fprintf(w, "retry: %d\n\n", defaultRetryHintMillis); err != nil {
		return
	}

	seenReplay := make(map[string]struct{}, len(replay))
	for _, evt := range replay {
		if err := writeSSEEvent(w, evt); err != nil {
			return
		}
		seenReplay[evt.ID] = struct{}{}
	}
	if err := rc.Flush(); err != nil {
		return
	}

	heartbeat := time.NewTicker(h.heartbeatInterval)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-sub.drainCh:
			_, _ = fmt.Fprint(w, "event: system.reconnect\ndata: {\"reason\":\"server_draining\"}\n\n")
			_ = rc.Flush()
			return
		case evt := <-sub.ch:
			if _, dup := seenReplay[evt.ID]; dup {
				delete(seenReplay, evt.ID)
				continue
			}
			if err := writeSSEEvent(w, evt); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
				return
			}
			if err := rc.Flush(); err != nil {
				return
			}
		}
	}
}

func (h *Hub) registerSubscriber(p iam.Principal, lastEventID string) (*subscriber, []Event, error) {
	userKey := p.TenantID.String() + "|" + p.UserID.String()
	subID := h.nextSub.Add(1)
	sub := &subscriber{
		id:        subID,
		principal: p,
		ch:        make(chan Event, defaultSubscriberBufSize),
		drainCh:   make(chan struct{}),
	}

	h.mu.Lock()
	defer h.mu.Unlock()

	if len(h.subs[p.TenantID]) >= h.maxConnsPerTenant {
		return nil, nil, errors.New("realtime: tenant connection limit reached")
	}
	if p.UserID != uuid.Nil && h.byUser[userKey] >= h.maxConnsPerUser {
		return nil, nil, errors.New("realtime: user connection limit reached")
	}

	var replay []Event
	if lastEventID != "" {
		if hist := h.history[p.TenantID]; hist != nil {
			startIdx := -1
			for i, e := range hist.events {
				if e.ID == lastEventID {
					startIdx = i + 1
					break
				}
			}
			if startIdx >= 0 && startIdx < len(hist.events) {
				for _, e := range hist.events[startIdx:] {
					if matchesPrincipal(e, p) {
						replay = append(replay, cloneEvent(e))
					}
				}
			}
		}
	}

	tenantMap := h.subs[p.TenantID]
	if tenantMap == nil {
		tenantMap = make(map[uint64]*subscriber)
		h.subs[p.TenantID] = tenantMap
	}
	tenantMap[subID] = sub
	if p.UserID != uuid.Nil {
		h.byUser[userKey]++
	}
	return sub, replay, nil
}

func (h *Hub) unregisterSubscriber(p iam.Principal, subID uint64) {
	userKey := p.TenantID.String() + "|" + p.UserID.String()
	h.mu.Lock()
	defer h.mu.Unlock()

	if tenantMap, ok := h.subs[p.TenantID]; ok {
		if _, exists := tenantMap[subID]; exists {
			delete(tenantMap, subID)
			if len(tenantMap) == 0 {
				delete(h.subs, p.TenantID)
			}
			if p.UserID != uuid.Nil {
				if cur := h.byUser[userKey]; cur <= 1 {
					delete(h.byUser, userKey)
				} else {
					h.byUser[userKey] = cur - 1
				}
			}
		}
	}
}

// ActiveConnections returns the number of active SSE subscribers for tenantID.
func (h *Hub) ActiveConnections(tenantID uuid.UUID) int {
	if h == nil || tenantID == uuid.Nil {
		return 0
	}
	h.mu.RLock()
	n := len(h.subs[tenantID])
	h.mu.RUnlock()
	return n
}

func writeSSEEvent(w http.ResponseWriter, evt Event) error {
	envelope, err := json.Marshal(struct {
		ID        string          `json:"id"`
		Type      string          `json:"type"`
		TenantID  string          `json:"tenant_id"`
		OrgUnitID string          `json:"org_unit_id,omitempty"`
		TraceID   string          `json:"trace_id,omitempty"`
		CreatedAt string          `json:"created_at"`
		Payload   json.RawMessage `json:"payload,omitempty"`
	}{
		ID:       evt.ID,
		Type:     evt.Type,
		TenantID: evt.TenantID.String(),
		OrgUnitID: func() string {
			if evt.OrgUnitID.Valid {
				return evt.OrgUnitID.UUID.String()
			}
			return ""
		}(),
		TraceID:   evt.TraceID,
		CreatedAt: evt.CreatedAt.Format(time.RFC3339Nano),
		Payload:   evt.Payload,
	})
	if err != nil {
		return err
	}
	_, err = fmt.Fprintf(w, "id: %s\nevent: %s\ndata: %s\n\n", evt.ID, evt.Type, envelope)
	return err
}

func writeSSEJSONError(w http.ResponseWriter, ctx context.Context, status int, code, i18nKey string, retryable bool) {
	body, err := json.Marshal(struct {
		Code      string `json:"code"`
		I18nKey   string `json:"i18n_key"`
		TraceID   string `json:"trace_id"`
		Retryable bool   `json:"retryable"`
	}{
		Code:      code,
		I18nKey:   i18nKey,
		TraceID:   obs.TraceIDFromContext(ctx),
		Retryable: retryable,
	})
	if err != nil {
		http.Error(w, strconv.Itoa(status), status)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(append(body, '\n'))
}
