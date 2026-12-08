package tenant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	connect "connectrpc.com/connect/v2"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

type cachedTenantStatus struct {
	status    string
	reason    string
	expiresAt time.Time
}

func (s *Service) handleHAInvalidate(_ context.Context, msg ha.Message) {
	if msg.TenantID == "" {
		s.statusMu.Lock()
		clear(s.statusCache)
		s.statusMu.Unlock()
		return
	}
	id, err := uuid.Parse(msg.TenantID)
	if err != nil || id == uuid.Nil {
		return
	}
	s.InvalidateLocalStatus(id)
}

// InvalidateLocalStatus evicts tenantID from the in-process status cache.
func (s *Service) InvalidateLocalStatus(tenantID uuid.UUID) {
	if s == nil || tenantID == uuid.Nil {
		return
	}
	s.statusMu.Lock()
	delete(s.statusCache, tenantID)
	s.statusMu.Unlock()
}

// CheckStatus returns the lifecycle status and optional suspension reason for
// tenantID, satisfying iam.AuthConfig.TenantStatusChecker.
func (s *Service) CheckStatus(ctx context.Context, tenantID uuid.UUID) (status string, reason string, err error) {
	if s == nil || s.txManager == nil {
		return "", "", errors.New("tenant: service is not initialized")
	}
	if tenantID == uuid.Nil {
		return "", "", errcontract.NotFound("err.tenant.not_found")
	}

	now := s.nowFn()
	s.statusMu.RLock()
	cached, ok := s.statusCache[tenantID]
	s.statusMu.RUnlock()
	if ok && now.Before(cached.expiresAt) {
		return cached.status, cached.reason, nil
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	tc := txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        systemActorID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalSystem,
	}

	var row db.GetTenantStatusByIDRow
	err = s.txManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		row, qErr = db.New(tx).GetTenantStatusByID(ctx, tenantID)
		return qErr
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", "", errcontract.NotFound("err.tenant.not_found")
		}
		return "", "", err
	}

	resolvedStatus := row.Status
	resolvedReason := row.SuspensionReason.String
	if row.DeletedAt.Valid {
		resolvedStatus = StatusDeleted
	}

	s.statusMu.Lock()
	s.statusCache[tenantID] = cachedTenantStatus{
		status:    resolvedStatus,
		reason:    resolvedReason,
		expiresAt: now.Add(s.statusCacheTTL),
	}
	s.statusMu.Unlock()

	return resolvedStatus, resolvedReason, nil
}

// StatusGuardInterceptor enforces active tenant status for authenticated
// ConnectRPC requests carrying a TenantID, rejecting suspended/deleted tenants
// even when cached credentials/cookies have not yet expired.
func (s *Service) StatusGuardInterceptor() connect.ServerInterceptor {
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			p := iam.PrincipalFromContext(ctx)
			if p.Authenticated && p.TenantID != uuid.Nil {
				status, _, err := s.CheckStatus(ctx, p.TenantID)
				if err != nil {
					return errcontract.ToConnectError(ctx, err, s.logger)
				}
				if status != StatusActive {
					return errcontract.ToConnectError(ctx, errcontract.TenantSuspended("err.tenant.suspended"), s.logger)
				}
			}
			return next(ctx, spec, stream)
		}
	}
}

// StatusGuardMiddleware enforces active tenant status on HTTP handlers
// protected by iam.AuthMiddleware.
func (s *Service) StatusGuardMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := iam.PrincipalFromContext(r.Context())
		if p.Authenticated && p.TenantID != uuid.Nil {
			status, _, err := s.CheckStatus(r.Context(), p.TenantID)
			if err != nil {
				writeTenantHTTPError(r.Context(), w, err)
				return
			}
			if status != StatusActive {
				writeTenantHTTPError(r.Context(), w, errcontract.TenantSuspended("err.tenant.suspended"))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func writeTenantHTTPError(ctx context.Context, w http.ResponseWriter, err error) {
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	httpStatus := http.StatusInternalServerError
	code := "INTERNAL"
	i18nKey := "err.internal"

	var ce *errcontract.Error
	if errors.As(err, &ce) {
		code = ce.Code
		i18nKey = ce.I18nKey
		switch ce.ConnectCode {
		case connect.CodePermissionDenied:
			httpStatus = http.StatusForbidden
		case connect.CodeNotFound:
			httpStatus = http.StatusNotFound
		case connect.CodeUnauthenticated:
			httpStatus = http.StatusUnauthorized
		}
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(httpStatus)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"code":     code,
		"i18n_key": i18nKey,
		"trace_id": traceID,
	})
}
