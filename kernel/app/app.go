package app

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	shellv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/shell/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/shell/v1/shellv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/uischema"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

const defaultModuleRollbackTimeout = 10 * time.Second

// Module defines a compile-time Yggdrasil kernel or application module lifecycle.
type Module interface {
	Name() string
	RegisterRoutes(mux *http.ServeMux, rpc *connect.Server) error
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
}

// Config configures an App orchestrator and its core HTTP/ConnectRPC infrastructure.
type Config struct {
	AppName          string
	ServerVersion    string
	MinClientVersion string
	SingleTenant     bool
	AllowedOrigins   []string
	TxManager        *txmanager.TxManager
	Cedar            *iam.CedarEngine
	AuthConfig       *iam.AuthConfig
	AuthService      iamv1connect.AuthServiceHandler
	Metrics          *obs.Metrics
	Logger           *slog.Logger
	ReadyCheck       func(context.Context) error
	NavItems         []*shellv1.NavItem
	ActionProbes     []string
	SchemaRegistry   *uischema.Registry
	UIFS             fs.FS
}

// App orchestrates module registration, ConnectRPC + HTTP routing, observability,
// and deterministic Start/Stop lifecycle management.
type App struct {
	mu             sync.Mutex
	cfg            Config
	logger         *slog.Logger
	metrics        *obs.Metrics
	cedar          *iam.CedarEngine
	schemaRegistry *uischema.Registry
	uiFS           fs.FS
	mux            *http.ServeMux
	rpc            *connect.Server
	shell          *ShellService
	modules        []Module
	moduleNames    map[string]struct{}
	startedCount   int
	routesBuilt    bool
	handler        http.Handler
}

// New constructs an App orchestrator with errcontract, optional IAM AuthInterceptor,
// ShellService, UI schema endpoint, and /healthz, /readyz, /metrics endpoints.
func New(cfg Config) (*App, error) {
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	metrics := cfg.Metrics
	if metrics == nil {
		metrics = obs.NewMetrics()
	}
	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("app: initialize default cedar engine: %w", err)
		}
	}
	schemaReg := cfg.SchemaRegistry
	if schemaReg == nil {
		schemaReg = uischema.NewRegistry()
	}

	interceptors := []connect.ServerInterceptor{
		errcontract.NewInterceptor(logger),
	}
	if cfg.AuthConfig != nil {
		interceptors = append(interceptors, iam.AuthInterceptor(normalizeAuthConfig(cfg.AuthConfig, cfg.TxManager, logger)))
	}

	rpc := connect.NewServer(interceptors...)
	mux := http.NewServeMux()

	shellSvc, err := NewShellService(ShellServiceConfig{
		AppName:          cfg.AppName,
		ServerVersion:    cfg.ServerVersion,
		MinClientVersion: cfg.MinClientVersion,
		SingleTenant:     cfg.SingleTenant,
		TxManager:        cfg.TxManager,
		Cedar:            cedarEng,
		NavItems:         cfg.NavItems,
		ActionProbes:     cfg.ActionProbes,
		Logger:           logger,
	})
	if err != nil {
		return nil, err
	}

	a := &App{
		cfg:            cfg,
		logger:         logger,
		metrics:        metrics,
		cedar:          cedarEng,
		schemaRegistry: schemaReg,
		uiFS:           cfg.UIFS,
		mux:            mux,
		rpc:            rpc,
		shell:          shellSvc,
		moduleNames:    make(map[string]struct{}),
	}
	return a, nil
}

func normalizeAuthConfig(raw *iam.AuthConfig, txm *txmanager.TxManager, logger *slog.Logger) iam.AuthConfig {
	authCfg := *raw
	if authCfg.Logger == nil {
		authCfg.Logger = logger
	}
	if authCfg.TxManager == nil {
		authCfg.TxManager = txm
	}
	return authCfg
}

// Register appends modules in deterministic startup order, rejecting nil or duplicate names.
func (a *App) Register(modules ...Module) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.routesBuilt || a.startedCount > 0 {
		return errors.New("app: cannot register modules after routes have been built or app started")
	}

	for _, m := range modules {
		if m == nil {
			return errors.New("app: module must not be nil")
		}
		name := strings.TrimSpace(m.Name())
		if name == "" {
			return errors.New("app: module name must not be empty")
		}
		if _, exists := a.moduleNames[name]; exists {
			return fmt.Errorf("app: duplicate module name %q", name)
		}
		a.moduleNames[name] = struct{}{}
		a.modules = append(a.modules, m)
	}
	return nil
}

// AddNavItems appends shell navigation items prior to serving manifest requests.
func (a *App) AddNavItems(items ...*shellv1.NavItem) {
	a.shell.AddNavItems(items...)
}

// AddActionProbes appends Cedar actions evaluated for GrantedPermissions during GetManifest.
func (a *App) AddActionProbes(actions ...string) {
	a.shell.AddActionProbes(actions...)
}

// RegisterSchema compiles FormSchema and GridSchema for md and registers them at
// GET /api/ui/schemas/{name} protected by Cedar action requiredAction (defaults to "shell.manifest.read").
func (a *App) RegisterSchema(name string, md protoreflect.MessageDescriptor, requiredAction string) error {
	if a == nil || a.schemaRegistry == nil {
		return errors.New("app: schema registry is not initialized")
	}
	return a.schemaRegistry.RegisterMessage(name, md, requiredAction)
}

// SetUIFS sets the embedded SvelteKit SPA filesystem mounted at "/" when routes are built.
func (a *App) SetUIFS(uiFS fs.FS) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.routesBuilt {
		a.logger.Warn("app: SetUIFS called after routes have been built; ignoring")
		return
	}
	a.uiFS = uiFS
}

// Handler builds routes (once) and returns the complete HTTP handler wrapped with
// TraceMiddleware and strict CORS allowlist enforcement.
func (a *App) Handler() (http.Handler, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if err := a.buildRoutesLocked(); err != nil {
		return nil, err
	}
	return a.handler, nil
}

func (a *App) buildRoutesLocked() error {
	if a.routesBuilt {
		return nil
	}

	a.mux.Handle("GET /healthz", obs.HealthzHandler(a.cfg.ServerVersion))
	readyCheck := a.cfg.ReadyCheck
	if readyCheck == nil && a.cfg.TxManager != nil {
		readyCheck = a.cfg.TxManager.Ping
	}
	a.mux.Handle("GET /readyz", obs.ReadyzHandler(readyCheck))
	a.mux.Handle("GET /metrics", a.metrics.Handler())

	schemaHandler := a.schemaRegistry.Handler(a.cedar, a.logger)
	if a.cfg.AuthConfig != nil {
		schemaHandler = iam.AuthMiddleware(normalizeAuthConfig(a.cfg.AuthConfig, a.cfg.TxManager, a.logger), schemaHandler)
	}
	a.mux.Handle("GET /api/ui/schemas/{name}", schemaHandler)

	shellv1connect.RegisterShellServiceHandler(a.rpc, a.shell)
	if a.cfg.AuthService != nil {
		iamv1connect.RegisterAuthServiceHandler(a.rpc, a.cfg.AuthService)
	}

	for _, m := range a.modules {
		if err := m.RegisterRoutes(a.mux, a.rpc); err != nil {
			return fmt.Errorf("app: register routes for module %s: %w", m.Name(), err)
		}
	}

	connecthttp.Mount(a.mux, a.rpc)
	if a.uiFS != nil {
		a.mux.Handle("/", SPAHandler(a.uiFS))
	}

	a.handler = obs.TraceMiddleware(
		CORSMiddleware(a.cfg.AllowedOrigins, a.mux),
		a.logger,
		a.metrics,
	)
	a.routesBuilt = true
	return nil
}

// Start builds routes and starts registered modules in exact registration order.
// If any module fails to start, previously started modules are stopped in reverse order.
func (a *App) Start(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.startedCount > 0 {
		return nil
	}
	if err := a.buildRoutesLocked(); err != nil {
		return err
	}

	for i, m := range a.modules {
		if err := m.Start(ctx); err != nil {
			a.rollbackStartedLocked(ctx, i-1)
			return fmt.Errorf("app: start module %s: %w", m.Name(), err)
		}
		a.startedCount = i + 1
	}
	return nil
}

func (a *App) rollbackStartedLocked(ctx context.Context, lastIdx int) {
	if lastIdx < 0 {
		a.startedCount = 0
		return
	}
	rbCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), defaultModuleRollbackTimeout)
	defer cancel()

	for j := lastIdx; j >= 0; j-- {
		if stopErr := a.modules[j].Stop(rbCtx); stopErr != nil {
			a.logger.ErrorContext(rbCtx, "app rollback module stop failed",
				"module", a.modules[j].Name(),
				"error", stopErr,
			)
		}
	}
	a.startedCount = 0
}

// Stop stops started modules in reverse registration order, returning any joined errors.
func (a *App) Stop(ctx context.Context) error {
	a.mu.Lock()
	defer a.mu.Unlock()

	if a.startedCount == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	var errs []error
	for j := a.startedCount - 1; j >= 0; j-- {
		if err := a.modules[j].Stop(ctx); err != nil {
			errs = append(errs, fmt.Errorf("app: stop module %s: %w", a.modules[j].Name(), err))
		}
	}
	a.startedCount = 0
	return errors.Join(errs...)
}

// ShellServiceConfig configures ShellService.
type ShellServiceConfig struct {
	AppName          string
	ServerVersion    string
	MinClientVersion string
	SingleTenant     bool
	TxManager        *txmanager.TxManager
	Cedar            *iam.CedarEngine
	NavItems         []*shellv1.NavItem
	ActionProbes     []string
	Validator        protovalidate.Validator
	Logger           *slog.Logger
}

// ShellService implements shellv1connect.ShellServiceHandler with server-side
// Cedar authorization filtering for navigation items and manifest access.
type ShellService struct {
	appName          string
	serverVersion    string
	minClientVersion string
	singleTenant     bool
	txManager        *txmanager.TxManager
	cedar            *iam.CedarEngine
	validator        protovalidate.Validator
	logger           *slog.Logger

	navMu        sync.RWMutex
	navItems     []*shellv1.NavItem
	actionProbes []string
}

// NewShellService constructs a ShellService handler.
func NewShellService(cfg ShellServiceConfig) (*ShellService, error) {
	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("app: initialize shell cedar engine: %w", err)
		}
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, fmt.Errorf("app: initialize shell validator: %w", err)
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	cloned := make([]*shellv1.NavItem, 0, len(cfg.NavItems))
	for _, item := range cfg.NavItems {
		if item != nil {
			cloned = append(cloned, proto.Clone(item).(*shellv1.NavItem))
		}
	}

	probes := make([]string, 0, len(cfg.ActionProbes))
	for _, act := range cfg.ActionProbes {
		if trimmed := strings.TrimSpace(act); trimmed != "" {
			probes = append(probes, trimmed)
		}
	}

	return &ShellService{
		appName:          cfg.AppName,
		serverVersion:    cfg.ServerVersion,
		minClientVersion: cfg.MinClientVersion,
		singleTenant:     cfg.SingleTenant,
		txManager:        cfg.TxManager,
		cedar:            cedarEng,
		validator:        validator,
		logger:           logger,
		navItems:         cloned,
		actionProbes:     probes,
	}, nil
}

// AddNavItems registers navigation items to be evaluated by Cedar during GetManifest.
func (s *ShellService) AddNavItems(items ...*shellv1.NavItem) {
	s.navMu.Lock()
	defer s.navMu.Unlock()
	for _, item := range items {
		if item != nil {
			s.navItems = append(s.navItems, proto.Clone(item).(*shellv1.NavItem))
		}
	}
}

// AddActionProbes registers additional Cedar actions to include in GetManifest GrantedPermissions when allowed.
func (s *ShellService) AddActionProbes(actions ...string) {
	s.navMu.Lock()
	defer s.navMu.Unlock()
	for _, act := range actions {
		if trimmed := strings.TrimSpace(act); trimmed != "" {
			s.actionProbes = append(s.actionProbes, trimmed)
		}
	}
}

// GetPublicConfig returns non-sensitive bootstrap metadata (including single-tenant mode)
// for unauthenticated clients such as the login screen.
func (s *ShellService) GetPublicConfig(_ context.Context, _ *shellv1.GetPublicConfigRequest) (*shellv1.GetPublicConfigResponse, error) {
	return &shellv1.GetPublicConfigResponse{
		AppName:       s.appName,
		ServerVersion: s.serverVersion,
		SingleTenant:  s.singleTenant,
	}, nil
}

// GetManifest returns the tenant context and Cedar-filtered navigation manifest.
func (s *ShellService) GetManifest(ctx context.Context, req *shellv1.GetManifestRequest) (*shellv1.GetManifestResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	if !p.Authenticated {
		return nil, errcontract.Unauthenticated("err.iam.unauthenticated")
	}

	tenantUID, entities := buildManifestTenantEntity(p)
	if err := iam.Authorize(ctx, s.cedar, "shell.manifest.read", tenantUID, entities); err != nil {
		return nil, err
	}

	tenantCtx, err := s.loadTenantContext(ctx, p)
	if err != nil {
		return nil, err
	}

	s.navMu.RLock()
	rawNav := make([]*shellv1.NavItem, len(s.navItems))
	copy(rawNav, s.navItems)
	probes := make([]string, len(s.actionProbes))
	copy(probes, s.actionProbes)
	s.navMu.RUnlock()

	grantedSet := make(map[string]struct{})
	filteredNav := s.filterNavItems(ctx, rawNav, tenantUID, entities, grantedSet)
	for _, act := range probes {
		if iam.Authorize(ctx, s.cedar, act, tenantUID, entities) == nil {
			grantedSet[act] = struct{}{}
		}
	}

	granted := make([]string, 0, len(grantedSet))
	for act := range grantedSet {
		granted = append(granted, act)
	}
	slices.Sort(granted)

	forceUpdate := false
	if s.minClientVersion != "" && req.GetClientVersion() != "" {
		forceUpdate = compareSemver(req.GetClientVersion(), s.minClientVersion) < 0
	}

	resp := &shellv1.GetManifestResponse{
		AppName:            s.appName,
		ServerVersion:      s.serverVersion,
		MinClientVersion:   s.minClientVersion,
		ForceUpdate:        forceUpdate,
		ActiveTenant:       tenantCtx,
		Navigation:         filteredNav,
		GrantedPermissions: granted,
		SingleTenant:       s.singleTenant,
	}
	resp.Etag = computeManifestETag(resp)
	return resp, nil
}

func (s *ShellService) loadTenantContext(ctx context.Context, p iam.Principal) (*shellv1.TenantContext, error) {
	if p.TenantID == uuid.Nil {
		return nil, nil
	}
	tc := &shellv1.TenantContext{
		TenantId: p.TenantID.String(),
	}
	if p.OrgUnitID != uuid.Nil {
		tc.OrgUnitId = p.OrgUnitID.String()
	}
	if s.txManager == nil || p.UserID == uuid.Nil {
		return tc, nil
	}

	traceID := obs.TraceIDFromContext(ctx)
	if !obs.IsSafeTraceID(traceID) {
		traceID = obs.ResolveTraceID("", "")
	}

	err := s.txManager.WithinTx(ctx, txmanager.TxContext{
		TenantID:      p.TenantID,
		UserID:        p.UserID,
		TraceID:       traceID,
		PrincipalType: p.PrincipalType,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		tenant, err := q.GetTenantByID(ctx, p.TenantID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.NotFound("err.tenant.not_found")
			}
			return err
		}
		if tenant.Status != "active" {
			return errcontract.PermissionDenied("err.iam.tenant_suspended")
		}
		tc.TenantSlug = tenant.Slug
		tc.TenantName = tenant.Name
		if len(tenant.ThemeTokens) > 0 {
			var tokens map[string]string
			if jsonErr := json.Unmarshal(tenant.ThemeTokens, &tokens); jsonErr == nil && len(tokens) > 0 {
				tc.ThemeTokens = tokens
			}
		}

		if p.OrgUnitID != uuid.Nil {
			ou, err := q.GetOrgUnitByID(ctx, p.OrgUnitID)
			if err != nil && !errors.Is(err, pgx.ErrNoRows) {
				return err
			}
			if err == nil {
				tc.OrgUnitCode = ou.Code
				tc.OrgUnitName = ou.Name
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return tc, nil
}

func (s *ShellService) filterNavItems(
	ctx context.Context,
	items []*shellv1.NavItem,
	resourceUID cedar.EntityUID,
	entities cedar.EntityGetter,
	granted map[string]struct{},
) []*shellv1.NavItem {
	var out []*shellv1.NavItem
	for _, item := range items {
		if item == nil {
			continue
		}
		actions := item.GetRequiredActions()
		if len(actions) == 0 {
			actions = []string{"shell.nav.view"}
		}

		allowed := true
		for _, act := range actions {
			if err := iam.Authorize(ctx, s.cedar, act, resourceUID, entities); err != nil {
				allowed = false
				break
			}
		}
		if !allowed {
			continue
		}
		for _, act := range actions {
			granted[act] = struct{}{}
		}

		cloned := proto.Clone(item).(*shellv1.NavItem)
		if len(item.GetChildren()) > 0 {
			cloned.Children = s.filterNavItems(ctx, item.GetChildren(), resourceUID, entities, granted)
		}
		out = append(out, cloned)
	}

	slices.SortStableFunc(out, func(a, b *shellv1.NavItem) int {
		if a.GetOrder() != b.GetOrder() {
			return int(a.GetOrder() - b.GetOrder())
		}
		return strings.Compare(a.GetId(), b.GetId())
	})
	return out
}

func buildManifestTenantEntity(p iam.Principal) (cedar.EntityUID, cedar.EntityGetter) {
	if p.TenantID != uuid.Nil {
		uid := cedar.NewEntityUID("Ygg::Tenant", cedar.String(p.TenantID.String()))
		return uid, cedar.EntityMap{uid: iam.NewTenantEntity(p.TenantID, "active")}
	}
	uid := cedar.NewEntityUID("Ygg::Tenant", cedar.String("global"))
	return uid, cedar.EntityMap{
		uid: cedar.Entity{
			UID:     uid,
			Parents: cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(cedar.RecordMap{
				"tenant_id": cedar.String("global"),
				"status":    cedar.String("active"),
			}),
			Tags: cedar.NewRecord(nil),
		},
	}
}

func computeManifestETag(resp *shellv1.GetManifestResponse) string {
	b, err := proto.MarshalOptions{Deterministic: true}.Marshal(resp)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

func compareSemver(a, b string) int {
	pa := parseSemverParts(a)
	pb := parseSemverParts(b)
	for i := range 3 {
		if pa[i] < pb[i] {
			return -1
		}
		if pa[i] > pb[i] {
			return 1
		}
	}
	return 0
}

func parseSemverParts(v string) [3]int {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if idx := strings.IndexAny(v, "-+"); idx >= 0 {
		v = v[:idx]
	}
	parts := strings.Split(v, ".")
	var out [3]int
	for i := 0; i < 3 && i < len(parts); i++ {
		n, err := strconv.Atoi(parts[i])
		if err == nil && n >= 0 {
			out[i] = n
		}
	}
	return out
}
