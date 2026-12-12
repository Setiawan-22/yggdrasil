package helpdesk

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Setiawan-22/yggdrasil/gen/go/helpdesk/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/admin"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/backup"
	"github.com/Setiawan-22/yggdrasil/kernel/bulkio"
	"github.com/Setiawan-22/yggdrasil/kernel/collab"
	"github.com/Setiawan-22/yggdrasil/kernel/config"
	"github.com/Setiawan-22/yggdrasil/kernel/customfield"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/modgrpc"
	"github.com/Setiawan-22/yggdrasil/kernel/notify"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/privacy"
	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/Setiawan-22/yggdrasil/kernel/refregistry"
	"github.com/Setiawan-22/yggdrasil/kernel/report"
	"github.com/Setiawan-22/yggdrasil/kernel/sequence"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/tenant"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/uischema"
	"github.com/Setiawan-22/yggdrasil/kernel/vault"
	"github.com/Setiawan-22/yggdrasil/kernel/webhook"
	"github.com/Setiawan-22/yggdrasil/kernel/workflow"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"
)

const (
	// LeaseKeyCoordinator identifies the singleton cluster lease held by the active leader node.
	LeaseKeyCoordinator = "helpdesk.coordinator"
	defaultLeaseTTL     = 9 * time.Second
)

// ServerRuntimeConfig configures a complete runnable Helpdesk + Kernel v0.2 server instance.
type ServerRuntimeConfig struct {
	DSN            string
	Pool           *pgxpool.Pool
	InstanceID     string
	ServerVersion  string
	JWTSecret      []byte
	VaultMasterKey []byte
	AllowedOrigins []string
	SMTPAddr       string
	SMTPFrom       string
	StorageDir     string
	UIFS           fs.FS
	SeedDemo       bool
	EnableLease    bool
	LeaseTTL       time.Duration
	ConfigCacheTTL time.Duration
	PolicyCacheTTL time.Duration
	TestJobsOnly   bool
	Now            func() time.Time
	Logger         *slog.Logger
}

// ServerRuntime bundles the constructed Yggdrasil App and its operational kernel services
// for both the cmd/server entrypoint and multi-instance HA cluster tests.
type ServerRuntime struct {
	App          *app.App
	Pool         *pgxpool.Pool
	TxManager    *txmanager.TxManager
	Cedar        *iam.CedarEngine
	Bus          *ha.Bus
	LeaseManager *ha.LeaseManager
	Hub          *realtime.Hub
	Config       *config.Service
	Vault        *vault.Service
	Notify       *notify.Service
	Workflow     *workflow.Engine
	Admin        *admin.Service
	Tenant       *tenant.Service
	Webhook      *webhook.Service
	CustomField  *customfield.Service
	BulkIO       *bulkio.Service
	Collab       *collab.Service
	Report       *report.Service
	Privacy      *privacy.Service
	Backup       *backup.Service
	ModGRPC      *modgrpc.Service
	Helpdesk     *Service
	Jobs         *jobs.Service
	Dispatcher   *outbox.Dispatcher

	instanceID    string
	ownsPool      bool
	storageDriver *storage.LocalDriver
	keyProvider   *vault.EnvKeyProvider
	isLeader      atomic.Bool
	leaderCancel  context.CancelFunc
	leaderDone    chan struct{}
	closeOnce     sync.Once
}

// IsLeader reports whether this runtime instance currently holds the cluster coordinator lease.
func (r *ServerRuntime) IsLeader() bool {
	return r != nil && r.isLeader.Load()
}

// StartLeaderLoop starts background leader election on core.cluster_leases when enabled.
func (r *ServerRuntime) StartLeaderLoop(ctx context.Context, ttl time.Duration) {
	if r == nil || r.LeaseManager == nil || r.leaderCancel != nil {
		return
	}
	if ttl <= 0 {
		ttl = defaultLeaseTTL
	}
	loopCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	r.leaderCancel = cancel
	r.leaderDone = done

	go func() {
		defer close(done)
		_ = r.LeaseManager.RunLeaderLoop(loopCtx, LeaseKeyCoordinator, ttl, func(leaderCtx context.Context, _ ha.Lease) {
			r.isLeader.Store(true)
			<-leaderCtx.Done()
			r.isLeader.Store(false)
		})
		r.isLeader.Store(false)
	}()
}

// Close releases background subscriptions, leader loop, vault keys, storage, and owned DB pools.
func (r *ServerRuntime) Close() {
	if r == nil {
		return
	}
	r.closeOnce.Do(func() {
		if r.leaderCancel != nil {
			r.leaderCancel()
			<-r.leaderDone
		}
		if r.Admin != nil {
			r.Admin.Close()
		}
		if r.Tenant != nil {
			r.Tenant.Close()
		}
		if r.Workflow != nil {
			r.Workflow.Close()
		}
		if r.Config != nil {
			r.Config.Close()
		}
		if r.storageDriver != nil {
			_ = r.storageDriver.Close()
		}
		if r.keyProvider != nil {
			r.keyProvider.Close()
		}
		if r.ownsPool && r.Pool != nil {
			r.Pool.Close()
		}
	})
}

// BuildServerRuntime initializes all Kernel v0.2 subsystems and the Helpdesk reference module.
func BuildServerRuntime(ctx context.Context, cfg ServerRuntimeConfig) (*ServerRuntime, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(os.Stdout, slog.LevelInfo)
	}
	if strings.TrimSpace(cfg.DSN) == "" {
		return nil, errors.New("helpdesk: DSN is required")
	}

	instanceID := strings.TrimSpace(cfg.InstanceID)
	if instanceID == "" {
		host, _ := os.Hostname()
		if host == "" {
			host = "node"
		}
		instanceID = fmt.Sprintf("%s-%s", host, uuid.NewString()[:8])
	}

	version := strings.TrimSpace(cfg.ServerVersion)
	if version == "" {
		version = "0.2.0"
	}

	pool := cfg.Pool
	ownsPool := false
	if pool == nil {
		var err error
		pool, err = pgxpool.New(ctx, cfg.DSN)
		if err != nil {
			return nil, fmt.Errorf("helpdesk: connect postgres: %w", err)
		}
		ownsPool = true
		if err := pool.Ping(ctx); err != nil {
			pool.Close()
			return nil, fmt.Errorf("helpdesk: ping postgres: %w", err)
		}
	}

	cleanupOnErr := func(rt *ServerRuntime) {
		if rt != nil {
			rt.Close()
		} else if ownsPool && pool != nil {
			pool.Close()
		}
	}

	tm, err := txmanager.New(pool, logger)
	if err != nil {
		cleanupOnErr(nil)
		return nil, fmt.Errorf("helpdesk: init txmanager: %w", err)
	}

	jwtSecret := slices.Clone(cfg.JWTSecret)
	if len(jwtSecret) == 0 {
		var buf [32]byte
		if _, err := rand.Read(buf[:]); err != nil {
			cleanupOnErr(nil)
			return nil, fmt.Errorf("helpdesk: generate jwt secret: %w", err)
		}
		jwtSecret = []byte(hex.EncodeToString(buf[:]))
		logger.Warn("YGG_JWT_SECRET not set; generated ephemeral dev signing bytes")
	}

	keyProvider, err := resolveVaultKeyProvider(cfg.VaultMasterKey, logger)
	if err != nil {
		cleanupOnErr(nil)
		return nil, fmt.Errorf("helpdesk: init vault key provider: %w", err)
	}

	storageDir := strings.TrimSpace(cfg.StorageDir)
	if storageDir == "" {
		storageDir = ".ygg-tmp/helpdesk-uploads"
	}
	storageDriver, err := storage.NewLocalDriver(storageDir)
	if err != nil {
		keyProvider.Close()
		cleanupOnErr(nil)
		return nil, fmt.Errorf("helpdesk: init storage driver: %w", err)
	}

	rt := &ServerRuntime{
		Pool:          pool,
		TxManager:     tm,
		instanceID:    instanceID,
		ownsPool:      ownsPool,
		storageDriver: storageDriver,
		keyProvider:   keyProvider,
	}

	bus, err := ha.NewBus(ha.BusConfig{
		TxManager:  tm,
		ListenDSN:  cfg.DSN,
		InstanceID: instanceID,
		Logger:     logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init HA bus: %w", err)
	}
	rt.Bus = bus

	leaseMgr, err := ha.NewLeaseManager(tm, instanceID, logger)
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init lease manager: %w", err)
	}
	rt.LeaseManager = leaseMgr

	cedarEng, err := NewCedarEngine()
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init cedar engine: %w", err)
	}
	rt.Cedar = cedarEng

	authCfg := &iam.AuthConfig{
		TxManager: tm,
		JWTSecret: jwtSecret,
		Logger:    logger,
		Now:       cfg.Now,
	}
	authSvc, err := iam.NewAuthService(iam.AuthServiceConfig{
		TxManager: tm,
		Cedar:     cedarEng,
		JWTSecret: jwtSecret,
		Logger:    logger,
		Now:       cfg.Now,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init auth service: %w", err)
	}

	hub := realtime.New(realtime.HubConfig{
		Bus:               bus,
		AuthConfig:        authCfg,
		HeartbeatInterval: 20 * time.Second,
		Logger:            logger,
	})
	rt.Hub = hub

	cfgSvc, err := config.New(config.ServiceConfig{
		TxManager: tm,
		Bus:       bus,
		CacheTTL:  cfg.ConfigCacheTTL,
		Logger:    logger,
		Now:       cfg.Now,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init config service: %w", err)
	}
	rt.Config = cfgSvc

	vaultSvc, err := vault.New(tm, keyProvider, logger)
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init vault service: %w", err)
	}
	rt.Vault = vaultSvc

	cfgRPC, err := config.NewRPCHandler(config.RPCHandlerConfig{
		Config: cfgSvc,
		Vault:  vaultSvc,
		Logger: logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init config RPC: %w", err)
	}

	smtpHost, smtpPort := splitSMTPAddr(cfg.SMTPAddr)
	smtpFrom := strings.TrimSpace(cfg.SMTPFrom)
	if smtpFrom == "" {
		smtpFrom = defaultRecipientAddr
	}
	emailDriver, err := notify.NewEmailNotifier(notify.EmailConfig{
		Host:   smtpHost,
		Port:   smtpPort,
		From:   smtpFrom,
		Logger: logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init email notifier: %w", err)
	}

	jobFetchCooldown := 50 * time.Millisecond
	jobFetchPoll := 250 * time.Millisecond
	if cfg.TestJobsOnly {
		jobFetchCooldown = 20 * time.Millisecond
		jobFetchPoll = 50 * time.Millisecond
	}
	jobSvc, err := jobs.New(jobs.Config{
		Pool:   pool,
		Schema: "core",
		Queues: map[string]river.QueueConfig{
			river.QueueDefault:    {MaxWorkers: 4},
			QueueHelpdesk:         {MaxWorkers: 4},
			notify.DefaultQueue:   {MaxWorkers: 4},
			workflow.DefaultQueue: {MaxWorkers: 4},
		},
		Logger:            logger,
		FetchCooldown:     jobFetchCooldown,
		FetchPollInterval: jobFetchPoll,
		TestOnly:          cfg.TestJobsOnly,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init jobs service: %w", err)
	}
	rt.Jobs = jobSvc

	smtpAddr := net.JoinHostPort(smtpHost, strconv.Itoa(smtpPort))
	if err := jobs.RegisterWorker(jobSvc, NewTicketCreatedNotifyWorker(NotifierConfig{
		SMTPAddr: smtpAddr,
		FromAddr: smtpFrom,
		Logger:   logger,
	})); err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: register legacy ticket worker: %w", err)
	}

	notifySvc, err := notify.New(notify.ServiceConfig{
		TxManager: tm,
		Jobs:      jobSvc,
		Hub:       hub,
		Email:     emailDriver,
		Logger:    logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init notify service: %w", err)
	}
	rt.Notify = notifySvc

	notifyRPC, err := notify.NewRPCHandler(notify.RPCHandlerConfig{
		Service: notifySvc,
		Logger:  logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init notify RPC: %w", err)
	}

	wfReg := workflow.NewRegistry()
	if err := wfReg.Register(NewTicketWorkflowDefinition(tm, notifySvc, logger)); err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: register ticket workflow: %w", err)
	}
	wfEngine, err := workflow.NewEngine(workflow.EngineConfig{
		TxManager:      tm,
		Registry:       wfReg,
		Jobs:           jobSvc,
		JobHandler:     NewWorkflowEventHandler(tm, notifySvc, logger),
		Hub:            hub,
		Bus:            bus,
		PolicyCacheTTL: cfg.PolicyCacheTTL,
		Now:            cfg.Now,
		Logger:         logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init workflow engine: %w", err)
	}
	rt.Workflow = wfEngine

	wfRPC, err := workflow.NewRPCHandler(workflow.RPCHandlerConfig{
		Engine: wfEngine,
		Logger: logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init workflow RPC: %w", err)
	}

	adminSvc, err := admin.NewService(admin.Config{
		TxManager:    tm,
		Cedar:        cedarEng,
		Bus:          bus,
		BasePolicies: DefaultHelpdeskPolicies(),
		Logger:       logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init admin service: %w", err)
	}
	rt.Admin = adminSvc

	adminRPC, err := admin.NewRPCHandler(admin.RPCHandlerConfig{
		Service: adminSvc,
		Logger:  logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init admin RPC: %w", err)
	}

	dispatcher, err := outbox.NewDispatcher(outbox.DispatcherConfig{
		TxManager:    tm,
		ListenDSN:    cfg.DSN,
		TopicPrefix:  "helpdesk.",
		PollInterval: 2 * time.Second,
		Logger:       logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init outbox dispatcher: %w", err)
	}
	if err := RegisterOutboxHandlers(dispatcher, logger); err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: register outbox handlers: %w", err)
	}
	rt.Dispatcher = dispatcher

	if cfg.SeedDemo {
		if err := SeedDemoData(ctx, tm, logger); err != nil {
			cleanupOnErr(rt)
			return nil, fmt.Errorf("helpdesk: seed demo data: %w", err)
		}
	}

	fileSvc, err := storage.NewFileService(tm, storageDriver, logger)
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init file service: %w", err)
	}

	tenantSvc, err := tenant.NewService(tenant.ServiceConfig{
		TxManager: tm,
		Jobs:      jobSvc,
		Storage:   fileSvc,
		HABus:     bus,
		Cedar:     cedarEng,
		Logger:    logger,
		Now:       cfg.Now,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init tenant service: %w", err)
	}
	if err := tenantSvc.RegisterWorkers(jobSvc); err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: register tenant workers: %w", err)
	}
	rt.Tenant = tenantSvc
	authCfg.TenantStatusChecker = tenantSvc.CheckStatus

	iamSvc, err := iam.NewIAMService(iam.IAMServiceConfig{
		TxManager: tm,
		Cedar:     cedarEng,
		Logger:    logger,
		Now:       cfg.Now,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init iam service: %w", err)
	}

	tenantRPC, err := tenant.NewRPCHandler(tenant.RPCHandlerConfig{
		Service: tenantSvc,
		Logger:  logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init tenant RPC: %w", err)
	}

	webhookSvc, err := webhook.NewService(webhook.ServiceConfig{
		TxManager:     tm,
		Vault:         vaultSvc,
		Jobs:          jobSvc,
		TenantService: tenantSvc,
		Cedar:         cedarEng,
		Logger:        logger,
		Now:           cfg.Now,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init webhook service: %w", err)
	}
	if err := webhookSvc.RegisterWorkers(jobSvc); err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: register webhook workers: %w", err)
	}
	rt.Webhook = webhookSvc

	webhookRPC, err := webhook.NewRPCHandler(webhook.RPCHandlerConfig{
		Service: webhookSvc,
		Logger:  logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init webhook RPC: %w", err)
	}

	customFieldSvc, err := customfield.NewService(customfield.ServiceConfig{
		TxManager: tm,
		Cedar:     cedarEng,
		Logger:    logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init customfield service: %w", err)
	}
	rt.CustomField = customFieldSvc

	customFieldRPC, err := customfield.NewRPCHandler(customfield.RPCHandlerConfig{
		Service: customFieldSvc,
		Logger:  logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init customfield RPC: %w", err)
	}

	bulkioSvc, err := bulkio.NewService(bulkio.ServiceConfig{
		TxManager: tm,
		Storage:   fileSvc,
		Jobs:      jobSvc,
		Notify:    notifySvc,
		Cedar:     cedarEng,
		Logger:    logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init bulkio service: %w", err)
	}
	if err := bulkioSvc.RegisterWorkers(jobSvc); err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: register bulkio workers: %w", err)
	}
	bulkioSvc.RegisterEntity("helpdesk.ticket", bulkio.EntityRegistration{
		ExportRows: func(ctx context.Context, tx pgx.Tx, _ txmanager.TxContext, _ string) ([]string, []map[string]string, error) {
			rows, qErr := tx.Query(ctx, `
				SELECT ticket_no, title, status, priority::text, COALESCE(currency_code, ''), COALESCE(estimated_cost_minor::text, ''), created_at::text
				FROM helpdesk.tickets
				WHERE deleted_at IS NULL
				ORDER BY created_at DESC
				LIMIT 5000`)
			if qErr != nil {
				return nil, nil, qErr
			}
			defer rows.Close()
			headers := []string{"ticket_no", "title", "status", "priority", "currency_code", "estimated_cost_minor", "created_at"}
			var out []map[string]string
			for rows.Next() {
				var ticketNo, title, status, priority, currency, costMinor, createdAt string
				if err := rows.Scan(&ticketNo, &title, &status, &priority, &currency, &costMinor, &createdAt); err != nil {
					return nil, nil, err
				}
				out = append(out, map[string]string{
					"ticket_no":            ticketNo,
					"title":                title,
					"status":               status,
					"priority":             priority,
					"currency_code":        currency,
					"estimated_cost_minor": costMinor,
					"created_at":           createdAt,
				})
			}
			return headers, out, rows.Err()
		},
	})
	rt.BulkIO = bulkioSvc

	bulkioRPC, err := bulkio.NewRPCHandler(bulkio.RPCHandlerConfig{
		Service: bulkioSvc,
		Logger:  logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init bulkio RPC: %w", err)
	}

	collabSvc, err := collab.NewService(collab.ServiceConfig{
		TxManager: tm,
		Hub:       hub,
		Cedar:     cedarEng,
		Logger:    logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init collab service: %w", err)
	}
	rt.Collab = collabSvc

	var helpdeskSvc *Service
	collabRPC, err := collab.NewRPCHandler(collab.RPCHandlerConfig{
		Service: collabSvc,
		EntityAuthorizer: func(ctx context.Context, _ iam.Principal, entityType string, entityID uuid.UUID, _ string) error {
			if entityType == "helpdesk.ticket" && helpdeskSvc != nil {
				_, err := helpdeskSvc.GetTicket(ctx, &helpdeskv1.GetTicketRequest{Id: entityID.String()})
				return err
			}
			return nil
		},
		Logger: logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init collab RPC: %w", err)
	}

	reportSvc, err := report.NewService(report.ServiceConfig{
		TxManager: tm,
		Storage:   fileSvc,
		Jobs:      jobSvc,
		Notify:    notifySvc,
		Cedar:     cedarEng,
		Logger:    logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init report service: %w", err)
	}
	if err := reportSvc.RegisterWorkers(jobSvc); err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: register report workers: %w", err)
	}
	rt.Report = reportSvc

	reportRPC, err := report.NewRPCHandler(report.RPCHandlerConfig{
		Service: reportSvc,
		Logger:  logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init report RPC: %w", err)
	}

	privacySvc, err := privacy.NewService(privacy.ServiceConfig{
		TxManager:   tm,
		KeyProvider: keyProvider,
		Jobs:        jobSvc,
		Cedar:       cedarEng,
		Logger:      logger,
		Now:         cfg.Now,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init privacy service: %w", err)
	}
	if err := privacySvc.RegisterWorkers(jobSvc); err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: register privacy workers: %w", err)
	}
	rt.Privacy = privacySvc

	privacyRPC, err := privacy.NewRPCHandler(privacy.RPCHandlerConfig{
		Service: privacySvc,
		Logger:  logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init privacy RPC: %w", err)
	}

	backupSvc, err := backup.NewService(backup.ServiceConfig{
		TxManager: tm,
		Storage:   storageDriver,
		Jobs:      jobSvc,
		Cedar:     cedarEng,
		DSN:       cfg.DSN,
		Logger:    logger,
		Now:       cfg.Now,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init backup service: %w", err)
	}
	if err := backupSvc.RegisterWorkers(jobSvc); err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: register backup workers: %w", err)
	}
	rt.Backup = backupSvc

	backupRPC, err := backup.NewRPCHandler(backup.RPCHandlerConfig{
		Service: backupSvc,
		Logger:  logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init backup RPC: %w", err)
	}

	modgrpcSvc, err := modgrpc.NewService(modgrpc.ServiceConfig{
		TxManager:   tm,
		KeyProvider: keyProvider,
		Cedar:       cedarEng,
		Logger:      logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init modgrpc service: %w", err)
	}
	rt.ModGRPC = modgrpcSvc

	modgrpcRPC, err := modgrpc.NewRPCHandler(modgrpc.RPCHandlerConfig{
		Service: modgrpcSvc,
		Logger:  logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init modgrpc RPC: %w", err)
	}
	seqSvc, err := sequence.New(tm)
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init sequence service: %w", err)
	}
	refSvc, err := refregistry.New(tm)
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init reference registry: %w", err)
	}

	helpdeskSvc, err = NewService(ServiceConfig{
		TxManager:   tm,
		Cedar:       cedarEng,
		Sequence:    seqSvc,
		RefRegistry: refSvc,
		FileService: fileSvc,
		Jobs:        jobSvc,
		Workflow:    wfEngine,
		Notify:      notifySvc,
		Hub:         hub,
		Logger:      logger,
		Now:         cfg.Now,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init helpdesk service: %w", err)
	}
	rt.Helpdesk = helpdeskSvc

	schemas := uischema.NewRegistry()
	helpdeskMod, err := NewModule(helpdeskSvc, schemas)
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init helpdesk module: %w", err)
	}

	navItems := append(slices.Clone(DefaultNavItems()), admin.DefaultAdminNavItems()...)
	actionProbes := append(slices.Clone(ActionProbes()), admin.DefaultAdminActionProbes()...)

	application, err := app.New(app.Config{
		AppName:        "Yggdrasil Helpdesk",
		ServerVersion:  version,
		AllowedOrigins: cfg.AllowedOrigins,
		TxManager:      tm,
		Cedar:          cedarEng,
		AuthConfig:     authCfg,
		AuthService:    authSvc,
		NavItems:       navItems,
		ActionProbes:   actionProbes,
		SchemaRegistry: schemas,
		UIFS:           cfg.UIFS,
		Logger:         logger,
	})
	if err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: init app: %w", err)
	}
	if err := application.Register(
		bus,
		hub,
		dispatcher,
		jobSvc,
		cfgRPC,
		notifyRPC,
		wfRPC,
		adminRPC,
		iamSvc,
		tenantRPC,
		webhookRPC,
		customFieldRPC,
		bulkioRPC,
		collabRPC,
		reportRPC,
		privacyRPC,
		backupRPC,
		modgrpcRPC,
		helpdeskMod,
	); err != nil {
		cleanupOnErr(rt)
		return nil, fmt.Errorf("helpdesk: register modules: %w", err)
	}
	rt.App = application

	return rt, nil
}

func resolveVaultKeyProvider(explicit []byte, logger *slog.Logger) (*vault.EnvKeyProvider, error) {
	if len(explicit) == 32 {
		return vault.NewEnvKeyProvider(1, map[int32][]byte{1: explicit})
	}
	if strings.TrimSpace(os.Getenv(vault.EnvMasterKey)) != "" {
		return vault.NewEnvKeyProviderFromEnv()
	}
	var devKey [32]byte
	if _, err := rand.Read(devKey[:]); err != nil {
		return nil, err
	}
	logger.Warn("YGG_VAULT_MASTER_KEY not set; generated ephemeral dev vault key")
	return vault.NewEnvKeyProvider(1, map[int32][]byte{1: devKey[:]})
}

func splitSMTPAddr(raw string) (string, int) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "127.0.0.1", 1025
	}
	host, portStr, err := net.SplitHostPort(trimmed)
	if err != nil {
		return trimmed, 1025
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port <= 0 {
		port = 1025
	}
	if strings.TrimSpace(host) == "" {
		host = "127.0.0.1"
	}
	return host, port
}
