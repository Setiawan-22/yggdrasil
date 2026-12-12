package iam

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/shell/v1/shellv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// AuthConfig configures ConnectRPC and HTTP authentication middleware.
type AuthConfig struct {
	TxManager           *txmanager.TxManager
	JWTSecret           []byte
	Logger              *slog.Logger
	PublicPaths         map[string]bool
	CSRFSafePaths       map[string]bool
	TenantStatusChecker func(ctx context.Context, tenantID uuid.UUID) (status string, reason string, err error)
	Now                 func() time.Time
}

func (c AuthConfig) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now().UTC()
}

func (c AuthConfig) logger() *slog.Logger {
	if c.Logger != nil {
		return c.Logger
	}
	return obs.NewLogger(nil, slog.LevelInfo)
}

func (c AuthConfig) isPublicProcedure(procedure string) bool {
	if procedure == iamv1connect.AuthServiceLoginProcedure ||
		procedure == iamv1connect.AuthServiceRefreshProcedure ||
		procedure == shellv1connect.ShellServiceGetPublicConfigProcedure {
		return true
	}
	return c.PublicPaths[procedure]
}

func (c AuthConfig) isPublicHTTPPath(path string) bool {
	if path == iamv1connect.AuthServiceLoginProcedure ||
		path == iamv1connect.AuthServiceRefreshProcedure ||
		path == shellv1connect.ShellServiceGetPublicConfigProcedure {
		return true
	}
	return c.PublicPaths[path]
}

func (c AuthConfig) isCSRFSafeProcedure(ctx context.Context, spec connect.Spec) bool {
	if info, ok := connecthttp.ServerInfoForContext(ctx); ok {
		m := info.HTTPMethod()
		if m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions {
			return true
		}
	}
	if spec.Procedure == iamv1connect.AuthServiceMeProcedure ||
		spec.Procedure == shellv1connect.ShellServiceGetManifestProcedure ||
		spec.Procedure == shellv1connect.ShellServiceGetPublicConfigProcedure {
		return true
	}
	if c.CSRFSafePaths[spec.Procedure] {
		return true
	}
	if md, ok := spec.Schema.(protoreflect.MethodDescriptor); ok {
		if opts, ok := md.Options().(*descriptorpb.MethodOptions); ok && opts != nil {
			if opts.GetIdempotencyLevel() == descriptorpb.MethodOptions_NO_SIDE_EFFECTS {
				return true
			}
		}
	}
	return false
}

func (c AuthConfig) isCSRFSafeHTTPRequest(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodTrace:
		return true
	}
	if r.URL.Path == iamv1connect.AuthServiceMeProcedure ||
		r.URL.Path == shellv1connect.ShellServiceGetManifestProcedure ||
		r.URL.Path == shellv1connect.ShellServiceGetPublicConfigProcedure {
		return true
	}
	return c.CSRFSafePaths[r.URL.Path]
}

// AuthInterceptor derives caller Principal exclusively from a verified Bearer JWT,
// verified opaque ygg_session cookie (with X-CSRF-Token verification on mutations),
// or verified API Key (Bearer ygg_...). Spoofed X-Tenant-Id/X-User-Id headers are ignored.
func AuthInterceptor(cfg AuthConfig) connect.ServerInterceptor {
	log := cfg.logger()
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) error {
			if cfg.isPublicProcedure(spec.Procedure) {
				return next(ctx, spec, stream)
			}

			// Reuse principal if AuthMiddleware already verified this HTTP request.
			if existing := PrincipalFromContext(ctx); existing.Authenticated {
				if existing.AuthMethod == AuthMethodSession && !cfg.isCSRFSafeProcedure(ctx, spec) {
					if err := verifyConnectCookieCSRF(ctx, cfg, existing.SessionID); err != nil {
						return errcontract.ToConnectError(ctx, err, log)
					}
				}
				return next(WithPrincipal(ctx, existing), spec, stream)
			}

			callInfo, ok := connect.CallInfoForServerContext(ctx)
			if !ok {
				return errcontract.ToConnectError(ctx, errcontract.Unauthenticated("err.iam.unauthenticated"), log)
			}

			reqHeader := callInfo.RequestHeader()
			creds := credentialInput{
				authHeader:   reqHeader.Get("Authorization"),
				cookieValues: reqHeader.Values("Cookie"),
				csrfHeader:   reqHeader.Get(CSRFHeaderName),
				requireCSRF:  !cfg.isCSRFSafeProcedure(ctx, spec),
			}

			p, err := authenticateCredentials(ctx, cfg, creds)
			if err != nil {
				return errcontract.ToConnectError(ctx, err, log)
			}
			if !p.Authenticated {
				return errcontract.ToConnectError(ctx, errcontract.Unauthenticated("err.iam.unauthenticated"), log)
			}

			return next(WithPrincipal(ctx, p), spec, stream)
		}
	}
}

// AuthMiddleware verifies HTTP request credentials using the same strict token/session/API-key
// rules as AuthInterceptor, never trusting X-Tenant-Id or X-User-Id headers.
func AuthMiddleware(cfg AuthConfig, next http.Handler) http.Handler {
	if next == nil {
		next = http.NotFoundHandler()
	}
	log := cfg.logger()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cfg.isPublicHTTPPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}

		creds := credentialInput{
			authHeader:   r.Header.Get("Authorization"),
			cookieValues: r.Header.Values("Cookie"),
			csrfHeader:   r.Header.Get(CSRFHeaderName),
			requireCSRF:  !cfg.isCSRFSafeHTTPRequest(r),
		}

		p, err := authenticateCredentials(r.Context(), cfg, creds)
		if err != nil {
			writeAuthHTTPError(w, r.Context(), err, log)
			return
		}
		if !p.Authenticated {
			writeAuthHTTPError(w, r.Context(), errcontract.Unauthenticated("err.iam.unauthenticated"), log)
			return
		}

		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
	})
}

type credentialInput struct {
	authHeader   string
	cookieValues []string
	csrfHeader   string
	requireCSRF  bool
}

func authenticateCredentials(ctx context.Context, cfg AuthConfig, creds credentialInput) (Principal, error) {
	var (
		p   Principal
		err error
	)
	if rawAuth := strings.TrimSpace(creds.authHeader); rawAuth != "" {
		bearer, ok := parseBearerToken(rawAuth)
		if !ok {
			return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
		}
		if strings.HasPrefix(bearer, APIKeyPrefix) {
			p, err = authenticateAPIKey(ctx, cfg, bearer)
		} else {
			p, err = authenticateJWT(ctx, cfg, bearer)
		}
		if err != nil {
			return Principal{}, err
		}
		if err := enforceActiveTenantStatus(ctx, cfg, p); err != nil {
			return Principal{}, err
		}
		return p, nil
	}

	sessionCookie := extractCookieValue(creds.cookieValues, SessionCookieName)
	if sessionCookie == "" {
		return Principal{}, nil
	}
	csrfCookie := extractCookieValue(creds.cookieValues, CSRFCookieName)

	var expectedCSRFHash string
	p, expectedCSRFHash, err = authenticateSession(ctx, cfg, sessionCookie)
	if err != nil {
		return Principal{}, err
	}

	if creds.requireCSRF {
		if err := validateCSRF(creds.csrfHeader, csrfCookie, expectedCSRFHash); err != nil {
			return Principal{}, err
		}
	}
	if err := enforceActiveTenantStatus(ctx, cfg, p); err != nil {
		return Principal{}, err
	}

	return p, nil
}

func enforceActiveTenantStatus(ctx context.Context, cfg AuthConfig, p Principal) error {
	if cfg.TenantStatusChecker == nil || !p.Authenticated || p.TenantID == uuid.Nil || p.PrincipalType == txmanager.PrincipalSystem {
		return nil
	}
	status, reason, err := cfg.TenantStatusChecker(ctx, p.TenantID)
	if err != nil {
		return err
	}
	if status == "suspended" {
		out := errcontract.TenantSuspended("err.tenant.suspended")
		if strings.TrimSpace(reason) != "" {
			out = out.WithParams(map[string]string{"reason": strings.TrimSpace(reason)})
		}
		return out
	}
	if status != "active" {
		return errcontract.Unauthenticated("err.iam.tenant_access_denied")
	}
	return nil
}

func parseBearerToken(header string) (string, bool) {
	const prefix = "Bearer "
	if len(header) <= len(prefix) || !strings.EqualFold(header[:len(prefix)], prefix) {
		return "", false
	}
	tok := strings.TrimSpace(header[len(prefix):])
	if tok == "" {
		return "", false
	}
	return tok, true
}

func extractCookieValue(cookieHeaders []string, name string) string {
	if len(cookieHeaders) == 0 {
		return ""
	}
	req := http.Request{Header: http.Header{"Cookie": cookieHeaders}}
	c, err := req.Cookie(name)
	if err != nil {
		return ""
	}
	return c.Value
}

func authenticateJWT(ctx context.Context, cfg AuthConfig, rawJWT string) (Principal, error) {
	claims, err := VerifyJWT(rawJWT, cfg.JWTSecret, cfg.now())
	if err != nil {
		return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated").WithCause(err)
	}

	pt := txmanager.PrincipalType(claims.Pt)
	if !pt.Valid() {
		return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}

	var userID uuid.UUID
	if pt != txmanager.PrincipalSystem || claims.Sub != "kernel" {
		parsed, err := uuid.Parse(claims.Sub)
		if err != nil || parsed == uuid.Nil {
			return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
		}
		userID = parsed
	}

	tenantID, ok := parseOptionalUUID(claims.Tid)
	if !ok {
		return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	orgUnitID, ok := parseOptionalUUID(claims.Oid)
	if !ok {
		return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	membershipID, ok := parseOptionalUUID(claims.Mid)
	if !ok {
		return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	sessionID, ok := parseOptionalUUID(claims.Sid)
	if !ok {
		return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if cfg.TxManager != nil && sessionID != uuid.Nil {
		traceID := resolveContextTraceID(ctx)
		now := cfg.now()
		if err := cfg.TxManager.WithinSystemTx(ctx, traceID, userID, func(tx pgx.Tx) error {
			q := db.New(tx)
			sess, sErr := q.GetSessionByID(ctx, sessionID)
			if sErr != nil {
				if errors.Is(sErr, pgx.ErrNoRows) {
					return errcontract.Unauthenticated("err.iam.session_revoked")
				}
				return sErr
			}
			if sess.RevokedAt.Valid || !sess.ExpiresAt.Valid || !sess.ExpiresAt.Time.After(now) {
				return errcontract.Unauthenticated("err.iam.session_revoked")
			}
			if sess.ImpersonatedByUserID.Valid && (!sess.ImpersonationExpiresAt.Valid || !sess.ImpersonationExpiresAt.Time.After(now)) {
				_ = q.RevokeSession(ctx, sess.ID)
				return errcontract.Unauthenticated("err.iam.impersonation_expired")
			}
			return nil
		}); err != nil {
			return Principal{}, err
		}
	}
	impersonatedBy, ok := parseOptionalUUID(claims.ImpBy)
	if !ok {
		return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	var impExpiresAt time.Time
	if impersonatedBy != uuid.Nil {
		if claims.ImpExp <= 0 || cfg.now().Unix() >= claims.ImpExp {
			return Principal{}, errcontract.Unauthenticated("err.iam.impersonation_expired")
		}
		impExpiresAt = time.Unix(claims.ImpExp, 0).UTC()
	}

	return Principal{
		UserID:                 userID,
		TenantID:               tenantID,
		OrgUnitID:              orgUnitID,
		MembershipID:           membershipID,
		SessionID:              sessionID,
		PrincipalType:          pt,
		Roles:                  normalizeUniqueStrings(claims.Roles),
		Authenticated:          true,
		AuthMethod:             AuthMethodJWT,
		ImpersonatedByUserID:   impersonatedBy,
		ImpersonatedByEmail:    claims.ImpEmail,
		ImpersonationReason:    claims.ImpReason,
		ImpersonationExpiresAt: impExpiresAt,
	}, nil
}

func parseOptionalUUID(raw string) (uuid.UUID, bool) {
	if raw == "" {
		return uuid.Nil, true
	}
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, false
	}
	return id, true
}

func authenticateSession(ctx context.Context, cfg AuthConfig, rawSessionToken string) (Principal, string, error) {
	if cfg.TxManager == nil {
		return Principal{}, "", errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	traceID := resolveContextTraceID(ctx)
	tokenHash := HashToken(rawSessionToken)

	var (
		principal        Principal
		expectedCSRFHash string
	)

	err := cfg.TxManager.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		sess, err := q.GetSessionByTokenHash(ctx, tokenHash)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.Unauthenticated("err.iam.unauthenticated")
			}
			return err
		}

		now := cfg.now()
		var (
			impByID    uuid.UUID
			impByEmail string
			impReason  string
			impExpTime time.Time
		)
		if sess.ImpersonatedByUserID.Valid {
			if !sess.ImpersonationExpiresAt.Valid || !sess.ImpersonationExpiresAt.Time.After(now) {
				_ = q.RevokeSession(ctx, sess.ID)
				return errcontract.Unauthenticated("err.iam.impersonation_expired")
			}
			impByID = sess.ImpersonatedByUserID.UUID
			impReason = sess.ImpersonationReason.String
			impExpTime = sess.ImpersonationExpiresAt.Time.UTC()
			if actor, aErr := q.GetUserByID(ctx, impByID); aErr == nil {
				impByEmail = actor.Email
			}
		}

		user, err := q.GetUserByID(ctx, sess.UserID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.Unauthenticated("err.iam.unauthenticated")
			}
			return err
		}
		if !user.IsActive {
			return errcontract.Unauthenticated("err.iam.account_inactive")
		}

		memberships, err := queryUserMemberships(ctx, tx, sess.UserID)
		if err != nil {
			return err
		}

		var (
			tenantID     uuid.UUID
			orgUnitID    uuid.UUID
			membershipID uuid.UUID
			roles        []string
		)
		if sess.ActiveTenantID.Valid {
			matched, ok := findActiveMembershipByTenant(memberships, sess.ActiveTenantID.UUID)
			if !ok {
				return errcontract.Unauthenticated("err.iam.tenant_access_denied")
			}
			tenantID = matched.TenantID
			membershipID = matched.MembershipID
			roles = matched.Roles
			if sess.ActiveOrgUnitID.Valid {
				orgUnitID = sess.ActiveOrgUnitID.UUID
			} else if matched.DefaultOrgUnitID.Valid {
				orgUnitID = matched.DefaultOrgUnitID.UUID
			}
		}

		if err := q.TouchSessionLastSeen(ctx, sess.ID); err != nil {
			return err
		}

		if sess.CsrfTokenHash.Valid {
			expectedCSRFHash = sess.CsrfTokenHash.String
		}

		principal = Principal{
			UserID:                 user.ID,
			TenantID:               tenantID,
			OrgUnitID:              orgUnitID,
			MembershipID:           membershipID,
			SessionID:              sess.ID,
			PrincipalType:          txmanager.PrincipalUser,
			Roles:                  normalizeUniqueStrings(roles),
			Authenticated:          true,
			AuthMethod:             AuthMethodSession,
			ImpersonatedByUserID:   impByID,
			ImpersonatedByEmail:    impByEmail,
			ImpersonationReason:    impReason,
			ImpersonationExpiresAt: impExpTime,
		}
		return nil
	})
	if err != nil {
		return Principal{}, "", err
	}

	return principal, expectedCSRFHash, nil
}

func authenticateAPIKey(ctx context.Context, cfg AuthConfig, rawKey string) (Principal, error) {
	if cfg.TxManager == nil {
		return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	traceID := resolveContextTraceID(ctx)
	keyHash := HashToken(rawKey)
	now := cfg.now()

	var (
		apiKeyID             uuid.UUID
		tenantID             uuid.UUID
		serviceAccountID     uuid.UUID
		serviceAccountActive bool
		roles                []string
		scopes               []string
		expiresAt            pgtype.Timestamptz
		revokedAt            pgtype.Timestamptz
	)

	err := cfg.TxManager.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
		row := tx.QueryRow(ctx,
			`SELECT api_key_id, tenant_id, service_account_id, service_account_active, roles, scopes, expires_at, revoked_at
			 FROM core.lookup_api_key_by_hash($1)`,
			keyHash,
		)
		return row.Scan(
			&apiKeyID,
			&tenantID,
			&serviceAccountID,
			&serviceAccountActive,
			&roles,
			&scopes,
			&expiresAt,
			&revokedAt,
		)
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
		}
		return Principal{}, err
	}

	if revokedAt.Valid || !serviceAccountActive {
		return Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if expiresAt.Valid && !expiresAt.Time.After(now) {
		return Principal{}, errcontract.Unauthenticated("err.iam.token_expired")
	}

	// Verify tenant status and update last_used_at under tenant-scoped RLS.
	err = cfg.TxManager.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        serviceAccountID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalServiceAccount,
	}, func(tx pgx.Tx) error {
		q := db.New(tx)
		tenant, err := q.GetTenantByID(ctx, tenantID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.Unauthenticated("err.iam.tenant_access_denied")
			}
			return err
		}
		if tenant.Status == "suspended" {
			return errcontract.TenantSuspended("err.tenant.suspended")
		}
		if tenant.Status != "active" {
			return errcontract.Unauthenticated("err.iam.tenant_access_denied")
		}
		return q.TouchAPIKeyLastUsed(ctx, apiKeyID)
	})
	if err != nil {
		return Principal{}, err
	}

	return Principal{
		UserID:        serviceAccountID,
		TenantID:      tenantID,
		PrincipalType: txmanager.PrincipalServiceAccount,
		Roles:         normalizeUniqueStrings(roles),
		Scopes:        normalizeUniqueStrings(scopes),
		Authenticated: true,
		AuthMethod:    AuthMethodAPIKey,
	}, nil
}

func verifyConnectCookieCSRF(ctx context.Context, cfg AuthConfig, sessionID uuid.UUID) error {
	callInfo, ok := connect.CallInfoForServerContext(ctx)
	if !ok || sessionID == uuid.Nil || cfg.TxManager == nil {
		return errcontract.PermissionDenied("err.iam.csrf_invalid")
	}
	reqHeader := callInfo.RequestHeader()
	csrfHeader := reqHeader.Get(CSRFHeaderName)
	csrfCookie := extractCookieValue(reqHeader.Values("Cookie"), CSRFCookieName)

	var expectedHash string
	err := cfg.TxManager.WithinSystemTx(ctx, resolveContextTraceID(ctx), uuid.Nil, func(tx pgx.Tx) error {
		var h pgtype.Text
		err := tx.QueryRow(ctx,
			`SELECT csrf_token_hash FROM core.sessions WHERE id = $1 AND revoked_at IS NULL AND expires_at > now()`,
			sessionID,
		).Scan(&h)
		if err != nil {
			return err
		}
		if h.Valid {
			expectedHash = h.String
		}
		return nil
	})
	if err != nil {
		return errcontract.PermissionDenied("err.iam.csrf_invalid")
	}
	return validateCSRF(csrfHeader, csrfCookie, expectedHash)
}

func validateCSRF(csrfHeader, csrfCookie, expectedHash string) error {
	if csrfHeader == "" || expectedHash == "" {
		return errcontract.PermissionDenied("err.iam.csrf_invalid")
	}
	if csrfCookie != "" && subtle.ConstantTimeCompare([]byte(csrfHeader), []byte(csrfCookie)) != 1 {
		return errcontract.PermissionDenied("err.iam.csrf_invalid")
	}
	actualHash := HashToken(csrfHeader)
	if subtle.ConstantTimeCompare([]byte(actualHash), []byte(expectedHash)) != 1 {
		return errcontract.PermissionDenied("err.iam.csrf_invalid")
	}
	return nil
}

func resolveContextTraceID(ctx context.Context) string {
	if tid := obs.TraceIDFromContext(ctx); obs.IsSafeTraceID(tid) {
		return tid
	}
	return obs.ResolveTraceID("", "")
}

type httpErrorPayload struct {
	Code    string `json:"code"`
	I18nKey string `json:"i18n_key"`
	TraceID string `json:"trace_id,omitempty"`
}

func writeAuthHTTPError(w http.ResponseWriter, ctx context.Context, err error, logger *slog.Logger) {
	traceID := obs.TraceIDFromContext(ctx)
	status := http.StatusUnauthorized
	code := "UNAUTHENTICATED"
	i18nKey := "err.iam.unauthenticated"

	var ce *errcontract.Error
	if errors.As(err, &ce) {
		code = ce.Code
		i18nKey = ce.I18nKey
		switch ce.ConnectCode {
		case connect.CodePermissionDenied:
			status = http.StatusForbidden
		case connect.CodeUnauthenticated:
			status = http.StatusUnauthorized
		default:
			status = http.StatusInternalServerError
		}
	} else {
		status = http.StatusInternalServerError
		code = "INTERNAL_ERROR"
		i18nKey = "err.system.internal"
		logger.ErrorContext(ctx, "auth middleware internal error", "trace_id", traceID, "error", err)
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(httpErrorPayload{
		Code:    code,
		I18nKey: i18nKey,
		TraceID: traceID,
	})
}
