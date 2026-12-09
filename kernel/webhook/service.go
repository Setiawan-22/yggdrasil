package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"strings"
	"sync"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	webhookv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/webhook/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/resiliency"
	"github.com/Setiawan-22/yggdrasil/kernel/tenant"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/vault"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// JobKindDeliverWebhook is the River job kind for executing webhook HTTP deliveries.
	JobKindDeliverWebhook = "core.webhook.deliver"

	// Delivery statuses stored in core.webhook_deliveries.status.
	StatusPending    = "pending"
	StatusDelivered  = "delivered"
	StatusRetrying   = "retrying"
	StatusDeadLetter = "dead_letter"

	defaultTimeoutMs        = int32(5000)
	minTimeoutMs            = int32(500)
	maxTimeoutMs            = int32(30000)
	defaultMaxRetries       = int32(5)
	defaultListLimit        = int32(50)
	defaultFailureThreshold = 5
	defaultBreakerReset     = 30 * time.Second
	defaultBaseRetryBackoff = 5 * time.Second
	defaultMaxRetryBackoff  = 15 * time.Minute
	maxStoredDeliveryErrLen = 512
	defaultMaxResponseRead  = 4096
)

// systemActorID is used for background outbox/River dispatch transactions that have
// no user session principal (TxManager requires a non-nil UserID).
var systemActorID = uuid.MustParse("00000000-0000-0000-0000-000000000001")

// ServiceConfig configures outbound webhook management and delivery execution.
type ServiceConfig struct {
	TxManager           *txmanager.TxManager
	Vault               *vault.Service
	Jobs                *jobs.Service
	TenantService       *tenant.Service
	Cedar               *iam.CedarEngine
	HTTPClient          *http.Client
	AllowPrivateTargets bool
	FailureThreshold    int
	BreakerResetTimeout time.Duration
	BaseRetryBackoff    time.Duration
	MaxRetryBackoff     time.Duration
	JobQueue            string
	Logger              *slog.Logger
	Now                 func() time.Time
}

// Service manages outbound webhook endpoints, outbox fan-out, HMAC-signed HTTP
// delivery workers, circuit breakers, exponential backoff, and DLQ replay.
type Service struct {
	txManager           *txmanager.TxManager
	vault               *vault.Service
	jobs                *jobs.Service
	tenantService       *tenant.Service
	cedar               *iam.CedarEngine
	httpClient          *http.Client
	allowPrivateTargets bool
	failureThreshold    int
	breakerResetTimeout time.Duration
	baseRetryBackoff    time.Duration
	maxRetryBackoff     time.Duration
	jobQueue            string
	logger              *slog.Logger
	nowFn               func() time.Time

	breakersMu sync.Mutex
	breakers   map[uuid.UUID]*resiliency.CircuitBreaker
}

// NewService validates cfg and initializes the webhook Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("webhook: txmanager is required")
	}
	if cfg.Vault == nil {
		return nil, errors.New("webhook: vault service is required")
	}

	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("webhook: initialize default cedar engine: %w", err)
		}
	}

	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = SafeHTTPClient(time.Duration(defaultTimeoutMs)*time.Millisecond, cfg.AllowPrivateTargets)
	}

	failureThreshold := cfg.FailureThreshold
	if failureThreshold <= 0 {
		failureThreshold = defaultFailureThreshold
	}
	breakerReset := cfg.BreakerResetTimeout
	if breakerReset <= 0 {
		breakerReset = defaultBreakerReset
	}
	baseBackoff := cfg.BaseRetryBackoff
	if baseBackoff <= 0 {
		baseBackoff = defaultBaseRetryBackoff
	}
	maxBackoff := cfg.MaxRetryBackoff
	if maxBackoff <= 0 {
		maxBackoff = defaultMaxRetryBackoff
	}
	if maxBackoff < baseBackoff {
		maxBackoff = baseBackoff
	}

	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	return &Service{
		txManager:           cfg.TxManager,
		vault:               cfg.Vault,
		jobs:                cfg.Jobs,
		tenantService:       cfg.TenantService,
		cedar:               cedarEng,
		httpClient:          httpClient,
		allowPrivateTargets: cfg.AllowPrivateTargets,
		failureThreshold:    failureThreshold,
		breakerResetTimeout: breakerReset,
		baseRetryBackoff:    baseBackoff,
		maxRetryBackoff:     maxBackoff,
		jobQueue:            strings.TrimSpace(cfg.JobQueue),
		logger:              logger,
		nowFn:               nowFn,
		breakers:            make(map[uuid.UUID]*resiliency.CircuitBreaker),
	}, nil
}

// UpsertEndpointInput holds parameters for creating or updating a webhook endpoint.
type UpsertEndpointInput struct {
	ID              uuid.UUID
	Name            string
	TargetURL       string
	EventTopics     []string
	IsActive        bool
	TimeoutMs       int32
	MaxRetries      int32
	ExpectedVersion int64
	RotateSecret    bool
}

// UpsertEndpoint creates or updates a tenant-scoped webhook endpoint and stores
// its HMAC signing secret in kernel/vault. The plaintext secret is returned only
// when created or rotated.
func (s *Service) UpsertEndpoint(ctx context.Context, tc txmanager.TxContext, in UpsertEndpointInput) (db.CoreWebhookEndpoint, string, error) {
	if s == nil || s.txManager == nil || s.vault == nil {
		return db.CoreWebhookEndpoint{}, "", errors.New("webhook: service is not initialized")
	}

	name := strings.TrimSpace(in.Name)
	if name == "" {
		return db.CoreWebhookEndpoint{}, "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "name", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	if err := ValidateTargetURL(in.TargetURL, s.allowPrivateTargets); err != nil {
		return db.CoreWebhookEndpoint{}, "", err
	}
	topics := normalizeTopics(in.EventTopics)
	if len(topics) == 0 {
		return db.CoreWebhookEndpoint{}, "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "event_topics", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}

	timeoutMs := in.TimeoutMs
	if timeoutMs == 0 {
		timeoutMs = defaultTimeoutMs
	}
	if timeoutMs < minTimeoutMs || timeoutMs > maxTimeoutMs {
		return db.CoreWebhookEndpoint{}, "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "timeout_ms", Code: "OUT_OF_RANGE", I18NKey: "err.validation.failed",
		})
	}
	if in.MaxRetries < 0 || in.MaxRetries > 15 {
		return db.CoreWebhookEndpoint{}, "", errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "max_retries", Code: "OUT_OF_RANGE", I18NKey: "err.validation.failed",
		})
	}

	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	targetURL := strings.TrimSpace(in.TargetURL)

	// Create path.
	if in.ID == uuid.Nil {
		epID, err := uuid.NewV7()
		if err != nil {
			return db.CoreWebhookEndpoint{}, "", fmt.Errorf("webhook: generate endpoint uuidv7: %w", err)
		}
		plainSecret, err := GenerateSigningSecret()
		if err != nil {
			return db.CoreWebhookEndpoint{}, "", err
		}
		secretMeta, err := s.vault.Put(ctx, tc, vault.PutRequest{
			SecretKey:   vaultSecretKey(epID),
			Description: "Outbound webhook HMAC signing secret",
			Plaintext:   []byte(plainSecret),
		})
		if err != nil {
			return db.CoreWebhookEndpoint{}, "", err
		}

		var created db.CoreWebhookEndpoint
		if err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			var qErr error
			created, qErr = db.New(tx).CreateWebhookEndpoint(ctx, db.CreateWebhookEndpointParams{
				ID:              epID,
				TenantID:        tc.TenantID,
				Name:            name,
				TargetUrl:       targetURL,
				EventTopics:     topics,
				SigningSecretID: secretMeta.ID,
				IsActive:        in.IsActive,
				TimeoutMs:       timeoutMs,
				MaxRetries:      in.MaxRetries,
				CreatedBy:       actor,
				UpdatedBy:       actor,
			})
			return qErr
		}); err != nil {
			// Best-effort cleanup of orphaned vault secret if endpoint creation fails.
			_ = s.vault.Delete(ctx, tc, vaultSecretKey(epID))
			return db.CoreWebhookEndpoint{}, "", err
		}

		s.logger.InfoContext(obs.WithTenantID(obs.WithTraceID(ctx, tc.TraceID), tc.TenantID.String()),
			"webhook endpoint created",
			"endpoint_id", created.ID.String(),
			"name", created.Name,
		)
		return created, plainSecret, nil
	}

	// Update path: verify endpoint existence and expected version before mutating Vault.
	var expectedVer int64
	if err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		existing, qErr := db.New(tx).GetWebhookEndpointByID(ctx, in.ID)
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.webhook.endpoint_not_found")
			}
			return qErr
		}
		expectedVer = in.ExpectedVersion
		if expectedVer == 0 {
			expectedVer = existing.Version
		}
		if expectedVer != existing.Version {
			return errcontract.VersionConflict("err.version_conflict")
		}
		return nil
	}); err != nil {
		return db.CoreWebhookEndpoint{}, "", err
	}

	var rotatedPlaintext string
	if in.RotateSecret {
		newSecret, err := GenerateSigningSecret()
		if err != nil {
			return db.CoreWebhookEndpoint{}, "", err
		}
		if _, err := s.vault.Put(ctx, tc, vault.PutRequest{
			SecretKey:   vaultSecretKey(in.ID),
			Description: "Outbound webhook HMAC signing secret",
			Plaintext:   []byte(newSecret),
		}); err != nil {
			return db.CoreWebhookEndpoint{}, "", err
		}
		rotatedPlaintext = newSecret
	}

	var updated db.CoreWebhookEndpoint
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		row, uErr := db.New(tx).UpdateWebhookEndpoint(ctx, db.UpdateWebhookEndpointParams{
			ID:          in.ID,
			Version:     expectedVer,
			Name:        name,
			TargetUrl:   targetURL,
			EventTopics: topics,
			IsActive:    in.IsActive,
			TimeoutMs:   timeoutMs,
			MaxRetries:  in.MaxRetries,
			UpdatedBy:   actor,
		})
		if uErr != nil {
			if errors.Is(uErr, pgx.ErrNoRows) {
				return errcontract.VersionConflict("err.version_conflict")
			}
			return uErr
		}
		updated = row
		return nil
	})
	if err != nil {
		return db.CoreWebhookEndpoint{}, "", err
	}

	s.logger.InfoContext(obs.WithTenantID(obs.WithTraceID(ctx, tc.TraceID), tc.TenantID.String()),
		"webhook endpoint updated",
		"endpoint_id", updated.ID.String(),
		"rotated_secret", in.RotateSecret,
	)
	return updated, rotatedPlaintext, nil
}

// ListEndpoints returns active and inactive non-deleted webhook endpoints for tc.TenantID.
func (s *Service) ListEndpoints(ctx context.Context, tc txmanager.TxContext) ([]db.CoreWebhookEndpoint, error) {
	if s == nil || s.txManager == nil {
		return nil, errors.New("webhook: service is not initialized")
	}
	var rows []db.CoreWebhookEndpoint
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListWebhookEndpoints(ctx)
		return qErr
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// DeleteEndpoint soft-deletes a webhook endpoint inside tc.TenantID.
func (s *Service) DeleteEndpoint(ctx context.Context, tc txmanager.TxContext, endpointID uuid.UUID) error {
	if s == nil || s.txManager == nil {
		return errors.New("webhook: service is not initialized")
	}
	if endpointID == uuid.Nil {
		return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "id", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	return s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, qErr := db.New(tx).SoftDeleteWebhookEndpoint(ctx, db.SoftDeleteWebhookEndpointParams{
			ID:        endpointID,
			UpdatedBy: actor,
		})
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.webhook.endpoint_not_found")
			}
			return qErr
		}
		return nil
	})
}

// ListDeliveries lists recent webhook deliveries within tc.TenantID filtered optionally
// by endpointID and status.
func (s *Service) ListDeliveries(ctx context.Context, tc txmanager.TxContext, endpointID uuid.UUID, status string, limit int32) ([]db.CoreWebhookDelivery, error) {
	if s == nil || s.txManager == nil {
		return nil, errors.New("webhook: service is not initialized")
	}
	if limit <= 0 || limit > 200 {
		limit = defaultListLimit
	}
	var epNull uuid.NullUUID
	if endpointID != uuid.Nil {
		epNull = uuid.NullUUID{UUID: endpointID, Valid: true}
	}
	var statusNull pgtype.Text
	if sTrim := strings.TrimSpace(status); sTrim != "" {
		statusNull = pgtype.Text{String: sTrim, Valid: true}
	}

	var rows []db.CoreWebhookDelivery
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListWebhookDeliveries(ctx, db.ListWebhookDeliveriesParams{
			Limit:      limit,
			EndpointID: epNull,
			Status:     statusNull,
		})
		return qErr
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// ReplayDelivery resets a delivery back to pending, clears any open circuit breaker
// on its endpoint, and enqueues a new River delivery job in one transaction.
func (s *Service) ReplayDelivery(ctx context.Context, tc txmanager.TxContext, deliveryID uuid.UUID) (db.CoreWebhookDelivery, error) {
	if s == nil || s.txManager == nil {
		return db.CoreWebhookDelivery{}, errors.New("webhook: service is not initialized")
	}
	if s.jobs == nil {
		return db.CoreWebhookDelivery{}, errcontract.ServiceUnavailable("err.webhook.jobs_unavailable")
	}
	if deliveryID == uuid.Nil {
		return db.CoreWebhookDelivery{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "delivery_id", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}

	var updated db.CoreWebhookDelivery
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		row, qErr := q.ResetWebhookDeliveryForReplay(ctx, deliveryID)
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.webhook.delivery_not_found")
			}
			return qErr
		}
		if _, jErr := s.jobs.EnqueueTx(ctx, tx, DeliverWebhookJobArgs{
			TenantID:   row.TenantID.String(),
			DeliveryID: row.ID.String(),
			EndpointID: row.EndpointID.String(),
			TraceID:    tc.TraceID,
		}, s.insertOpts(time.Time{})); jErr != nil {
			return jErr
		}
		updated = row
		return nil
	})
	if err != nil {
		return db.CoreWebhookDelivery{}, err
	}

	s.ResetEndpointCircuitBreaker(updated.EndpointID)
	s.logger.InfoContext(obs.WithTenantID(obs.WithTraceID(ctx, tc.TraceID), tc.TenantID.String()),
		"webhook delivery replayed",
		"delivery_id", updated.ID.String(),
		"endpoint_id", updated.EndpointID.String(),
	)
	return updated, nil
}

// RegisterOutboxHandler subscribes HandleOutboxEvent to disp for each explicit topic.
// outbox.Dispatcher matches handlers by exact topic string, while webhook endpoints
// evaluate wildcard patterns (such as "ticket.*" or "*") against the emitted topic.
func (s *Service) RegisterOutboxHandler(disp *outbox.Dispatcher, topics ...string) {
	if s == nil || disp == nil {
		return
	}
	for _, topic := range topics {
		disp.Subscribe(topic, s.HandleOutboxEvent)
	}
}

// HandleOutboxEvent fans out an outbox event to every matching active webhook
// endpoint of evt.TenantID, inserting core.webhook_deliveries and enqueueing
// River delivery jobs in one atomic transaction.
func (s *Service) HandleOutboxEvent(ctx context.Context, evt db.CoreOutboxEvent) error {
	if s == nil || s.txManager == nil {
		return errors.New("webhook: service is not initialized")
	}
	if s.jobs == nil {
		return errcontract.ServiceUnavailable("err.webhook.jobs_unavailable")
	}
	if evt.TenantID == uuid.Nil {
		return nil
	}

	traceID := obs.ResolveTraceID(evt.TraceID.String, obs.TraceIDFromContext(ctx))
	tc := txmanager.TxContext{
		TenantID:      evt.TenantID,
		UserID:        systemActorID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalSystem,
	}

	payloadJSON := normalizePayloadJSON(evt.Payload)
	now := s.nowFn()

	return s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		endpoints, qErr := q.ListActiveWebhookEndpoints(ctx)
		if qErr != nil {
			return qErr
		}

		for _, ep := range endpoints {
			if !MatchTopic(ep.EventTopics, evt.Topic) {
				continue
			}

			dID, err := uuid.NewV7()
			if err != nil {
				return fmt.Errorf("webhook: generate delivery uuidv7: %w", err)
			}

			delivery, dErr := q.CreateWebhookDelivery(ctx, db.CreateWebhookDeliveryParams{
				ID:             dID,
				TenantID:       evt.TenantID,
				EndpointID:     ep.ID,
				EventTopic:     evt.Topic,
				IdempotencyKey: evt.IdempotencyKey,
				PayloadJson:    payloadJSON,
				Status:         StatusPending,
				NextAttemptAt:  pgtype.Timestamptz{Time: now, Valid: true},
				TraceID:        pgtype.Text{String: traceID, Valid: true},
			})
			if dErr != nil {
				return dErr
			}

			if s.tenantService != nil {
				if uErr := s.tenantService.RecordUsageTx(ctx, tx, evt.TenantID, tenant.MetricWebhookDeliveries, 1); uErr != nil {
					var ce *errcontract.Error
					if errors.As(uErr, &ce) && ce.Code == "QUOTA_EXCEEDED" {
						_, _ = q.MarkWebhookDeliveryDeadLetter(ctx, db.MarkWebhookDeliveryDeadLetterParams{
							ID:             delivery.ID,
							AttemptCount:   0,
							LastHttpStatus: pgtype.Int4{},
							LastError:      pgtype.Text{String: "quota exceeded: webhook_deliveries", Valid: true},
						})
						continue
					}
					return uErr
				}
			}

			if _, jErr := s.jobs.EnqueueTx(ctx, tx, DeliverWebhookJobArgs{
				TenantID:   evt.TenantID.String(),
				DeliveryID: delivery.ID.String(),
				EndpointID: ep.ID.String(),
				TraceID:    traceID,
			}, s.insertOpts(time.Time{})); jErr != nil {
				return jErr
			}
		}

		return nil
	})
}

// DeliverWebhookJobArgs holds River arguments for delivering a single webhook attempt.
type DeliverWebhookJobArgs struct {
	TenantID   string `json:"tenant_id"`
	DeliveryID string `json:"delivery_id"`
	EndpointID string `json:"endpoint_id"`
	TraceID    string `json:"trace_id"`
}

// Kind implements river.JobArgs.
func (DeliverWebhookJobArgs) Kind() string {
	return JobKindDeliverWebhook
}

// RegisterWorkers registers the outbound webhook River worker before jobsSvc.Start.
func (s *Service) RegisterWorkers(jobsSvc *jobs.Service) error {
	if s == nil {
		return errors.New("webhook: service is required")
	}
	if jobsSvc == nil {
		return errors.New("webhook: jobs service is required")
	}
	return jobs.RegisterWorker(jobsSvc, &deliverWebhookWorker{svc: s})
}

type deliverWebhookWorker struct {
	river.WorkerDefaults[DeliverWebhookJobArgs]
	svc *Service
}

func (w *deliverWebhookWorker) Work(ctx context.Context, job *river.Job[DeliverWebhookJobArgs]) error {
	tenantID, err := uuid.Parse(strings.TrimSpace(job.Args.TenantID))
	if err != nil || tenantID == uuid.Nil {
		return fmt.Errorf("webhook: invalid tenant_id %q", job.Args.TenantID)
	}
	deliveryID, err := uuid.Parse(strings.TrimSpace(job.Args.DeliveryID))
	if err != nil || deliveryID == uuid.Nil {
		return fmt.Errorf("webhook: invalid delivery_id %q", job.Args.DeliveryID)
	}

	traceID := obs.ResolveTraceID(job.Args.TraceID, "")
	tc := txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        systemActorID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalSystem,
	}

	var (
		delivery db.CoreWebhookDelivery
		endpoint db.CoreWebhookEndpoint
	)
	if err := w.svc.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		var qErr error
		delivery, qErr = q.GetWebhookDeliveryByID(ctx, deliveryID)
		if qErr != nil {
			return qErr
		}
		endpoint, qErr = q.GetWebhookEndpointByID(ctx, delivery.EndpointID)
		return qErr
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}

	if delivery.Status == StatusDelivered {
		return nil
	}
	if !endpoint.IsActive {
		return nil
	}

	secVal, err := w.svc.vault.Get(ctx, tc, vaultSecretKey(endpoint.ID))
	if err != nil {
		return err
	}
	defer clear(secVal.Plaintext)

	timeout := time.Duration(endpoint.TimeoutMs) * time.Millisecond
	if timeout <= 0 {
		timeout = time.Duration(defaultTimeoutMs) * time.Millisecond
	}

	now := w.svc.nowFn().UTC()
	ts := now.Unix()
	sigHeader := SignPayload(secVal.Plaintext, ts, delivery.PayloadJson)

	var lastHTTPStatus int32
	breaker := w.svc.getOrCreateBreaker(endpoint.ID)
	sendErr := breaker.Execute(ctx, func(bCtx context.Context) error {
		reqCtx, cancel := context.WithTimeout(bCtx, timeout)
		defer cancel()

		req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint.TargetUrl, bytes.NewReader(delivery.PayloadJson))
		if err != nil {
			return err
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("User-Agent", "Yggdrasil-Webhook/1.0")
		req.Header.Set(HeaderSignature, sigHeader)
		req.Header.Set(HeaderTimestamp, fmt.Sprintf("%d", ts))
		req.Header.Set(HeaderDeliveryID, delivery.ID.String())
		req.Header.Set(HeaderEventTopic, delivery.EventTopic)
		req.Header.Set(HeaderIdempotencyKey, delivery.IdempotencyKey)

		resp, err := w.svc.httpClient.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, defaultMaxResponseRead))

		lastHTTPStatus = int32(resp.StatusCode)
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("webhook target returned HTTP %d", resp.StatusCode)
		}
		return nil
	})

	nextAttemptNum := delivery.AttemptCount + 1
	var httpStatusNull pgtype.Int4
	if lastHTTPStatus > 0 {
		httpStatusNull = pgtype.Int4{Int32: lastHTTPStatus, Valid: true}
	}

	if sendErr == nil {
		return w.svc.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			_, qErr := db.New(tx).MarkWebhookDeliveryDelivered(ctx, db.MarkWebhookDeliveryDeliveredParams{
				ID:             delivery.ID,
				AttemptCount:   nextAttemptNum,
				LastHttpStatus: httpStatusNull,
			})
			return qErr
		})
	}

	errText := truncateErr(sendErr.Error())
	if nextAttemptNum <= endpoint.MaxRetries {
		backoff := w.svc.computeBackoff(nextAttemptNum)
		nextAttemptAt := now.Add(backoff)
		return w.svc.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			q := db.New(tx)
			if _, qErr := q.UpdateWebhookDeliveryAttempt(ctx, db.UpdateWebhookDeliveryAttemptParams{
				ID:             delivery.ID,
				Status:         StatusRetrying,
				AttemptCount:   nextAttemptNum,
				LastHttpStatus: httpStatusNull,
				LastError:      pgtype.Text{String: errText, Valid: true},
				NextAttemptAt:  pgtype.Timestamptz{Time: nextAttemptAt, Valid: true},
			}); qErr != nil {
				return qErr
			}
			_, jErr := w.svc.jobs.EnqueueTx(ctx, tx, DeliverWebhookJobArgs{
				TenantID:   tenantID.String(),
				DeliveryID: delivery.ID.String(),
				EndpointID: endpoint.ID.String(),
				TraceID:    traceID,
			}, w.svc.insertOpts(nextAttemptAt))
			return jErr
		})
	}

	w.svc.logger.WarnContext(obs.WithTenantID(obs.WithTraceID(ctx, traceID), tenantID.String()),
		"webhook delivery moved to dead-letter queue",
		"delivery_id", delivery.ID.String(),
		"endpoint_id", endpoint.ID.String(),
		"attempts", nextAttemptNum,
	)
	return w.svc.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		_, qErr := db.New(tx).MarkWebhookDeliveryDeadLetter(ctx, db.MarkWebhookDeliveryDeadLetterParams{
			ID:             delivery.ID,
			AttemptCount:   nextAttemptNum,
			LastHttpStatus: httpStatusNull,
			LastError:      pgtype.Text{String: errText, Valid: true},
		})
		return qErr
	})
}

// ResetEndpointCircuitBreaker clears any open circuit breaker state for endpointID.
func (s *Service) ResetEndpointCircuitBreaker(endpointID uuid.UUID) {
	if s == nil || endpointID == uuid.Nil {
		return
	}
	s.breakersMu.Lock()
	delete(s.breakers, endpointID)
	s.breakersMu.Unlock()
}

func (s *Service) getOrCreateBreaker(endpointID uuid.UUID) *resiliency.CircuitBreaker {
	s.breakersMu.Lock()
	defer s.breakersMu.Unlock()
	if cb, ok := s.breakers[endpointID]; ok {
		return cb
	}
	cb := resiliency.NewCircuitBreaker(resiliency.CircuitBreakerConfig{
		Name:             "webhook.endpoint." + endpointID.String(),
		FailureThreshold: s.failureThreshold,
		ResetTimeout:     s.breakerResetTimeout,
		Now:              s.nowFn,
		Logger:           s.logger,
	})
	s.breakers[endpointID] = cb
	return cb
}

func (s *Service) computeBackoff(attempt int32) time.Duration {
	if attempt <= 1 {
		return s.baseRetryBackoff
	}
	factor := math.Pow(2, float64(attempt-1))
	delay := time.Duration(float64(s.baseRetryBackoff) * factor)
	if delay <= 0 || delay > s.maxRetryBackoff {
		return s.maxRetryBackoff
	}
	return delay
}

func (s *Service) insertOpts(scheduledAt time.Time) *river.InsertOpts {
	opts := &river.InsertOpts{MaxAttempts: 1}
	if s != nil && s.jobQueue != "" {
		opts.Queue = s.jobQueue
	}
	if !scheduledAt.IsZero() {
		opts.ScheduledAt = scheduledAt
	}
	return opts
}

func vaultSecretKey(endpointID uuid.UUID) string {
	return fmt.Sprintf("webhook.endpoint.%s.signing_secret", endpointID)
}

func normalizeTopics(raw []string) []string {
	seen := make(map[string]struct{}, len(raw))
	out := make([]string, 0, len(raw))
	for _, t := range raw {
		trimmed := strings.TrimSpace(t)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

func normalizePayloadJSON(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return []byte("{}")
	}
	if json.Valid(trimmed) {
		return trimmed
	}
	wrapped, err := json.Marshal(map[string]string{"raw": string(raw)})
	if err != nil {
		return []byte("{}")
	}
	return wrapped
}

func truncateErr(msg string) string {
	trimmed := strings.TrimSpace(msg)
	if len(trimmed) <= maxStoredDeliveryErrLen {
		return trimmed
	}
	return trimmed[:maxStoredDeliveryErrLen]
}

func endpointToProto(ep db.CoreWebhookEndpoint) *webhookv1.WebhookEndpoint {
	item := &webhookv1.WebhookEndpoint{
		Id:              ep.ID.String(),
		TenantId:        ep.TenantID.String(),
		Name:            ep.Name,
		TargetUrl:       ep.TargetUrl,
		EventTopics:     append([]string(nil), ep.EventTopics...),
		SigningSecretId: ep.SigningSecretID.String(),
		IsActive:        ep.IsActive,
		TimeoutMs:       ep.TimeoutMs,
		MaxRetries:      ep.MaxRetries,
		Version:         ep.Version,
	}
	if ep.CreatedAt.Valid {
		item.CreatedAt = timestamppb.New(ep.CreatedAt.Time.UTC())
	}
	if ep.UpdatedAt.Valid {
		item.UpdatedAt = timestamppb.New(ep.UpdatedAt.Time.UTC())
	}
	return item
}

func deliveryToProto(d db.CoreWebhookDelivery) *webhookv1.WebhookDelivery {
	item := &webhookv1.WebhookDelivery{
		Id:             d.ID.String(),
		TenantId:       d.TenantID.String(),
		EndpointId:     d.EndpointID.String(),
		EventTopic:     d.EventTopic,
		IdempotencyKey: d.IdempotencyKey,
		PayloadJson:    string(d.PayloadJson),
		Status:         d.Status,
		AttemptCount:   d.AttemptCount,
		LastHttpStatus: d.LastHttpStatus.Int32,
		LastError:      d.LastError.String,
		TraceId:        d.TraceID.String,
	}
	if d.NextAttemptAt.Valid {
		item.NextAttemptAt = timestamppb.New(d.NextAttemptAt.Time.UTC())
	}
	if d.DeliveredAt.Valid {
		item.DeliveredAt = timestamppb.New(d.DeliveredAt.Time.UTC())
	}
	if d.CreatedAt.Valid {
		item.CreatedAt = timestamppb.New(d.CreatedAt.Time.UTC())
	}
	if d.UpdatedAt.Valid {
		item.UpdatedAt = timestamppb.New(d.UpdatedAt.Time.UTC())
	}
	return item
}
