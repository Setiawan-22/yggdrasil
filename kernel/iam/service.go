package iam

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"
)

const (
	defaultAccessTokenTTL = 15 * time.Minute
	defaultSessionTTL     = 7 * 24 * time.Hour
)

var dummyHashOnce = sync.OnceValue(func() string {
	h, err := HashPassword("yggdrasil-timing-guard-placeholder")
	if err != nil {
		return "$argon2id$v=19$m=65536,t=3,p=2$AAAAAAAAAAAAAAAAAAAAAA$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"
	}
	return h
})

// AuthServiceConfig configures the ConnectRPC AuthService handler.
type AuthServiceConfig struct {
	TxManager      *txmanager.TxManager
	Cedar          *CedarEngine
	JWTSecret      []byte
	AccessTokenTTL time.Duration
	SessionTTL     time.Duration
	SecureCookies  bool
	Validator      protovalidate.Validator
	Logger         *slog.Logger
	Now            func() time.Time
}

// AuthService implements iamv1connect.AuthServiceHandler.
type AuthService struct {
	txManager      *txmanager.TxManager
	cedar          *CedarEngine
	jwtSecret      []byte
	accessTokenTTL time.Duration
	sessionTTL     time.Duration
	secureCookies  bool
	validator      protovalidate.Validator
	logger         *slog.Logger
	nowFn          func() time.Time
}

// NewAuthService constructs a validated AuthService handler.
func NewAuthService(cfg AuthServiceConfig) (*AuthService, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("iam: txmanager is required")
	}
	if len(cfg.JWTSecret) < minJWTSecretLen {
		return nil, ErrInvalidJWTSecret
	}

	cedarEng := cfg.Cedar
	if cedarEng == nil {
		var err error
		cedarEng, err = NewCedarEngine(DefaultCorePolicies(), WithCoreSchema())
		if err != nil {
			return nil, fmt.Errorf("iam: initialize default cedar engine: %w", err)
		}
	}

	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, fmt.Errorf("iam: initialize protovalidate: %w", err)
		}
	}

	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	accessTTL := cfg.AccessTokenTTL
	if accessTTL <= 0 {
		accessTTL = defaultAccessTokenTTL
	}
	sessionTTL := cfg.SessionTTL
	if sessionTTL <= 0 {
		sessionTTL = defaultSessionTTL
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}

	secretCopy := make([]byte, len(cfg.JWTSecret))
	copy(secretCopy, cfg.JWTSecret)

	return &AuthService{
		txManager:      cfg.TxManager,
		cedar:          cedarEng,
		jwtSecret:      secretCopy,
		accessTokenTTL: accessTTL,
		sessionTTL:     sessionTTL,
		secureCookies:  cfg.SecureCookies,
		validator:      validator,
		logger:         logger,
		nowFn:          nowFn,
	}, nil
}

// Login authenticates an email/password credential, persists a session in core.sessions,
// sets HttpOnly/SameSite=Lax session cookies, and returns a short-lived JWT plus memberships.
func (s *AuthService) Login(ctx context.Context, req *iamv1.LoginRequest) (*iamv1.LoginResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	traceID := resolveContextTraceID(ctx)
	now := s.nowFn().UTC()
	userAgent, clientIP := extractClientMeta(ctx)

	var (
		user           db.CoreUser
		memberships    []userMembership
		activeSelected *userMembership
		sessionID      uuid.UUID
		rawSessionTok  string
		rawRefreshTok  string
		rawCSRFTok     string
	)

	err := s.txManager.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		u, err := q.GetUserByEmail(ctx, req.GetEmail())
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				// Perform dummy Argon2id work to equalize timing for unknown emails.
				_, _ = VerifyPassword(req.GetPassword(), dummyHashOnce())
				return errcontract.Unauthenticated("err.iam.invalid_credentials")
			}
			return err
		}

		ok, err := VerifyPassword(req.GetPassword(), u.PasswordHash)
		if err != nil || !ok {
			return errcontract.Unauthenticated("err.iam.invalid_credentials")
		}
		if !u.IsActive {
			return errcontract.Unauthenticated("err.iam.account_inactive")
		}

		allMemberships, err := queryUserMemberships(ctx, tx, u.ID)
		if err != nil {
			return err
		}

		var picked *userMembership
		if slug := req.GetTenantSlug(); slug != "" {
			for i := range allMemberships {
				m := &allMemberships[i]
				if strings.EqualFold(m.TenantSlug, slug) && m.Status == "active" && m.TenantStatus == "active" {
					picked = m
					break
				}
			}
			if picked == nil {
				return errcontract.PermissionDenied("err.iam.tenant_access_denied")
			}
		} else {
			for i := range allMemberships {
				m := &allMemberships[i]
				if m.Status == "active" && m.TenantStatus == "active" {
					picked = m
					break
				}
			}
		}

		sid, err := uuid.NewV7()
		if err != nil {
			return fmt.Errorf("iam: generate session id: %w", err)
		}
		sessTok, err := NewSessionToken()
		if err != nil {
			return err
		}
		refTok, err := NewRefreshToken()
		if err != nil {
			return err
		}
		csrfTok, err := NewCSRFToken()
		if err != nil {
			return err
		}

		var activeTenantID, activeOrgUnitID uuid.NullUUID
		if picked != nil {
			activeTenantID = uuid.NullUUID{UUID: picked.TenantID, Valid: true}
			activeOrgUnitID = picked.DefaultOrgUnitID
		}

		if _, err := q.CreateSession(ctx, db.CreateSessionParams{
			ID:               sid,
			UserID:           u.ID,
			ActiveTenantID:   activeTenantID,
			ActiveOrgUnitID:  activeOrgUnitID,
			TokenHash:        HashToken(sessTok),
			RefreshTokenHash: pgtype.Text{String: HashToken(refTok), Valid: true},
			CsrfTokenHash:    pgtype.Text{String: HashToken(csrfTok), Valid: true},
			UserAgent:        pgtype.Text{String: userAgent, Valid: userAgent != ""},
			IpAddress:        clientIP,
			ExpiresAt:        pgtype.Timestamptz{Time: now.Add(s.sessionTTL), Valid: true},
		}); err != nil {
			return err
		}

		if err := q.UpdateUserLastLogin(ctx, u.ID); err != nil {
			return err
		}

		user = u
		memberships = allMemberships
		activeSelected = picked
		sessionID = sid
		rawSessionTok = sessTok
		rawRefreshTok = refTok
		rawCSRFTok = csrfTok
		return nil
	})
	if err != nil {
		return nil, err
	}

	var tenantID, orgUnitID, membershipID uuid.UUID
	var roles []string
	if activeSelected != nil {
		tenantID = activeSelected.TenantID
		membershipID = activeSelected.MembershipID
		roles = normalizeUniqueStrings(activeSelected.Roles)
		if activeSelected.DefaultOrgUnitID.Valid {
			orgUnitID = activeSelected.DefaultOrgUnitID.UUID
		}
	}

	accessToken, expiresAt, err := s.mintAccessToken(user.ID, tenantID, orgUnitID, membershipID, sessionID, txmanager.PrincipalUser, roles, now)
	if err != nil {
		return nil, err
	}

	s.setSessionCookieHeaders(ctx, rawSessionTok, rawCSRFTok)

	return &iamv1.LoginResponse{
		AccessToken:  accessToken,
		RefreshToken: rawRefreshTok,
		ExpiresAt:    timestamppb.New(expiresAt),
		CsrfToken:    rawCSRFTok,
		Principal:    buildPrincipalInfo(user, txmanager.PrincipalUser, tenantID, orgUnitID, membershipID, roles),
		Memberships:  toMembershipSummaries(memberships),
	}, nil
}

// Logout revokes the caller's session in core.sessions and clears session cookies.
func (s *AuthService) Logout(ctx context.Context, req *iamv1.LogoutRequest) (*iamv1.LogoutResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p := PrincipalFromContext(ctx)
	if !p.Authenticated {
		return nil, errcontract.Unauthenticated("err.iam.unauthenticated")
	}

	resUID, ents := principalSelfResource(p)
	if err := Authorize(ctx, s.cedar, "iam.logout", resUID, ents); err != nil {
		return nil, err
	}

	if p.SessionID != uuid.Nil {
		traceID := resolveContextTraceID(ctx)
		err := s.txManager.WithinSystemTx(ctx, traceID, p.UserID, func(tx pgx.Tx) error {
			return db.New(tx).RevokeSession(ctx, p.SessionID)
		})
		if err != nil {
			return nil, err
		}
	}

	s.clearSessionCookieHeaders(ctx)
	return &iamv1.LogoutResponse{}, nil
}

// Refresh validates a refresh token, rotates session/refresh/CSRF tokens atomically,
// and mints a fresh short-lived JWT.
func (s *AuthService) Refresh(ctx context.Context, req *iamv1.RefreshRequest) (*iamv1.RefreshResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	rawRefresh := strings.TrimSpace(req.GetRefreshToken())
	if rawRefresh == "" {
		return nil, errcontract.Unauthenticated("err.iam.unauthenticated")
	}

	traceID := resolveContextTraceID(ctx)
	now := s.nowFn().UTC()

	var (
		user          db.CoreUser
		sessionID     uuid.UUID
		tenantID      uuid.UUID
		orgUnitID     uuid.UUID
		membershipID  uuid.UUID
		roles         []string
		rawSessionTok string
		rawRefreshTok string
		rawCSRFTok    string
	)

	err := s.txManager.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		sess, err := q.GetSessionByRefreshTokenHash(ctx, pgtype.Text{
			String: HashToken(rawRefresh),
			Valid:  true,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.Unauthenticated("err.iam.invalid_refresh_token")
			}
			return err
		}

		u, err := q.GetUserByID(ctx, sess.UserID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.Unauthenticated("err.iam.unauthenticated")
			}
			return err
		}
		if !u.IsActive {
			return errcontract.Unauthenticated("err.iam.account_inactive")
		}

		memberships, err := queryUserMemberships(ctx, tx, u.ID)
		if err != nil {
			return err
		}
		if sess.ActiveTenantID.Valid {
			matched, ok := findActiveMembershipByTenant(memberships, sess.ActiveTenantID.UUID)
			if !ok {
				return errcontract.Unauthenticated("err.iam.tenant_access_denied")
			}
			tenantID = matched.TenantID
			membershipID = matched.MembershipID
			roles = normalizeUniqueStrings(matched.Roles)
			if sess.ActiveOrgUnitID.Valid {
				orgUnitID = sess.ActiveOrgUnitID.UUID
			} else if matched.DefaultOrgUnitID.Valid {
				orgUnitID = matched.DefaultOrgUnitID.UUID
			}
		}

		nextSessTok, err := NewSessionToken()
		if err != nil {
			return err
		}
		nextRefTok, err := NewRefreshToken()
		if err != nil {
			return err
		}
		nextCSRFTok, err := NewCSRFToken()
		if err != nil {
			return err
		}

		if _, err := q.RotateSessionTokens(ctx, db.RotateSessionTokensParams{
			ID:               sess.ID,
			TokenHash:        HashToken(nextSessTok),
			RefreshTokenHash: pgtype.Text{String: HashToken(nextRefTok), Valid: true},
			CsrfTokenHash:    pgtype.Text{String: HashToken(nextCSRFTok), Valid: true},
			ExpiresAt:        pgtype.Timestamptz{Time: now.Add(s.sessionTTL), Valid: true},
		}); err != nil {
			return err
		}

		user = u
		sessionID = sess.ID
		rawSessionTok = nextSessTok
		rawRefreshTok = nextRefTok
		rawCSRFTok = nextCSRFTok
		return nil
	})
	if err != nil {
		return nil, err
	}

	accessToken, expiresAt, err := s.mintAccessToken(user.ID, tenantID, orgUnitID, membershipID, sessionID, txmanager.PrincipalUser, roles, now)
	if err != nil {
		return nil, err
	}

	s.setSessionCookieHeaders(ctx, rawSessionTok, rawCSRFTok)

	return &iamv1.RefreshResponse{
		AccessToken:  accessToken,
		RefreshToken: rawRefreshTok,
		ExpiresAt:    timestamppb.New(expiresAt),
		CsrfToken:    rawCSRFTok,
		Principal:    buildPrincipalInfo(user, txmanager.PrincipalUser, tenantID, orgUnitID, membershipID, roles),
	}, nil
}

// SwitchTenantBranch changes the caller's active tenant and optional org unit after
// enforcing Cedar authorization, active tenant membership, and RLS-scoped org_unit ownership.
func (s *AuthService) SwitchTenantBranch(ctx context.Context, req *iamv1.SwitchTenantBranchRequest) (*iamv1.SwitchTenantBranchResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p := PrincipalFromContext(ctx)
	if !p.Authenticated {
		return nil, errcontract.Unauthenticated("err.iam.unauthenticated")
	}

	targetTenantID, err := uuid.Parse(req.GetTenantId())
	if err != nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}

	var requestedOrgUnitID uuid.UUID
	if req.GetOrgUnitId() != "" {
		parsedOU, err := uuid.Parse(req.GetOrgUnitId())
		if err != nil {
			return nil, errcontract.ValidationFailed("err.validation.failed")
		}
		requestedOrgUnitID = parsedOU
	}

	tenantUID := cedar.NewEntityUID("Ygg::Tenant", cedar.String(targetTenantID.String()))
	ents := cedar.EntityMap{tenantUID: NewTenantEntity(targetTenantID, "active")}
	if err := Authorize(ctx, s.cedar, "iam.switch_tenant", tenantUID, ents); err != nil {
		return nil, err
	}

	traceID := resolveContextTraceID(ctx)
	now := s.nowFn().UTC()

	var (
		user    db.CoreUser
		matched userMembership
	)

	err = s.txManager.WithinSystemTx(ctx, traceID, p.UserID, func(tx pgx.Tx) error {
		q := db.New(tx)
		u, err := q.GetUserByID(ctx, p.UserID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.Unauthenticated("err.iam.unauthenticated")
			}
			return err
		}
		if !u.IsActive {
			return errcontract.Unauthenticated("err.iam.account_inactive")
		}

		memberships, err := queryUserMemberships(ctx, tx, p.UserID)
		if err != nil {
			return err
		}
		m, ok := findActiveMembershipByTenant(memberships, targetTenantID)
		if !ok {
			return errcontract.PermissionDenied("err.iam.tenant_access_denied")
		}

		user = u
		matched = m
		return nil
	})
	if err != nil {
		return nil, err
	}

	resolvedOrgUnitID := uuid.Nil
	if matched.DefaultOrgUnitID.Valid && !canSwitchAcrossBranches(matched.Roles) {
		if requestedOrgUnitID != uuid.Nil && requestedOrgUnitID != matched.DefaultOrgUnitID.UUID {
			return nil, errcontract.PermissionDenied("err.iam.branch_access_denied")
		}
		resolvedOrgUnitID = matched.DefaultOrgUnitID.UUID
	} else if requestedOrgUnitID != uuid.Nil {
		// Verify the requested org unit belongs to targetTenantID under PostgreSQL RLS.
		err = s.txManager.WithinTx(ctx, txmanager.TxContext{
			TenantID:      targetTenantID,
			UserID:        p.UserID,
			TraceID:       traceID,
			PrincipalType: p.PrincipalType,
		}, func(tx pgx.Tx) error {
			if _, err := db.New(tx).GetOrgUnitByID(ctx, requestedOrgUnitID); err != nil {
				if errors.Is(err, pgx.ErrNoRows) {
					return errcontract.NotFound("err.iam.org_unit_not_found")
				}
				return err
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		resolvedOrgUnitID = requestedOrgUnitID
	} else if matched.DefaultOrgUnitID.Valid {
		resolvedOrgUnitID = matched.DefaultOrgUnitID.UUID
	}

	if p.SessionID != uuid.Nil {
		err = s.txManager.WithinSystemTx(ctx, traceID, p.UserID, func(tx pgx.Tx) error {
			_, err := db.New(tx).UpdateSessionTenantBranch(ctx, db.UpdateSessionTenantBranchParams{
				ID:              p.SessionID,
				ActiveTenantID:  uuid.NullUUID{UUID: targetTenantID, Valid: true},
				ActiveOrgUnitID: uuid.NullUUID{UUID: resolvedOrgUnitID, Valid: resolvedOrgUnitID != uuid.Nil},
			})
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.Unauthenticated("err.iam.unauthenticated")
			}
			return err
		})
		if err != nil {
			return nil, err
		}
	}

	roles := normalizeUniqueStrings(matched.Roles)
	accessToken, expiresAt, err := s.mintAccessToken(user.ID, targetTenantID, resolvedOrgUnitID, matched.MembershipID, p.SessionID, p.PrincipalType, roles, now)
	if err != nil {
		return nil, err
	}

	return &iamv1.SwitchTenantBranchResponse{
		AccessToken: accessToken,
		ExpiresAt:   timestamppb.New(expiresAt),
		Principal:   buildPrincipalInfo(user, p.PrincipalType, targetTenantID, resolvedOrgUnitID, matched.MembershipID, roles),
	}, nil
}

// Me returns the authenticated caller's profile and active tenant memberships after Cedar authorization.
func (s *AuthService) Me(ctx context.Context, req *iamv1.MeRequest) (*iamv1.MeResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := s.validator.Validate(req); err != nil {
		return nil, err
	}

	p := PrincipalFromContext(ctx)
	if !p.Authenticated {
		return nil, errcontract.Unauthenticated("err.iam.unauthenticated")
	}

	resUID, ents := principalSelfResource(p)
	if err := Authorize(ctx, s.cedar, "iam.me", resUID, ents); err != nil {
		return nil, err
	}

	if p.PrincipalType != txmanager.PrincipalUser {
		return &iamv1.MeResponse{
			Principal: &iamv1.PrincipalInfo{
				UserId:          uuidOrEmpty(p.UserID),
				PrincipalType:   string(p.PrincipalType),
				ActiveTenantId:  uuidOrEmpty(p.TenantID),
				ActiveOrgUnitId: uuidOrEmpty(p.OrgUnitID),
				MembershipId:    uuidOrEmpty(p.MembershipID),
				Roles:           normalizeUniqueStrings(p.Roles),
			},
		}, nil
	}

	traceID := resolveContextTraceID(ctx)
	var (
		user        db.CoreUser
		memberships []userMembership
	)
	err := s.txManager.WithinSystemTx(ctx, traceID, p.UserID, func(tx pgx.Tx) error {
		u, err := db.New(tx).GetUserByID(ctx, p.UserID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return errcontract.Unauthenticated("err.iam.unauthenticated")
			}
			return err
		}
		if !u.IsActive {
			return errcontract.Unauthenticated("err.iam.account_inactive")
		}

		ms, err := queryUserMemberships(ctx, tx, p.UserID)
		if err != nil {
			return err
		}
		user = u
		memberships = ms
		return nil
	})
	if err != nil {
		return nil, err
	}

	return &iamv1.MeResponse{
		Principal:   buildPrincipalInfo(user, p.PrincipalType, p.TenantID, p.OrgUnitID, p.MembershipID, p.Roles),
		Memberships: toMembershipSummaries(memberships),
	}, nil
}

func (s *AuthService) mintAccessToken(
	userID, tenantID, orgUnitID, membershipID, sessionID uuid.UUID,
	pt txmanager.PrincipalType,
	roles []string,
	now time.Time,
) (string, time.Time, error) {
	jti, err := uuid.NewV7()
	if err != nil {
		return "", time.Time{}, fmt.Errorf("iam: generate jti: %w", err)
	}
	expiresAt := now.Add(s.accessTokenTTL)
	claims := JWTClaims{
		Sub:   userID.String(),
		Tid:   uuidOrEmpty(tenantID),
		Oid:   uuidOrEmpty(orgUnitID),
		Mid:   uuidOrEmpty(membershipID),
		Sid:   uuidOrEmpty(sessionID),
		Pt:    string(pt),
		Roles: normalizeUniqueStrings(roles),
		Jti:   jti.String(),
		Iat:   now.Unix(),
		Exp:   expiresAt.Unix(),
	}
	tok, err := SignJWT(claims, s.jwtSecret)
	if err != nil {
		return "", time.Time{}, err
	}
	return tok, expiresAt, nil
}

func (s *AuthService) setSessionCookieHeaders(ctx context.Context, sessionToken, csrfToken string) {
	callInfo, ok := connect.CallInfoForServerContext(ctx)
	if !ok {
		return
	}
	maxAge := int(s.sessionTTL.Seconds())
	if maxAge <= 0 {
		maxAge = int(defaultSessionTTL.Seconds())
	}
	respHdr := callInfo.ResponseHeader()
	respHdr.Add("Set-Cookie", NewSessionCookie(sessionToken, maxAge, s.secureCookies).String())
	respHdr.Add("Set-Cookie", NewCSRFCookie(csrfToken, maxAge, s.secureCookies).String())
}

func (s *AuthService) clearSessionCookieHeaders(ctx context.Context) {
	callInfo, ok := connect.CallInfoForServerContext(ctx)
	if !ok {
		return
	}
	sCookie := NewSessionCookie("", -1, s.secureCookies)
	sCookie.Expires = time.Unix(0, 0).UTC()
	cCookie := NewCSRFCookie("", -1, s.secureCookies)
	cCookie.Expires = time.Unix(0, 0).UTC()
	respHdr := callInfo.ResponseHeader()
	respHdr.Add("Set-Cookie", sCookie.String())
	respHdr.Add("Set-Cookie", cCookie.String())
}

type userMembership struct {
	MembershipID     uuid.UUID
	TenantID         uuid.UUID
	TenantSlug       string
	TenantName       string
	TenantStatus     string
	ThemeTokens      []byte
	DefaultOrgUnitID uuid.NullUUID
	Roles            []string
	Status           string
}

func queryUserMemberships(ctx context.Context, tx pgx.Tx, userID uuid.UUID) ([]userMembership, error) {
	rows, err := tx.Query(ctx,
		`SELECT membership_id, tenant_id, tenant_slug, tenant_name, tenant_status, theme_tokens, default_org_unit_id, roles, status
		 FROM core.get_user_memberships($1)`,
		userID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []userMembership
	for rows.Next() {
		var m userMembership
		if err := rows.Scan(
			&m.MembershipID,
			&m.TenantID,
			&m.TenantSlug,
			&m.TenantName,
			&m.TenantStatus,
			&m.ThemeTokens,
			&m.DefaultOrgUnitID,
			&m.Roles,
			&m.Status,
		); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func findActiveMembershipByTenant(memberships []userMembership, tenantID uuid.UUID) (userMembership, bool) {
	for _, m := range memberships {
		if m.TenantID == tenantID && m.Status == "active" && m.TenantStatus == "active" {
			return m, true
		}
	}
	return userMembership{}, false
}

func toMembershipSummaries(memberships []userMembership) []*iamv1.MembershipSummary {
	out := make([]*iamv1.MembershipSummary, 0, len(memberships))
	for _, m := range memberships {
		out = append(out, &iamv1.MembershipSummary{
			MembershipId:     m.MembershipID.String(),
			TenantId:         m.TenantID.String(),
			TenantSlug:       m.TenantSlug,
			TenantName:       m.TenantName,
			DefaultOrgUnitId: nullUUIDOrEmpty(m.DefaultOrgUnitID),
			Roles:            normalizeUniqueStrings(m.Roles),
			Status:           m.Status,
		})
	}
	return out
}

func buildPrincipalInfo(
	u db.CoreUser,
	pt txmanager.PrincipalType,
	tenantID, orgUnitID, membershipID uuid.UUID,
	roles []string,
) *iamv1.PrincipalInfo {
	return &iamv1.PrincipalInfo{
		UserId:          u.ID.String(),
		Email:           u.Email,
		DisplayName:     u.DisplayName,
		Locale:          u.Locale,
		Timezone:        u.Timezone,
		PrincipalType:   string(pt),
		ActiveTenantId:  uuidOrEmpty(tenantID),
		ActiveOrgUnitId: uuidOrEmpty(orgUnitID),
		MembershipId:    uuidOrEmpty(membershipID),
		Roles:           normalizeUniqueStrings(roles),
	}
}

func principalSelfResource(p Principal) (cedar.EntityUID, cedar.EntityGetter) {
	if p.PrincipalType == txmanager.PrincipalSystem && p.TenantID != uuid.Nil {
		tUID := cedar.NewEntityUID("Ygg::Tenant", cedar.String(p.TenantID.String()))
		return tUID, cedar.EntityMap{tUID: NewTenantEntity(p.TenantID, "active")}
	}
	uid, _ := p.EntityUID()
	return uid, nil
}

func canSwitchAcrossBranches(roles []string) bool {
	for _, r := range roles {
		switch strings.ToLower(strings.TrimSpace(r)) {
		case "admin", "supervisor", "director", "owner":
			return true
		}
	}
	return false
}

func uuidOrEmpty(id uuid.UUID) string {
	if id == uuid.Nil {
		return ""
	}
	return id.String()
}

func nullUUIDOrEmpty(id uuid.NullUUID) string {
	if !id.Valid {
		return ""
	}
	return id.UUID.String()
}

func extractClientMeta(ctx context.Context) (string, *netip.Addr) {
	callInfo, ok := connect.CallInfoForServerContext(ctx)
	if !ok {
		return "", nil
	}
	ua := callInfo.RequestHeader().Get("User-Agent")
	if len(ua) > 512 {
		ua = ua[:512]
	}

	rawPeer := strings.TrimSpace(callInfo.PeerAddr)
	if rawPeer == "" {
		return ua, nil
	}
	if ap, err := netip.ParseAddrPort(rawPeer); err == nil {
		addr := ap.Addr().Unmap()
		return ua, &addr
	}
	if host, _, err := net.SplitHostPort(rawPeer); err == nil {
		rawPeer = host
	}
	if addr, err := netip.ParseAddr(rawPeer); err == nil {
		unmapped := addr.Unmap()
		return ua, &unmapped
	}
	return ua, nil
}
