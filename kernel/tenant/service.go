// Package tenant implements K5 multi-tenant lifecycle management (provisioning,
// suspension/resumption, redacted ZIP export, safe purge scheduling) and K8
// tenant usage metering & quota enforcement.
package tenant

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	tenantv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/tenant/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/seeder"
	"github.com/Setiawan-22/yggdrasil/kernel/storage"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// Tenant status constants persisted in core.tenants.status.
	StatusActive    = "active"
	StatusSuspended = "suspended"
	StatusDeleted   = "deleted"

	// Outbox lifecycle topics emitted transactionally.
	TopicTenantProvisioned    = "tenant.provisioned"
	TopicTenantSuspended      = "tenant.suspended"
	TopicTenantResumed        = "tenant.resumed"
	TopicTenantPurgeScheduled = "tenant.purge_scheduled"

	// JobKindExportArchive is the River job kind for exporting redacted tenant archives.
	JobKindExportArchive = "core.tenant.export_archive"

	defaultStatusCacheTTL = 5 * time.Second
	defaultPurgeDelayHrs  = int32(24 * 30)
	maxExportDeliveries   = int32(500)
)

// systemActorID is used solely for internal System-principal transactions that
// lack an interactive user principal (TxManager requires a non-nil UserID).
var systemActorID = uuid.MustParse("00000000-0000-0000-0000-000000000001")

// DefaultQuota defines a baseline quota seeded during tenant provisioning.
type DefaultQuota struct {
	MetricKey string
	SoftLimit int64
	HardLimit int64
	Period    string
}

// BuiltinDefaultQuotas returns baseline quotas applied when ProvisionTenant runs
// and custom DefaultQuotas are not overridden in ServiceConfig.
func BuiltinDefaultQuotas() []DefaultQuota {
	return []DefaultQuota{
		{MetricKey: MetricAPIRequests, SoftLimit: 100_000, HardLimit: 250_000, Period: PeriodMonthly},
		{MetricKey: MetricStorageBytes, SoftLimit: 1 << 30, HardLimit: 2 << 30, Period: PeriodTotal},
		{MetricKey: MetricActiveUsers, SoftLimit: 100, HardLimit: 250, Period: PeriodTotal},
		{MetricKey: MetricJobsEnqueued, SoftLimit: 50_000, HardLimit: 100_000, Period: PeriodMonthly},
		{MetricKey: MetricWebhookDeliveries, SoftLimit: 50_000, HardLimit: 100_000, Period: PeriodMonthly},
	}
}

// ServiceConfig configures tenant lifecycle, status guard, and metering services.
type ServiceConfig struct {
	TxManager      *txmanager.TxManager
	Jobs           *jobs.Service
	Storage        *storage.FileService
	HABus          *ha.Bus
	Seeder         *seeder.Runner
	TenantSeeds    []seeder.Seed
	Cedar          *iam.CedarEngine
	DefaultQuotas  []DefaultQuota
	ArchiveSink    func(ctx context.Context, tenantID uuid.UUID, filename string, data []byte) error
	StatusCacheTTL time.Duration
	JobQueue       string
	Logger         *slog.Logger
	Now            func() time.Time
}

// Service implements K5 tenant lifecycle operations and K8 quota metering.
type Service struct {
	txManager      *txmanager.TxManager
	jobs           *jobs.Service
	storage        *storage.FileService
	haBus          *ha.Bus
	seeder         *seeder.Runner
	tenantSeeds    []seeder.Seed
	cedar          *iam.CedarEngine
	defaultQuotas  []DefaultQuota
	archiveSink    func(ctx context.Context, tenantID uuid.UUID, filename string, data []byte) error
	statusCacheTTL time.Duration
	jobQueue       string
	logger         *slog.Logger
	nowFn          func() time.Time

	statusMu    sync.RWMutex
	statusCache map[uuid.UUID]cachedTenantStatus
	unsubHA     func()
}

// NewService validates cfg and initializes a tenant Service.
func NewService(cfg ServiceConfig) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("tenant: txmanager is required")
	}

	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = iam.NewCedarEngine(iam.DefaultCorePolicies(), iam.WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("tenant: initialize default cedar engine: %w", err)
		}
	}

	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	cacheTTL := cfg.StatusCacheTTL
	if cacheTTL <= 0 {
		cacheTTL = defaultStatusCacheTTL
	}

	quotas := cfg.DefaultQuotas
	if quotas == nil {
		quotas = BuiltinDefaultQuotas()
	}

	svc := &Service{
		txManager:      cfg.TxManager,
		jobs:           cfg.Jobs,
		storage:        cfg.Storage,
		haBus:          cfg.HABus,
		seeder:         cfg.Seeder,
		tenantSeeds:    append([]seeder.Seed(nil), cfg.TenantSeeds...),
		cedar:          cedarEng,
		defaultQuotas:  append([]DefaultQuota(nil), quotas...),
		archiveSink:    cfg.ArchiveSink,
		statusCacheTTL: cacheTTL,
		jobQueue:       strings.TrimSpace(cfg.JobQueue),
		logger:         logger,
		nowFn:          nowFn,
		statusCache:    make(map[uuid.UUID]cachedTenantStatus),
	}

	if cfg.HABus != nil {
		svc.unsubHA = cfg.HABus.Subscribe(ha.TopicTenantStatusInvalidate, svc.handleHAInvalidate)
	}

	return svc, nil
}

// Close releases HA bus subscriptions held by Service.
func (s *Service) Close() {
	if s == nil {
		return
	}
	if s.unsubHA != nil {
		s.unsubHA()
		s.unsubHA = nil
	}
}

// ProvisionInput contains validated inputs for atomic tenant provisioning.
type ProvisionInput struct {
	Slug             string
	Name             string
	RootOrgUnitCode  string
	RootOrgUnitName  string
	AdminEmail       string
	AdminDisplayName string
	AdminPassword    string
	ThemeTokensJSON  string
}

// ProvisionResult describes the created entities from ProvisionTenant.
type ProvisionResult struct {
	Tenant            db.CoreTenant
	RootOrgUnitID     uuid.UUID
	AdminUserID       uuid.UUID
	AdminMembershipID uuid.UUID
}

// ProvisionTenant atomically creates a tenant, its root company org unit, an
// optional tenant admin user/membership, default quotas, domain seeders, and
// a transactional outbox event inside a single database transaction.
func (s *Service) ProvisionTenant(ctx context.Context, actor iam.Principal, in ProvisionInput) (ProvisionResult, error) {
	if s == nil || s.txManager == nil {
		return ProvisionResult{}, errors.New("tenant: service is not initialized")
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")

	slug := strings.ToLower(strings.TrimSpace(in.Slug))
	name := strings.TrimSpace(in.Name)
	if slug == "" {
		return ProvisionResult{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "slug", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	if name == "" {
		return ProvisionResult{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "name", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}

	themeBytes, err := normalizeJSONBytes(in.ThemeTokensJSON, "theme_tokens_json")
	if err != nil {
		return ProvisionResult{}, err
	}

	rootCode := strings.ToUpper(strings.TrimSpace(in.RootOrgUnitCode))
	if rootCode == "" {
		rootCode = "HQ"
	}
	rootName := strings.TrimSpace(in.RootOrgUnitName)
	if rootName == "" {
		rootName = name
	}

	adminEmail := strings.ToLower(strings.TrimSpace(in.AdminEmail))
	adminDisplayName := strings.TrimSpace(in.AdminDisplayName)
	adminPassword := in.AdminPassword

	tenantID, err := uuid.NewV7()
	if err != nil {
		return ProvisionResult{}, fmt.Errorf("tenant: generate tenant uuidv7: %w", err)
	}
	rootOrgID, err := uuid.NewV7()
	if err != nil {
		return ProvisionResult{}, fmt.Errorf("tenant: generate org unit uuidv7: %w", err)
	}

	txCtx := s.buildTenantTxContext(tenantID, actor, traceID, txmanager.PrincipalSystem)
	actorNull := uuid.NullUUID{UUID: txCtx.UserID, Valid: txCtx.UserID != uuid.Nil}

	var result ProvisionResult
	err = s.txManager.WithinTx(ctx, txCtx, func(tx pgx.Tx) error {
		q := db.New(tx)

		createdTenant, qErr := q.CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantID,
			Slug:        slug,
			Name:        name,
			Status:      StatusActive,
			ThemeTokens: themeBytes,
			CreatedBy:   actorNull,
			UpdatedBy:   actorNull,
		})
		if qErr != nil {
			return qErr
		}

		rootOrg, qErr := q.CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:        rootOrgID,
			TenantID:  tenantID,
			ParentID:  uuid.NullUUID{},
			Kind:      "company",
			Code:      rootCode,
			Name:      rootName,
			CreatedBy: actorNull,
			UpdatedBy: actorNull,
		})
		if qErr != nil {
			return qErr
		}

		var adminUserID uuid.UUID
		var adminMembershipID uuid.UUID
		if adminEmail != "" {
			userRow, uErr := q.GetUserByEmail(ctx, adminEmail)
			if uErr != nil {
				if !errors.Is(uErr, pgx.ErrNoRows) {
					return uErr
				}
				if strings.TrimSpace(adminPassword) == "" {
					return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
						Field: "admin_password", Code: "REQUIRED", I18NKey: "err.validation.required",
					})
				}
				pwHash, hErr := iam.HashPassword(adminPassword)
				if hErr != nil {
					return hErr
				}
				newUID, idErr := uuid.NewV7()
				if idErr != nil {
					return idErr
				}
				if adminDisplayName == "" {
					if at := strings.IndexByte(adminEmail, '@'); at > 0 {
						adminDisplayName = adminEmail[:at]
					} else {
						adminDisplayName = adminEmail
					}
				}
				userRow, uErr = q.CreateUser(ctx, db.CreateUserParams{
					ID:           newUID,
					Email:        adminEmail,
					PasswordHash: pwHash,
					DisplayName:  adminDisplayName,
					Locale:       "id-ID",
					Timezone:     "Asia/Jakarta",
					IsActive:     true,
				})
				if uErr != nil {
					return uErr
				}
			}
			adminUserID = userRow.ID

			mID, idErr := uuid.NewV7()
			if idErr != nil {
				return idErr
			}
			membership, mErr := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
				ID:               mID,
				TenantID:         tenantID,
				UserID:           adminUserID,
				DefaultOrgUnitID: uuid.NullUUID{UUID: rootOrg.ID, Valid: true},
				Roles:            []string{"admin"},
				Status:           StatusActive,
				CreatedBy:        actorNull,
				UpdatedBy:        actorNull,
			})
			if mErr != nil {
				return mErr
			}
			adminMembershipID = membership.ID
		}

		for _, dq := range s.defaultQuotas {
			if _, ok := normalizeMetricKey(dq.MetricKey); !ok {
				return fmt.Errorf("tenant: invalid default quota metric %q", dq.MetricKey)
			}
			period := dq.Period
			if period == "" {
				period = PeriodMonthly
			}
			qID, idErr := uuid.NewV7()
			if idErr != nil {
				return idErr
			}
			if _, qErr := q.UpsertTenantQuota(ctx, db.UpsertTenantQuotaParams{
				ID:        qID,
				TenantID:  tenantID,
				MetricKey: dq.MetricKey,
				SoftLimit: dq.SoftLimit,
				HardLimit: dq.HardLimit,
				Period:    period,
				CreatedBy: actorNull,
				UpdatedBy: actorNull,
			}); qErr != nil {
				return qErr
			}
		}

		if s.seeder != nil && len(s.tenantSeeds) > 0 {
			if sErr := s.seeder.RunForTenantInTx(ctx, tx, txCtx, s.tenantSeeds...); sErr != nil {
				return sErr
			}
		}

		payload, mErr := json.Marshal(map[string]any{
			"tenant_id":           createdTenant.ID.String(),
			"slug":                createdTenant.Slug,
			"name":                createdTenant.Name,
			"root_org_unit_id":    rootOrg.ID.String(),
			"admin_user_id":       uuidOrEmpty(adminUserID),
			"admin_membership":    uuidOrEmpty(adminMembershipID),
			"provisioned_by":      txCtx.UserID.String(),
			"default_quota_count": len(s.defaultQuotas),
		})
		if mErr != nil {
			return fmt.Errorf("tenant: marshal provisioned payload: %w", mErr)
		}
		if _, oErr := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantID,
			Topic:          TopicTenantProvisioned,
			IdempotencyKey: fmt.Sprintf("tenant.provisioned:%s", tenantID),
			Payload:        payload,
			TraceID:        traceID,
		}); oErr != nil {
			return oErr
		}

		result = ProvisionResult{
			Tenant:            createdTenant,
			RootOrgUnitID:     rootOrg.ID,
			AdminUserID:       adminUserID,
			AdminMembershipID: adminMembershipID,
		}
		return nil
	})
	if err != nil {
		return ProvisionResult{}, err
	}

	s.InvalidateLocalStatus(tenantID)
	s.logger.InfoContext(obs.WithTenantID(obs.WithTraceID(ctx, traceID), tenantID.String()),
		"tenant provisioned",
		"slug", result.Tenant.Slug,
		"root_org_unit_id", result.RootOrgUnitID.String(),
	)
	return result, nil
}

// SuspendTenant transitions a tenant to suspended state and broadcasts an
// HA invalidation message so other nodes immediately reject its traffic.
func (s *Service) SuspendTenant(ctx context.Context, actor iam.Principal, tenantID uuid.UUID, reason string) (db.CoreTenant, error) {
	if s == nil || s.txManager == nil {
		return db.CoreTenant{}, errors.New("tenant: service is not initialized")
	}
	if tenantID == uuid.Nil {
		return db.CoreTenant{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "tenant_id", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		return db.CoreTenant{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "reason", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	txCtx := s.buildTenantTxContext(tenantID, actor, traceID, txmanager.PrincipalSystem)
	actorNull := uuid.NullUUID{UUID: txCtx.UserID, Valid: txCtx.UserID != uuid.Nil}

	var updated db.CoreTenant
	err := s.txManager.WithinTx(ctx, txCtx, func(tx pgx.Tx) error {
		q := db.New(tx)
		row, qErr := q.UpdateTenantSuspended(ctx, db.UpdateTenantSuspendedParams{
			ID:               tenantID,
			SuspensionReason: pgtype.Text{String: cleanReason, Valid: true},
			UpdatedBy:        actorNull,
		})
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.tenant.not_found")
			}
			return qErr
		}

		payload, mErr := json.Marshal(map[string]any{
			"tenant_id": tenantID.String(),
			"status":    StatusSuspended,
			"reason":    cleanReason,
		})
		if mErr != nil {
			return fmt.Errorf("tenant: marshal suspended payload: %w", mErr)
		}
		if _, oErr := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantID,
			Topic:          TopicTenantSuspended,
			IdempotencyKey: fmt.Sprintf("tenant.suspended:%s:%d", tenantID, row.Version),
			Payload:        payload,
			TraceID:        traceID,
		}); oErr != nil {
			return oErr
		}
		if s.haBus != nil {
			if bErr := s.haBus.PublishTx(ctx, tx, ha.Message{
				Topic:    ha.TopicTenantStatusInvalidate,
				TenantID: tenantID.String(),
				Key:      StatusSuspended,
				TraceID:  traceID,
			}); bErr != nil {
				return bErr
			}
		}

		updated = row
		return nil
	})
	if err != nil {
		return db.CoreTenant{}, err
	}

	s.InvalidateLocalStatus(tenantID)
	s.logger.WarnContext(obs.WithTenantID(obs.WithTraceID(ctx, traceID), tenantID.String()),
		"tenant suspended",
		"reason", cleanReason,
	)
	return updated, nil
}

// ResumeTenant restores a suspended tenant to active status and invalidates status caches.
func (s *Service) ResumeTenant(ctx context.Context, actor iam.Principal, tenantID uuid.UUID) (db.CoreTenant, error) {
	if s == nil || s.txManager == nil {
		return db.CoreTenant{}, errors.New("tenant: service is not initialized")
	}
	if tenantID == uuid.Nil {
		return db.CoreTenant{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "tenant_id", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	txCtx := s.buildTenantTxContext(tenantID, actor, traceID, txmanager.PrincipalSystem)
	actorNull := uuid.NullUUID{UUID: txCtx.UserID, Valid: txCtx.UserID != uuid.Nil}

	var updated db.CoreTenant
	err := s.txManager.WithinTx(ctx, txCtx, func(tx pgx.Tx) error {
		q := db.New(tx)
		row, qErr := q.UpdateTenantResumed(ctx, db.UpdateTenantResumedParams{
			ID:        tenantID,
			UpdatedBy: actorNull,
		})
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.tenant.not_found")
			}
			return qErr
		}

		payload, mErr := json.Marshal(map[string]any{
			"tenant_id": tenantID.String(),
			"status":    StatusActive,
		})
		if mErr != nil {
			return fmt.Errorf("tenant: marshal resumed payload: %w", mErr)
		}
		if _, oErr := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantID,
			Topic:          TopicTenantResumed,
			IdempotencyKey: fmt.Sprintf("tenant.resumed:%s:%d", tenantID, row.Version),
			Payload:        payload,
			TraceID:        traceID,
		}); oErr != nil {
			return oErr
		}
		if s.haBus != nil {
			if bErr := s.haBus.PublishTx(ctx, tx, ha.Message{
				Topic:    ha.TopicTenantStatusInvalidate,
				TenantID: tenantID.String(),
				Key:      StatusActive,
				TraceID:  traceID,
			}); bErr != nil {
				return bErr
			}
		}

		updated = row
		return nil
	})
	if err != nil {
		return db.CoreTenant{}, err
	}

	s.InvalidateLocalStatus(tenantID)
	s.logger.InfoContext(obs.WithTenantID(obs.WithTraceID(ctx, traceID), tenantID.String()), "tenant resumed")
	return updated, nil
}

// PurgeTenant schedules soft-deletion and physical purge on a suspended tenant
// after verifying confirmationSlug matches the persisted tenant slug.
func (s *Service) PurgeTenant(ctx context.Context, actor iam.Principal, tenantID uuid.UUID, confirmationSlug string, delayHours int32) (db.CoreTenant, error) {
	if s == nil || s.txManager == nil {
		return db.CoreTenant{}, errors.New("tenant: service is not initialized")
	}
	if tenantID == uuid.Nil {
		return db.CoreTenant{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "tenant_id", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	if strings.TrimSpace(confirmationSlug) == "" {
		return db.CoreTenant{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "confirmation_slug", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}
	if delayHours <= 0 {
		delayHours = defaultPurgeDelayHrs
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	txCtx := s.buildTenantTxContext(tenantID, actor, traceID, txmanager.PrincipalSystem)
	actorNull := uuid.NullUUID{UUID: txCtx.UserID, Valid: txCtx.UserID != uuid.Nil}
	purgeAt := s.nowFn().Add(time.Duration(delayHours) * time.Hour)

	var updated db.CoreTenant
	err := s.txManager.WithinTx(ctx, txCtx, func(tx pgx.Tx) error {
		q := db.New(tx)
		statusRow, qErr := q.GetTenantStatusByID(ctx, tenantID)
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.tenant.not_found")
			}
			return qErr
		}
		if statusRow.DeletedAt.Valid {
			return errcontract.InvalidStateTransition("err.tenant.already_deleted")
		}
		if statusRow.Status != StatusSuspended {
			return errcontract.InvalidStateTransition("err.tenant.must_be_suspended")
		}
		if !strings.EqualFold(statusRow.Slug, strings.TrimSpace(confirmationSlug)) {
			return errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field: "confirmation_slug", Code: "MISMATCH", I18NKey: "err.tenant.confirmation_slug_mismatch",
			})
		}

		row, pErr := q.ScheduleTenantPurge(ctx, db.ScheduleTenantPurgeParams{
			ID:               tenantID,
			PurgeScheduledAt: pgtype.Timestamptz{Time: purgeAt, Valid: true},
			UpdatedBy:        actorNull,
		})
		if pErr != nil {
			if errors.Is(pErr, pgx.ErrNoRows) {
				return errcontract.InvalidStateTransition("err.tenant.must_be_suspended")
			}
			return pErr
		}

		payload, mErr := json.Marshal(map[string]any{
			"tenant_id":          tenantID.String(),
			"slug":               row.Slug,
			"purge_scheduled_at": purgeAt.UTC().Format(time.RFC3339),
		})
		if mErr != nil {
			return fmt.Errorf("tenant: marshal purge payload: %w", mErr)
		}
		if _, oErr := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantID,
			Topic:          TopicTenantPurgeScheduled,
			IdempotencyKey: fmt.Sprintf("tenant.purge_scheduled:%s", tenantID),
			Payload:        payload,
			TraceID:        traceID,
		}); oErr != nil {
			return oErr
		}
		if s.haBus != nil {
			if bErr := s.haBus.PublishTx(ctx, tx, ha.Message{
				Topic:    ha.TopicTenantStatusInvalidate,
				TenantID: tenantID.String(),
				Key:      StatusDeleted,
				TraceID:  traceID,
			}); bErr != nil {
				return bErr
			}
		}

		updated = row
		return nil
	})
	if err != nil {
		return db.CoreTenant{}, err
	}

	s.InvalidateLocalStatus(tenantID)
	s.logger.WarnContext(obs.WithTenantID(obs.WithTraceID(ctx, traceID), tenantID.String()),
		"tenant purge scheduled",
		"purge_scheduled_at", purgeAt.UTC().Format(time.RFC3339),
	)
	return updated, nil
}

// ExportTenantArchiveJobArgs defines River arguments for async redacted archive generation.
type ExportTenantArchiveJobArgs struct {
	TenantID    string `json:"tenant_id"`
	RequestedBy string `json:"requested_by"`
	TraceID     string `json:"trace_id"`
}

// Kind implements river.JobArgs.
func (ExportTenantArchiveJobArgs) Kind() string {
	return JobKindExportArchive
}

// ExportTenantArchive enqueues an asynchronous redacted ZIP export job via River.
func (s *Service) ExportTenantArchive(ctx context.Context, actor iam.Principal, tenantID uuid.UUID) (int64, error) {
	if s == nil || s.txManager == nil {
		return 0, errors.New("tenant: service is not initialized")
	}
	if s.jobs == nil {
		return 0, errcontract.ServiceUnavailable("err.tenant.jobs_unavailable")
	}
	if tenantID == uuid.Nil {
		return 0, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "tenant_id", Code: "REQUIRED", I18NKey: "err.validation.required",
		})
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	txCtx := s.buildTenantTxContext(tenantID, actor, traceID, txmanager.PrincipalSystem)

	var jobID int64
	err := s.txManager.WithinTx(ctx, txCtx, func(tx pgx.Tx) error {
		statusRow, qErr := db.New(tx).GetTenantStatusByID(ctx, tenantID)
		if qErr != nil {
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.tenant.not_found")
			}
			return qErr
		}
		if statusRow.DeletedAt.Valid {
			return errcontract.InvalidStateTransition("err.tenant.already_deleted")
		}

		if err := s.RecordUsageTx(ctx, tx, tenantID, MetricJobsEnqueued, 1); err != nil {
			return err
		}

		var insertOpts *river.InsertOpts
		if s.jobQueue != "" {
			insertOpts = &river.InsertOpts{Queue: s.jobQueue}
		}
		inserted, jErr := s.jobs.EnqueueTx(ctx, tx, ExportTenantArchiveJobArgs{
			TenantID:    tenantID.String(),
			RequestedBy: txCtx.UserID.String(),
			TraceID:     traceID,
		}, insertOpts)
		if jErr != nil {
			return jErr
		}
		jobID = inserted.Job.ID
		return nil
	})
	if err != nil {
		return 0, err
	}

	return jobID, nil
}

// RegisterWorkers registers tenant background workers on jobsSvc before Start.
func (s *Service) RegisterWorkers(jobsSvc *jobs.Service) error {
	if s == nil {
		return errors.New("tenant: service is required")
	}
	if jobsSvc == nil {
		return errors.New("tenant: jobs service is required")
	}
	return jobs.RegisterWorker(jobsSvc, &exportArchiveWorker{svc: s})
}

type exportArchiveWorker struct {
	river.WorkerDefaults[ExportTenantArchiveJobArgs]
	svc *Service
}

func (w *exportArchiveWorker) Work(ctx context.Context, job *river.Job[ExportTenantArchiveJobArgs]) error {
	tenantID, err := uuid.Parse(strings.TrimSpace(job.Args.TenantID))
	if err != nil || tenantID == uuid.Nil {
		return fmt.Errorf("tenant: invalid export tenant_id %q", job.Args.TenantID)
	}
	requestedBy, err := uuid.Parse(strings.TrimSpace(job.Args.RequestedBy))
	if err != nil || requestedBy == uuid.Nil {
		requestedBy = systemActorID
	}
	traceID := obs.ResolveTraceID(job.Args.TraceID, "")

	zipBytes, filename, err := w.svc.buildRedactedArchive(ctx, tenantID, requestedBy, traceID)
	if err != nil {
		return err
	}

	if w.svc.archiveSink != nil {
		if err := w.svc.archiveSink(ctx, tenantID, filename, zipBytes); err != nil {
			return fmt.Errorf("tenant: archive sink: %w", err)
		}
	}

	if w.svc.storage != nil {
		tc := txmanager.TxContext{
			TenantID:      tenantID,
			UserID:        requestedBy,
			TraceID:       traceID,
			PrincipalType: txmanager.PrincipalSystem,
		}
		objectKey := fmt.Sprintf("tenants/%s/exports/%s", tenantID.String(), filename)
		if _, err := w.svc.storage.Upload(ctx, tc, storage.UploadInput{
			ObjectKey: objectKey,
			Filename:  filename,
			MimeType:  "application/zip",
			Reader:    bytes.NewReader(zipBytes),
		}); err != nil {
			return fmt.Errorf("tenant: upload export archive: %w", err)
		}
	}

	return nil
}

func (s *Service) buildRedactedArchive(ctx context.Context, tenantID, requestedBy uuid.UUID, traceID string) ([]byte, string, error) {
	tc := txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        requestedBy,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalSystem,
	}

	var (
		tenantMeta   db.GetTenantStatusByIDRow
		orgUnits     []db.CoreOrgUnit
		memberships  []db.CoreTenantMembership
		quotas       []db.CoreTenantQuota
		usageMetrics []db.CoreTenantUsageMetric
		serviceAccts []db.CoreServiceAccount
		apiKeys      []db.ListAPIKeysRow
		endpoints    []db.CoreWebhookEndpoint
		deliveries   []db.CoreWebhookDelivery
	)

	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		var qErr error
		if tenantMeta, qErr = q.GetTenantStatusByID(ctx, tenantID); qErr != nil {
			return qErr
		}
		if orgUnits, qErr = q.ListOrgUnits(ctx); qErr != nil {
			return qErr
		}
		if memberships, qErr = q.ListTenantMemberships(ctx); qErr != nil {
			return qErr
		}
		if quotas, qErr = q.ListTenantQuotas(ctx); qErr != nil {
			return qErr
		}
		if usageMetrics, qErr = q.ListTenantUsageMetricsByPeriod(ctx, pgtype.Text{}); qErr != nil {
			return qErr
		}
		if serviceAccts, qErr = q.ListServiceAccounts(ctx); qErr != nil {
			return qErr
		}
		if apiKeys, qErr = q.ListAPIKeys(ctx, uuid.NullUUID{}); qErr != nil {
			return qErr
		}
		if endpoints, qErr = q.ListWebhookEndpoints(ctx); qErr != nil {
			return qErr
		}
		if deliveries, qErr = q.ListWebhookDeliveries(ctx, db.ListWebhookDeliveriesParams{
			Limit: maxExportDeliveries,
		}); qErr != nil {
			return qErr
		}
		return nil
	})
	if err != nil {
		return nil, "", fmt.Errorf("tenant: collect export snapshot: %w", err)
	}

	now := s.nowFn().UTC()
	filename := fmt.Sprintf("tenant-%s-export-%s.zip", tenantMeta.Slug, now.Format("20060102T150405Z"))

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)

	entries := []struct {
		name string
		data any
	}{
		{
			name: "manifest.json",
			data: map[string]any{
				"format_version": "1",
				"tenant_id":      tenantMeta.ID.String(),
				"slug":           tenantMeta.Slug,
				"exported_at":    now.Format(time.RFC3339),
				"trace_id":       traceID,
				"redacted":       true,
			},
		},
		{name: "tenant.json", data: tenantMeta},
		{name: "org_units.json", data: orgUnits},
		{name: "memberships.json", data: memberships},
		{name: "quotas.json", data: quotas},
		{name: "usage_metrics.json", data: usageMetrics},
		{name: "service_accounts.json", data: serviceAccts},
		{name: "api_keys.json", data: sanitizeAPIKeyExports(apiKeys)},
		{name: "webhook_endpoints.json", data: sanitizeWebhookExports(endpoints)},
		{name: "webhook_deliveries.json", data: deliveries},
	}

	for _, entry := range entries {
		w, err := zw.Create(entry.name)
		if err != nil {
			_ = zw.Close()
			return nil, "", fmt.Errorf("tenant: create zip entry %s: %w", entry.name, err)
		}
		raw, err := json.MarshalIndent(entry.data, "", "  ")
		if err != nil {
			_ = zw.Close()
			return nil, "", fmt.Errorf("tenant: marshal zip entry %s: %w", entry.name, err)
		}
		if _, err := w.Write(raw); err != nil {
			_ = zw.Close()
			return nil, "", fmt.Errorf("tenant: write zip entry %s: %w", entry.name, err)
		}
	}

	if err := zw.Close(); err != nil {
		return nil, "", fmt.Errorf("tenant: finalize export zip: %w", err)
	}
	return buf.Bytes(), filename, nil
}

type apiKeyExportRecord struct {
	ID               uuid.UUID `json:"id"`
	ServiceAccountID uuid.UUID `json:"service_account_id"`
	Name             string    `json:"name"`
	KeyPrefix        string    `json:"key_prefix"`
	Scopes           []string  `json:"scopes"`
	KeyHash          string    `json:"key_hash"`
}

func sanitizeAPIKeyExports(rows []db.ListAPIKeysRow) []apiKeyExportRecord {
	out := make([]apiKeyExportRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, apiKeyExportRecord{
			ID:               r.ID,
			ServiceAccountID: r.ServiceAccountID,
			Name:             r.Name,
			KeyPrefix:        r.KeyPrefix,
			Scopes:           r.Scopes,
			KeyHash:          "[REDACTED]",
		})
	}
	return out
}

type webhookEndpointExportRecord struct {
	ID            uuid.UUID `json:"id"`
	Name          string    `json:"name"`
	TargetURL     string    `json:"target_url"`
	EventTopics   []string  `json:"event_topics"`
	IsActive      bool      `json:"is_active"`
	TimeoutMs     int32     `json:"timeout_ms"`
	MaxRetries    int32     `json:"max_retries"`
	SigningSecret string    `json:"signing_secret"`
}

func sanitizeWebhookExports(rows []db.CoreWebhookEndpoint) []webhookEndpointExportRecord {
	out := make([]webhookEndpointExportRecord, 0, len(rows))
	for _, r := range rows {
		out = append(out, webhookEndpointExportRecord{
			ID:            r.ID,
			Name:          r.Name,
			TargetURL:     r.TargetUrl,
			EventTopics:   r.EventTopics,
			IsActive:      r.IsActive,
			TimeoutMs:     r.TimeoutMs,
			MaxRetries:    r.MaxRetries,
			SigningSecret: "[REDACTED]",
		})
	}
	return out
}

func (s *Service) buildTenantTxContext(tenantID uuid.UUID, actor iam.Principal, traceID string, defaultPrincipal txmanager.PrincipalType) txmanager.TxContext {
	uid := actor.UserID
	if uid == uuid.Nil {
		uid = systemActorID
	}
	pt := defaultPrincipal
	if pt == "" {
		pt = txmanager.PrincipalSystem
	}
	return txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        uid,
		ActorUserID:   actor.ImpersonatedByUserID,
		TraceID:       traceID,
		PrincipalType: pt,
	}
}

func normalizeJSONBytes(raw, field string) ([]byte, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return []byte("{}"), nil
	}
	if !json.Valid([]byte(trimmed)) {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: field, Code: "INVALID_JSON", I18NKey: "err.validation.invalid_json",
		})
	}
	return []byte(trimmed), nil
}

func tenantToProto(t db.CoreTenant) *tenantv1.TenantInfo {
	info := &tenantv1.TenantInfo{
		Id:               t.ID.String(),
		Slug:             t.Slug,
		Name:             t.Name,
		Status:           t.Status,
		SuspensionReason: t.SuspensionReason.String,
		Version:          t.Version,
	}
	if t.SuspendedAt.Valid {
		info.SuspendedAt = timestamppb.New(t.SuspendedAt.Time.UTC())
	}
	if t.PurgeScheduledAt.Valid {
		info.PurgeScheduledAt = timestamppb.New(t.PurgeScheduledAt.Time.UTC())
	}
	if t.CreatedAt.Valid {
		info.CreatedAt = timestamppb.New(t.CreatedAt.Time.UTC())
	}
	if t.UpdatedAt.Valid {
		info.UpdatedAt = timestamppb.New(t.UpdatedAt.Time.UTC())
	}
	return info
}

func uuidOrEmpty(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}
