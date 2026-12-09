package tenant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	tenantv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/tenant/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/tenant/v1/tenantv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	// Supported quota metric keys matching core.tenant_quotas CHECK constraint.
	MetricAPIRequests       = "api_requests"
	MetricStorageBytes      = "storage_bytes"
	MetricActiveUsers       = "active_users"
	MetricJobsEnqueued      = "jobs_enqueued"
	MetricWebhookDeliveries = "webhook_deliveries"

	// Supported quota periods matching core.tenant_quotas CHECK constraint.
	PeriodMonthly = "monthly"
	PeriodTotal   = "total"

	// TopicQuotaSoftLimitReached is emitted transactionally when usage crosses soft_limit.
	TopicQuotaSoftLimitReached = "tenant.quota.soft_limit_reached"
)

var validMetricKeys = map[string]struct{}{
	MetricAPIRequests:       {},
	MetricStorageBytes:      {},
	MetricActiveUsers:       {},
	MetricJobsEnqueued:      {},
	MetricWebhookDeliveries: {},
}

func normalizeMetricKey(raw string) (string, bool) {
	k := strings.TrimSpace(raw)
	_, ok := validMetricKeys[k]
	return k, ok
}

// UpsertQuota creates or updates a tenant's soft/hard quota rule.
func (s *Service) UpsertQuota(ctx context.Context, tc txmanager.TxContext, metricKey string, softLimit, hardLimit int64, period string) (db.CoreTenantQuota, error) {
	if s == nil || s.txManager == nil {
		return db.CoreTenantQuota{}, errors.New("tenant: service is not initialized")
	}
	normMetric, ok := normalizeMetricKey(metricKey)
	if !ok {
		return db.CoreTenantQuota{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "metric_key", Code: "INVALID", I18NKey: "err.validation.failed",
		})
	}
	if softLimit < 0 {
		return db.CoreTenantQuota{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "soft_limit", Code: "OUT_OF_RANGE", I18NKey: "err.validation.failed",
		})
	}
	if hardLimit < softLimit {
		return db.CoreTenantQuota{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "hard_limit", Code: "MUST_EXCEED_SOFT_LIMIT", I18NKey: "err.validation.failed",
		})
	}
	normPeriod := strings.TrimSpace(period)
	if normPeriod != PeriodMonthly && normPeriod != PeriodTotal {
		return db.CoreTenantQuota{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: "period", Code: "INVALID", I18NKey: "err.validation.failed",
		})
	}

	qID, err := uuid.NewV7()
	if err != nil {
		return db.CoreTenantQuota{}, fmt.Errorf("tenant: generate quota uuidv7: %w", err)
	}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}

	var saved db.CoreTenantQuota
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		saved, qErr = db.New(tx).UpsertTenantQuota(ctx, db.UpsertTenantQuotaParams{
			ID:        qID,
			TenantID:  tc.TenantID,
			MetricKey: normMetric,
			SoftLimit: softLimit,
			HardLimit: hardLimit,
			Period:    normPeriod,
			CreatedBy: actor,
			UpdatedBy: actor,
		})
		return qErr
	})
	if err != nil {
		return db.CoreTenantQuota{}, err
	}
	return saved, nil
}

// UsageSummary bundles configured quotas with aggregated usage metrics for a period.
type UsageSummary struct {
	TenantID  uuid.UUID
	PeriodKey string
	Quotas    []db.CoreTenantQuota
	Metrics   []*tenantv1.UsageMetricSummary
}

// GetUsageSummary retrieves configured quotas and current usage counters for tc.TenantID.
func (s *Service) GetUsageSummary(ctx context.Context, tc txmanager.TxContext, periodKey string) (UsageSummary, error) {
	if s == nil || s.txManager == nil {
		return UsageSummary{}, errors.New("tenant: service is not initialized")
	}
	normPeriodKey := strings.TrimSpace(periodKey)
	if normPeriodKey == "" {
		normPeriodKey = s.currentMonthlyPeriodKey()
	}

	var (
		quotas []db.CoreTenantQuota
		usages []db.CoreTenantUsageMetric
	)
	err := s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		var qErr error
		if quotas, qErr = q.ListTenantQuotas(ctx); qErr != nil {
			return qErr
		}
		if usages, qErr = q.ListTenantUsageMetricsByPeriod(ctx, pgtype.Text{String: normPeriodKey, Valid: true}); qErr != nil {
			return qErr
		}
		return nil
	})
	if err != nil {
		return UsageSummary{}, err
	}

	quotaByMetric := make(map[string]db.CoreTenantQuota, len(quotas))
	for _, q := range quotas {
		quotaByMetric[q.MetricKey] = q
	}

	usageByMetric := make(map[string]db.CoreTenantUsageMetric, len(usages))
	for _, u := range usages {
		targetPeriod := normPeriodKey
		if q, ok := quotaByMetric[u.MetricKey]; ok && q.Period == PeriodTotal {
			targetPeriod = PeriodTotal
		}
		if u.PeriodKey == targetPeriod {
			usageByMetric[u.MetricKey] = u
		}
	}

	seen := make(map[string]struct{}, len(quotas)+len(usageByMetric))
	summaries := make([]*tenantv1.UsageMetricSummary, 0, len(quotas)+len(usageByMetric))

	for _, q := range quotas {
		seen[q.MetricKey] = struct{}{}
		u := usageByMetric[q.MetricKey]
		pKey := normPeriodKey
		if q.Period == PeriodTotal {
			pKey = PeriodTotal
		}
		summaries = append(summaries, buildMetricSummary(q.MetricKey, pKey, u, &q))
	}
	for metricKey, u := range usageByMetric {
		if _, ok := seen[metricKey]; ok {
			continue
		}
		summaries = append(summaries, buildMetricSummary(metricKey, u.PeriodKey, u, nil))
	}

	return UsageSummary{
		TenantID:  tc.TenantID,
		PeriodKey: normPeriodKey,
		Quotas:    quotas,
		Metrics:   summaries,
	}, nil
}

func buildMetricSummary(metricKey, periodKey string, u db.CoreTenantUsageMetric, q *db.CoreTenantQuota) *tenantv1.UsageMetricSummary {
	item := &tenantv1.UsageMetricSummary{
		MetricKey:    metricKey,
		PeriodKey:    periodKey,
		CurrentValue: u.CurrentValue,
	}
	if u.UpdatedAt.Valid {
		item.UpdatedAt = timestamppb.New(u.UpdatedAt.Time.UTC())
	}
	if q != nil {
		item.SoftLimit = q.SoftLimit
		item.HardLimit = q.HardLimit
		if q.SoftLimit > 0 && u.CurrentValue >= q.SoftLimit {
			item.SoftLimitExceeded = true
		}
		if q.HardLimit > 0 && u.CurrentValue >= q.HardLimit {
			item.HardLimitExceeded = true
		}
	}
	return item
}

// RecordUsage atomically increments metricKey within a new tenant-scoped transaction
// and enforces configured soft/hard quota thresholds.
func (s *Service) RecordUsage(ctx context.Context, tc txmanager.TxContext, metricKey string, delta int64) error {
	if s == nil || s.txManager == nil {
		return errors.New("tenant: service is not initialized")
	}
	return s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		return s.RecordUsageTx(ctx, tx, tc.TenantID, metricKey, delta)
	})
}

// RecordUsageTx atomically enforces quotas and increments metricKey on an
// existing tenant-scoped pgx.Tx. If adding delta exceeds hard_limit (> 0),
// RecordUsageTx returns errcontract.QuotaExceeded without mutating usage.
func (s *Service) RecordUsageTx(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, metricKey string, delta int64) error {
	if s == nil {
		return errors.New("tenant: service is not initialized")
	}
	if tx == nil {
		return errors.New("tenant: tx is required")
	}
	if tenantID == uuid.Nil {
		return errors.New("tenant: tenant_id is required")
	}
	normMetric, ok := normalizeMetricKey(metricKey)
	if !ok {
		return fmt.Errorf("tenant: unknown metric key %q", metricKey)
	}
	if delta == 0 {
		return nil
	}
	if delta < 0 {
		return fmt.Errorf("tenant: usage delta must be >= 0, got %d", delta)
	}

	q := db.New(tx)
	quota, qErr := q.GetTenantQuotaByMetric(ctx, normMetric)
	hasQuota := true
	if qErr != nil {
		if !errors.Is(qErr, pgx.ErrNoRows) {
			return qErr
		}
		hasQuota = false
	}

	periodKey := s.currentMonthlyPeriodKey()
	if hasQuota && quota.Period == PeriodTotal {
		periodKey = PeriodTotal
	}

	var prevValue int64
	existingMetric, mErr := q.GetTenantUsageMetric(ctx, db.GetTenantUsageMetricParams{
		MetricKey: normMetric,
		PeriodKey: periodKey,
	})
	if mErr != nil {
		if !errors.Is(mErr, pgx.ErrNoRows) {
			return mErr
		}
	} else {
		prevValue = existingMetric.CurrentValue
	}

	if hasQuota && quota.HardLimit > 0 && prevValue+delta > quota.HardLimit {
		s.logger.WarnContext(obs.WithTenantID(ctx, tenantID.String()),
			"tenant quota hard limit exceeded",
			"metric_key", normMetric,
			"period_key", periodKey,
			"current_value", prevValue,
			"requested_delta", delta,
			"hard_limit", quota.HardLimit,
		)
		return errcontract.QuotaExceeded("err.quota.exceeded")
	}

	metricID, err := uuid.NewV7()
	if err != nil {
		return fmt.Errorf("tenant: generate usage metric uuidv7: %w", err)
	}

	updated, iErr := q.IncrementTenantUsageMetric(ctx, db.IncrementTenantUsageMetricParams{
		ID:           metricID,
		TenantID:     tenantID,
		MetricKey:    normMetric,
		PeriodKey:    periodKey,
		CurrentValue: delta,
	})
	if iErr != nil {
		return iErr
	}

	if hasQuota && quota.SoftLimit > 0 && prevValue < quota.SoftLimit && updated.CurrentValue >= quota.SoftLimit {
		s.logger.WarnContext(obs.WithTenantID(ctx, tenantID.String()),
			"tenant quota soft limit reached",
			"metric_key", normMetric,
			"period_key", periodKey,
			"current_value", updated.CurrentValue,
			"soft_limit", quota.SoftLimit,
		)
		payload, pErr := json.Marshal(map[string]any{
			"tenant_id":     tenantID.String(),
			"metric_key":    normMetric,
			"period_key":    periodKey,
			"current_value": updated.CurrentValue,
			"soft_limit":    quota.SoftLimit,
			"hard_limit":    quota.HardLimit,
		})
		if pErr != nil {
			return fmt.Errorf("tenant: marshal soft limit payload: %w", pErr)
		}
		if _, oErr := outbox.PublishTx(ctx, tx, outbox.Event{
			TenantID:       tenantID,
			Topic:          TopicQuotaSoftLimitReached,
			IdempotencyKey: fmt.Sprintf("tenant.quota.soft_limit:%s:%s:%s", tenantID, normMetric, periodKey),
			Payload:        payload,
		}); oErr != nil {
			return oErr
		}
	}

	return nil
}

// MeteringInterceptor meters authenticated tenant API requests against api_requests
// quotas and blocks requests exceeding hard_limit with RESOURCE_EXHAUSTED.
func (s *Service) MeteringInterceptor() connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if spec.Procedure == tenantv1connect.TenantServiceGetUsageSummaryProcedure ||
				spec.Procedure == tenantv1connect.TenantServiceUpsertTenantQuotaProcedure {
				return next(ctx, spec, stream)
			}

			p := iam.PrincipalFromContext(ctx)
			if p.Authenticated && p.TenantID != uuid.Nil {
				traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
				if err := s.RecordUsage(ctx, p.ToTxContext(traceID), MetricAPIRequests, 1); err != nil {
					return errcontract.ToConnectError(ctx, err, s.logger)
				}
			}
			return next(ctx, spec, stream)
		}
	}
}

func (s *Service) currentMonthlyPeriodKey() string {
	return s.nowFn().UTC().Format("2006-01")
}

func quotaToProto(q db.CoreTenantQuota) *tenantv1.QuotaRule {
	rule := &tenantv1.QuotaRule{
		Id:        q.ID.String(),
		TenantId:  q.TenantID.String(),
		MetricKey: q.MetricKey,
		SoftLimit: q.SoftLimit,
		HardLimit: q.HardLimit,
		Period:    q.Period,
		Version:   q.Version,
	}
	if q.UpdatedAt.Valid {
		rule.UpdatedAt = timestamppb.New(q.UpdatedAt.Time.UTC())
	}
	return rule
}
