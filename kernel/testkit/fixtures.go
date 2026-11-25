package testkit

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	defaultTestPassword = "Yggdrasil-T3st!"
	defaultTestLocale   = "id-ID"
	defaultTestTimezone = "Asia/Jakarta"
	maxTenantSlugLen    = 63
)

type userConfig struct {
	email       string
	password    string
	displayName string
	locale      string
	timezone    string
	isActive    bool
	traceID     string
}

// UserOption customizes CreateUser.
type UserOption func(*userConfig)

// WithUserEmail sets the created user's email address.
func WithUserEmail(email string) UserOption {
	return func(c *userConfig) {
		c.email = email
	}
}

// WithUserPassword sets the plaintext password hashed with iam.HashPassword.
func WithUserPassword(password string) UserOption {
	return func(c *userConfig) {
		c.password = password
	}
}

// WithUserDisplayName sets the created user's display name.
func WithUserDisplayName(name string) UserOption {
	return func(c *userConfig) {
		c.displayName = name
	}
}

// WithUserLocale sets the created user's locale.
func WithUserLocale(locale string) UserOption {
	return func(c *userConfig) {
		c.locale = locale
	}
}

// WithUserTimezone sets the created user's timezone.
func WithUserTimezone(tz string) UserOption {
	return func(c *userConfig) {
		c.timezone = tz
	}
}

// WithUserActive sets whether the created user is active.
func WithUserActive(active bool) UserOption {
	return func(c *userConfig) {
		c.isActive = active
	}
}

// WithUserTraceID sets an explicit trace_id for the creation transaction.
func WithUserTraceID(traceID string) UserOption {
	return func(c *userConfig) {
		c.traceID = traceID
	}
}

// CreateUser hashes the user's password via iam.HashPassword and inserts a row into
// core.users via WithinSystemTx (core.users sits outside RLS).
func CreateUser(t *testing.T, ctx context.Context, env *Env, opts ...UserOption) db.CoreUser {
	t.Helper()
	requireEnv(t, env)
	ctx = nonNilCtx(ctx)

	userID := MustUUIDv7(t)
	tok := shortHexID(userID)

	cfg := userConfig{
		email:       fmt.Sprintf("user-%s@ygg.test", tok),
		password:    defaultTestPassword,
		displayName: "Test User " + tok,
		locale:      defaultTestLocale,
		timezone:    defaultTestTimezone,
		isActive:    true,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	hash, err := iam.HashPassword(cfg.password)
	if err != nil {
		t.Fatalf("testkit.CreateUser: hash password: %v", err)
	}
	traceID := resolveTraceID(t, ctx, cfg.traceID, "create-user")

	var created db.CoreUser
	err = env.TxManager.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
		var err error
		created, err = db.New(tx).CreateUser(ctx, db.CreateUserParams{
			ID:           userID,
			Email:        cfg.email,
			PasswordHash: hash,
			DisplayName:  cfg.displayName,
			Locale:       cfg.locale,
			Timezone:     cfg.timezone,
			IsActive:     cfg.isActive,
		})
		return err
	})
	if err != nil {
		t.Fatalf("testkit.CreateUser: %v", err)
	}
	return created
}

type tenantConfig struct {
	slug        string
	name        string
	status      string
	themeTokens []byte
	createdBy   uuid.UUID
	traceID     string
}

// TenantOption customizes CreateTenant.
type TenantOption func(*tenantConfig)

// WithTenantSlug sets the tenant slug (must match ^[a-z0-9][a-z0-9-]{1,62}$).
func WithTenantSlug(slug string) TenantOption {
	return func(c *tenantConfig) {
		c.slug = slug
	}
}

// WithTenantName sets the tenant display name.
func WithTenantName(name string) TenantOption {
	return func(c *tenantConfig) {
		c.name = name
	}
}

// WithTenantStatus sets the tenant status ('active' or 'suspended').
func WithTenantStatus(status string) TenantOption {
	return func(c *tenantConfig) {
		c.status = status
	}
}

// WithTenantThemeTokens sets the tenant theme_tokens JSONB payload.
func WithTenantThemeTokens(tokens []byte) TenantOption {
	return func(c *tenantConfig) {
		c.themeTokens = tokens
	}
}

// WithTenantCreatedBy attributes tenant creation to userID.
func WithTenantCreatedBy(userID uuid.UUID) TenantOption {
	return func(c *tenantConfig) {
		c.createdBy = userID
	}
}

// WithTenantTraceID sets an explicit trace_id for the creation transaction.
func WithTenantTraceID(traceID string) TenantOption {
	return func(c *tenantConfig) {
		c.traceID = traceID
	}
}

// CreateTenant inserts a new tenant into core.tenants via WithinTx scoped to the new tenant's ID.
func CreateTenant(t *testing.T, ctx context.Context, env *Env, opts ...TenantOption) db.CoreTenant {
	t.Helper()
	requireEnv(t, env)
	ctx = nonNilCtx(ctx)

	tenantID := MustUUIDv7(t)
	tok := shortHexID(tenantID)

	cfg := tenantConfig{
		slug:        "t-" + tok,
		name:        "Tenant " + tok,
		status:      "active",
		themeTokens: []byte("{}"),
	}
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}
	if len(cfg.themeTokens) == 0 {
		cfg.themeTokens = []byte("{}")
	}

	traceID := resolveTraceID(t, ctx, cfg.traceID, "create-tenant")

	actorID := cfg.createdBy
	principalType := txmanager.PrincipalUser
	var actorRef uuid.NullUUID
	if actorID == uuid.Nil {
		// core.tenants allows NULL created_by, while TxManager requires a non-nil TxContext.UserID.
		actorID = MustUUIDv7(t)
		principalType = txmanager.PrincipalSystem
	} else {
		actorRef = uuid.NullUUID{UUID: actorID, Valid: true}
	}

	var created db.CoreTenant
	err := env.TxManager.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        actorID,
		TraceID:       traceID,
		PrincipalType: principalType,
	}, func(tx pgx.Tx) error {
		var err error
		created, err = db.New(tx).CreateTenant(ctx, db.CreateTenantParams{
			ID:          tenantID,
			Slug:        cfg.slug,
			Name:        cfg.name,
			Status:      cfg.status,
			ThemeTokens: cfg.themeTokens,
			CreatedBy:   actorRef,
			UpdatedBy:   actorRef,
		})
		return err
	})
	if err != nil {
		t.Fatalf("testkit.CreateTenant: %v", err)
	}
	return created
}

// CreateOrgUnit creates an organizational unit inside tc.TenantID via WithinTx.
func CreateOrgUnit(
	t *testing.T,
	ctx context.Context,
	env *Env,
	tc txmanager.TxContext,
	kind, code, name string,
	parentID uuid.NullUUID,
) db.CoreOrgUnit {
	t.Helper()
	requireEnv(t, env)
	ctx = nonNilCtx(ctx)

	actorRef := nullActor(tc.UserID)
	var created db.CoreOrgUnit
	err := env.TxManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var err error
		created, err = db.New(tx).CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:        MustUUIDv7(t),
			TenantID:  tc.TenantID,
			ParentID:  parentID,
			Kind:      kind,
			Code:      code,
			Name:      name,
			CreatedBy: actorRef,
			UpdatedBy: actorRef,
		})
		return err
	})
	if err != nil {
		t.Fatalf("testkit.CreateOrgUnit(%s/%s): %v", kind, code, err)
	}
	return created
}

// CreateMembership creates an active tenant membership for userID inside tc.TenantID via WithinTx.
func CreateMembership(
	t *testing.T,
	ctx context.Context,
	env *Env,
	tc txmanager.TxContext,
	userID uuid.UUID,
	orgUnitID uuid.NullUUID,
	roles ...string,
) db.CoreTenantMembership {
	t.Helper()
	requireEnv(t, env)
	ctx = nonNilCtx(ctx)

	actorRef := nullActor(tc.UserID)
	var created db.CoreTenantMembership
	err := env.TxManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var err error
		created, err = db.New(tx).CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:               MustUUIDv7(t),
			TenantID:         tc.TenantID,
			UserID:           userID,
			DefaultOrgUnitID: orgUnitID,
			Roles:            nonNilStrings(roles),
			Status:           "active",
			CreatedBy:        actorRef,
			UpdatedBy:        actorRef,
		})
		return err
	})
	if err != nil {
		t.Fatalf("testkit.CreateMembership: %v", err)
	}
	return created
}

// CreateGroup creates a group inside tc.TenantID via WithinTx.
func CreateGroup(
	t *testing.T,
	ctx context.Context,
	env *Env,
	tc txmanager.TxContext,
	orgUnitID uuid.NullUUID,
	code, name string,
	roles ...string,
) db.CoreGroup {
	t.Helper()
	requireEnv(t, env)
	ctx = nonNilCtx(ctx)

	actorRef := nullActor(tc.UserID)
	var created db.CoreGroup
	err := env.TxManager.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var err error
		created, err = db.New(tx).CreateGroup(ctx, db.CreateGroupParams{
			ID:        MustUUIDv7(t),
			TenantID:  tc.TenantID,
			OrgUnitID: orgUnitID,
			Code:      code,
			Name:      name,
			Roles:     nonNilStrings(roles),
			CreatedBy: actorRef,
			UpdatedBy: actorRef,
		})
		return err
	})
	if err != nil {
		t.Fatalf("testkit.CreateGroup(%s): %v", code, err)
	}
	return created
}

// CreateCedarPolicy inserts a global (tenantID.Valid == false) or tenant-scoped
// (tenantID.Valid == true) policy into core.cedar_policies.
func CreateCedarPolicy(
	t *testing.T,
	ctx context.Context,
	env *Env,
	tenantID uuid.NullUUID,
	policyID, name, cedarText string,
) db.CoreCedarPolicy {
	t.Helper()
	requireEnv(t, env)
	ctx = nonNilCtx(ctx)

	if tenantID.Valid && tenantID.UUID == uuid.Nil {
		t.Fatalf("testkit.CreateCedarPolicy: valid tenantID must not be uuid.Nil")
	}

	traceID := resolveTraceID(t, ctx, "", "cedar-pol")
	params := db.CreateCedarPolicyParams{
		ID:        MustUUIDv7(t),
		TenantID:  tenantID,
		PolicyID:  policyID,
		Name:      name,
		CedarText: cedarText,
		IsActive:  true,
	}

	var created db.CoreCedarPolicy
	var err error
	if !tenantID.Valid {
		// Global cedar_policies rows require System principal with empty app.tenant_id.
		err = env.TxManager.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
			created, err = db.New(tx).CreateCedarPolicy(ctx, params)
			return err
		})
	} else {
		err = env.TxManager.WithinTx(ctx, txmanager.TxContext{
			TenantID:      tenantID.UUID,
			UserID:        MustUUIDv7(t),
			TraceID:       traceID,
			PrincipalType: txmanager.PrincipalSystem,
		}, func(tx pgx.Tx) error {
			created, err = db.New(tx).CreateCedarPolicy(ctx, params)
			return err
		})
	}
	if err != nil {
		t.Fatalf("testkit.CreateCedarPolicy(%s): %v", policyID, err)
	}
	return created
}

// TenantFixture holds a fully provisioned tenant, org hierarchy, user, membership,
// TxContext, IAM Principal, and authenticated Context for integration tests.
type TenantFixture struct {
	Tenant      db.CoreTenant
	Company     db.CoreOrgUnit
	Branch      db.CoreOrgUnit
	User        db.CoreUser
	Password    string
	Membership  db.CoreTenantMembership
	TxContext   txmanager.TxContext
	Principal   iam.Principal
	AuthContext context.Context
}

// SeedTenantBundle provisions a Tenant, Company ('company'), Branch ('branch'), User,
// active Membership, TxContext, iam.Principal, and iam.WithPrincipal AuthContext.
func SeedTenantBundle(
	t *testing.T,
	ctx context.Context,
	env *Env,
	slugPrefix string,
	roles ...string,
) TenantFixture {
	t.Helper()
	requireEnv(t, env)
	ctx = nonNilCtx(ctx)

	user := CreateUser(t, ctx, env, WithUserPassword(defaultTestPassword))

	slugTok := shortHexID(MustUUIDv7(t))
	slug := formatTenantSlug(slugPrefix, slugTok)
	tenant := CreateTenant(
		t,
		ctx,
		env,
		WithTenantSlug(slug),
		WithTenantName("Tenant "+slug),
		WithTenantCreatedBy(user.ID),
	)

	traceID := resolveTraceID(t, ctx, "", "bundle")
	tc := txmanager.TxContext{
		TenantID:      tenant.ID,
		UserID:        user.ID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalUser,
	}

	orgTok := shortHexID(tenant.ID)
	company := CreateOrgUnit(t, ctx, env, tc, "company", "CO_"+orgTok, "Company "+orgTok, uuid.NullUUID{})
	branch := CreateOrgUnit(t, ctx, env, tc, "branch", "BR_"+orgTok, "Branch "+orgTok, uuid.NullUUID{UUID: company.ID, Valid: true})
	membership := CreateMembership(t, ctx, env, tc, user.ID, uuid.NullUUID{UUID: branch.ID, Valid: true}, roles...)

	principal := iam.Principal{
		UserID:        user.ID,
		TenantID:      tenant.ID,
		OrgUnitID:     branch.ID,
		MembershipID:  membership.ID,
		PrincipalType: txmanager.PrincipalUser,
		Roles:         slices.Clone(membership.Roles),
		Authenticated: true,
		AuthMethod:    iam.AuthMethodJWT,
	}
	authCtx := iam.WithPrincipal(obs.WithTraceID(ctx, traceID), principal)

	return TenantFixture{
		Tenant:      tenant,
		Company:     company,
		Branch:      branch,
		User:        user,
		Password:    defaultTestPassword,
		Membership:  membership,
		TxContext:   tc,
		Principal:   principal,
		AuthContext: authCtx,
	}
}

func requireEnv(t *testing.T, env *Env) {
	t.Helper()
	if env == nil || env.TxManager == nil || env.Pool == nil {
		t.Fatalf("testkit: Env is not initialized")
	}
}

func nonNilCtx(ctx context.Context) context.Context {
	if ctx == nil {
		return context.Background()
	}
	return ctx
}

func resolveTraceID(t *testing.T, ctx context.Context, explicit, prefix string) string {
	t.Helper()
	if explicit != "" {
		if !obs.IsSafeTraceID(explicit) {
			t.Fatalf("testkit: invalid trace_id %q (must be 1..64 printable ASCII 0x21..0x7e)", explicit)
		}
		return explicit
	}
	if fromCtx := obs.TraceIDFromContext(ctx); fromCtx != "" && obs.IsSafeTraceID(fromCtx) {
		return fromCtx
	}
	return NewTraceID(prefix)
}

func nullActor(userID uuid.UUID) uuid.NullUUID {
	if userID == uuid.Nil {
		return uuid.NullUUID{}
	}
	return uuid.NullUUID{UUID: userID, Valid: true}
}

func nonNilStrings(items []string) []string {
	if len(items) == 0 {
		return []string{}
	}
	return slices.Clone(items)
}

func shortHexID(id uuid.UUID) string {
	hexStr := strings.ReplaceAll(id.String(), "-", "")
	if len(hexStr) >= 12 {
		return hexStr[len(hexStr)-12:]
	}
	return hexStr
}

func formatTenantSlug(prefix, token string) string {
	var b strings.Builder
	lower := strings.ToLower(prefix)
	for i := 0; i < len(lower); i++ {
		ch := lower[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= '0' && ch <= '9') || ch == '-' {
			b.WriteByte(ch)
		} else {
			b.WriteByte('-')
		}
	}
	clean := strings.Trim(b.String(), "-")
	if clean == "" {
		clean = "t"
	}
	maxPrefixLen := maxTenantSlugLen - 1 - len(token)
	if len(clean) > maxPrefixLen {
		clean = strings.TrimRight(clean[:maxPrefixLen], "-")
	}
	if clean == "" {
		clean = "t"
	}
	return clean + "-" + token
}

// SignTestJWT issues a short-lived signed HS256 JWT matching p for integration tests.
func SignTestJWT(t *testing.T, p iam.Principal, secret []byte) string {
	t.Helper()
	now := time.Now().UTC()
	claims := iam.JWTClaims{
		Sub:   p.UserID.String(),
		Pt:    string(p.PrincipalType),
		Roles: slices.Clone(p.Roles),
		Jti:   MustUUIDv7(t).String(),
		Iat:   now.Unix(),
		Exp:   now.Add(15 * time.Minute).Unix(),
	}
	if p.TenantID != uuid.Nil {
		claims.Tid = p.TenantID.String()
	}
	if p.OrgUnitID != uuid.Nil {
		claims.Oid = p.OrgUnitID.String()
	}
	if p.MembershipID != uuid.Nil {
		claims.Mid = p.MembershipID.String()
	}
	if p.SessionID != uuid.Nil {
		claims.Sid = p.SessionID.String()
	}
	tok, err := iam.SignJWT(claims, secret)
	if err != nil {
		t.Fatalf("testkit.SignTestJWT: %v", err)
	}
	return tok
}
