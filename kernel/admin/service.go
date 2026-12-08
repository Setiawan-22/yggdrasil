package admin

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"unicode"

	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const (
	BranchScopeOwnBranch   = "own_branch"
	BranchScopeAllBranches = "all_branches"
)

var reservedSystemRoleCodes = map[string]struct{}{
	"admin":        {},
	"tenant_admin": {},
	"super_admin":  {},
}

// Config configures the AdminService domain layer.
type Config struct {
	TxManager    *txmanager.TxManager
	Cedar        *iam.CedarEngine
	Bus          *ha.Bus
	BasePolicies []byte
	Logger       *slog.Logger
}

// Service implements tenant-scoped administration of OrgUnits, Members, Roles & Permissions,
// branch-scoped access diagnostics, Audit Logs, and River background jobs.
type Service struct {
	txManager    *txmanager.TxManager
	cedar        *iam.CedarEngine
	bus          *ha.Bus
	basePolicies []byte
	logger       *slog.Logger

	policyMu       sync.Mutex
	tenantPolicies map[uuid.UUID]string
	unsubIAM       func()
}

// NewService constructs an Admin Service and subscribes to HA IAM invalidation events.
func NewService(cfg Config) (*Service, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("admin: txmanager is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	basePolicies := slices.Clone(cfg.BasePolicies)
	if len(basePolicies) == 0 {
		basePolicies = iam.DefaultCorePolicies()
	}
	svc := &Service{
		txManager:      cfg.TxManager,
		cedar:          cfg.Cedar,
		bus:            cfg.Bus,
		basePolicies:   basePolicies,
		logger:         logger,
		tenantPolicies: make(map[uuid.UUID]string),
	}
	if cfg.Bus != nil {
		svc.unsubIAM = cfg.Bus.Subscribe(ha.TopicIAMInvalidate, func(ctx context.Context, msg ha.Message) {
			tid, err := uuid.Parse(strings.TrimSpace(msg.TenantID))
			if err != nil || tid == uuid.Nil {
				return
			}
			if rErr := svc.ReloadTenantPolicies(ctx, tid, msg.TraceID); rErr != nil {
				svc.logger.WarnContext(ctx, "admin: failed to reload tenant access policies from HA bus",
					slog.String("tenant_id", msg.TenantID),
					slog.String("error", rErr.Error()),
				)
			}
		})
	}
	return svc, nil
}

// Close releases background HA bus subscriptions.
func (s *Service) Close() {
	if s != nil && s.unsubIAM != nil {
		s.unsubIAM()
		s.unsubIAM = nil
	}
}

// ReloadTenantPolicies reads active Cedar policies for tenantID inside tenant-scoped RLS
// and atomically swaps the combined policy snapshot inside the shared CedarEngine.
func (s *Service) ReloadTenantPolicies(ctx context.Context, tenantID uuid.UUID, traceID string) error {
	if s == nil || s.cedar == nil {
		return nil
	}
	if tenantID == uuid.Nil {
		return errors.New("admin: tenant_id is required to reload policies")
	}
	trace := obs.ResolveTraceID(traceID, "admin-policy-reload")

	var tenantDoc strings.Builder
	err := s.txManager.WithinTx(ctx, txmanager.TxContext{
		TenantID:      tenantID,
		UserID:        tenantID,
		TraceID:       trace,
		PrincipalType: txmanager.PrincipalSystem,
	}, func(tx pgx.Tx) error {
		rows, qErr := db.New(tx).ListActiveCedarPolicies(ctx)
		if qErr != nil {
			return qErr
		}
		for _, r := range rows {
			if !r.TenantID.Valid || r.TenantID.UUID != tenantID {
				continue
			}
			txt := strings.TrimSpace(r.CedarText)
			if txt == "" {
				continue
			}
			tenantDoc.WriteString(txt)
			tenantDoc.WriteString("\n\n")
		}
		return nil
	})
	if err != nil {
		return err
	}

	s.policyMu.Lock()
	defer s.policyMu.Unlock()

	if tenantDoc.Len() == 0 {
		delete(s.tenantPolicies, tenantID)
	} else {
		s.tenantPolicies[tenantID] = tenantDoc.String()
	}

	var combined strings.Builder
	combined.Write(s.basePolicies)
	combined.WriteString("\n\n")

	keys := make([]uuid.UUID, 0, len(s.tenantPolicies))
	for tid := range s.tenantPolicies {
		keys = append(keys, tid)
	}
	slices.SortFunc(keys, func(a, b uuid.UUID) int {
		return cmp.Compare(a.String(), b.String())
	})
	for _, tid := range keys {
		combined.WriteString(s.tenantPolicies[tid])
		combined.WriteString("\n")
	}

	return s.cedar.Reload([]byte(combined.String()))
}

// CompileRolePolicy builds deterministic, tenant- and branch-scoped Cedar permit rules
// for a role's granted permission codes.
func CompileRolePolicy(tenantID uuid.UUID, roleCode string, permissionCodes []string, branchScope string) string {
	perms := normalizeStrings(permissionCodes)
	if len(perms) == 0 || tenantID == uuid.Nil || strings.TrimSpace(roleCode) == "" {
		return ""
	}
	if branchScope != BranchScopeAllBranches {
		branchScope = BranchScopeOwnBranch
	}

	actionRefs := make([]string, 0, len(perms))
	for _, code := range perms {
		actionRefs = append(actionRefs, fmt.Sprintf(`        Ygg::Action::"%s"`, escapeCedarString(code)))
	}
	actionsBlock := strings.Join(actionRefs, ",\n")
	safeRole := escapeCedarString(roleCode)
	safeTenant := tenantID.String()
	idPrefix := sanitizeCedarID(safeTenant[:8] + "_" + safeRole)

	var b strings.Builder
	fmt.Fprintf(&b, `@id("tenant_%s_orgunit")
permit (
    principal is Ygg::User,
    action in [
%s
    ],
    resource is Ygg::OrgUnit
) when {
    principal.active &&
    principal has tenant_id &&
    principal.tenant_id == "%s" &&
    resource.tenant_id == principal.tenant_id &&
    principal has roles &&
    principal.roles.contains("%s")`, idPrefix, actionsBlock, safeTenant, safeRole)

	if branchScope == BranchScopeOwnBranch {
		b.WriteString(` &&
    principal has org_unit_id &&
    resource has org_unit_id &&
    resource.org_unit_id == principal.org_unit_id`)
	}
	b.WriteString("\n};\n\n")

	fmt.Fprintf(&b, `@id("tenant_%s_tenant")
permit (
    principal is Ygg::User,
    action in [
%s
    ],
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has tenant_id &&
    principal.tenant_id == "%s" &&
    resource.tenant_id == principal.tenant_id &&
    principal has roles &&
    principal.roles.contains("%s")
};`, idPrefix, actionsBlock, safeTenant, safeRole)

	return b.String()
}

func (s *Service) authorizeTenantOrImpersonateGuard(ctx context.Context, p iam.Principal, action string, blockImpersonation bool) (string, error) {
	if !p.Authenticated {
		return "", errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if p.TenantID == uuid.Nil {
		return "", errcontract.PermissionDenied("err.iam.tenant_required")
	}
	if blockImpersonation && p.IsImpersonating() {
		return "", errcontract.PermissionDenied("err.iam.impersonation_forbidden_action")
	}
	tenantUID := cedar.NewEntityUID("Ygg::Tenant", cedar.String(p.TenantID.String()))
	ents := cedar.EntityMap{tenantUID: iam.NewTenantEntity(p.TenantID, "active")}
	if err := iam.Authorize(ctx, s.cedar, action, tenantUID, ents); err != nil {
		return "", err
	}
	return obs.ResolveTraceID(obs.TraceIDFromContext(ctx), ""), nil
}

// CreateMemberInput creates or attaches a user membership in the admin's active tenant.
type CreateMemberInput struct {
	Email            string
	DisplayName      string
	Password         string
	DefaultOrgUnitID uuid.UUID
	JobTitle         string
	Roles            []string
}

// CreateMember provisions or attaches a user and active membership in the caller's tenant.
func (s *Service) CreateMember(ctx context.Context, p iam.Principal, in CreateMemberInput) (db.GetTenantMemberDetailedRow, error) {
	traceID, err := s.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.users.manage", true)
	if err != nil {
		return db.GetTenantMemberDetailedRow{}, err
	}

	email := strings.ToLower(strings.TrimSpace(in.Email))
	displayName := strings.TrimSpace(in.DisplayName)
	roles := normalizeStrings(in.Roles)
	if email == "" || displayName == "" || len(roles) == 0 {
		return db.GetTenantMemberDetailedRow{}, errcontract.ValidationFailed("err.validation.failed")
	}

	// Verify org unit belongs to caller's tenant if specified.
	if in.DefaultOrgUnitID != uuid.Nil {
		if err := s.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
			ou, qErr := db.New(tx).GetOrgUnitByID(ctx, in.DefaultOrgUnitID)
			if qErr != nil {
				if errors.Is(qErr, pgx.ErrNoRows) {
					return errcontract.NotFound("err.org_unit.not_found")
				}
				return qErr
			}
			if ou.TenantID != p.TenantID {
				return errcontract.NotFound("err.org_unit.not_found")
			}
			return nil
		}); err != nil {
			return db.GetTenantMemberDetailedRow{}, err
		}
	}

	var targetUserID uuid.UUID
	err = s.txManager.WithinSystemTx(ctx, traceID, p.UserID, func(tx pgx.Tx) error {
		q := db.New(tx)
		existing, gErr := q.GetUserByEmail(ctx, email)
		if gErr == nil {
			targetUserID = existing.ID
			return nil
		}
		if !errors.Is(gErr, pgx.ErrNoRows) {
			return gErr
		}
		if strings.TrimSpace(in.Password) == "" {
			return errcontract.ValidationFailed("err.admin.password_required_for_new_user")
		}
		hash, hErr := iam.HashPassword(in.Password)
		if hErr != nil {
			return errcontract.ValidationFailed("err.validation.failed")
		}
		uid, uErr := uuid.NewV7()
		if uErr != nil {
			return uErr
		}
		created, cErr := q.CreateUser(ctx, db.CreateUserParams{
			ID:           uid,
			Email:        email,
			PasswordHash: hash,
			DisplayName:  displayName,
			Locale:       "en-US",
			Timezone:     "UTC",
			IsActive:     true,
		})
		if cErr != nil {
			return cErr
		}
		targetUserID = created.ID
		return nil
	})
	if err != nil {
		return db.GetTenantMemberDetailedRow{}, err
	}

	membershipID, err := uuid.NewV7()
	if err != nil {
		return db.GetTenantMemberDetailedRow{}, err
	}

	var out db.GetTenantMemberDetailedRow
	err = s.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		q := db.New(tx)
		_, mErr := q.CreateTenantMembership(ctx, db.CreateTenantMembershipParams{
			ID:               membershipID,
			TenantID:         p.TenantID,
			UserID:           targetUserID,
			DefaultOrgUnitID: uuid.NullUUID{UUID: in.DefaultOrgUnitID, Valid: in.DefaultOrgUnitID != uuid.Nil},
			JobTitle:         pgtype.Text{String: strings.TrimSpace(in.JobTitle), Valid: strings.TrimSpace(in.JobTitle) != ""},
			Roles:            roles,
			Status:           "active",
			CreatedBy:        uuid.NullUUID{UUID: p.UserID, Valid: p.UserID != uuid.Nil},
			UpdatedBy:        uuid.NullUUID{UUID: p.UserID, Valid: p.UserID != uuid.Nil},
		})
		if mErr != nil {
			return mErr
		}
		out, mErr = q.GetTenantMemberDetailed(ctx, membershipID)
		return mErr
	})
	if err != nil {
		return db.GetTenantMemberDetailedRow{}, err
	}
	return out, nil
}

// UpsertRoleInput stores a tenant role and compiles its active access rule.
type UpsertRoleInput struct {
	Code            string
	Name            string
	Description     string
	PermissionCodes []string
	BranchScope     string
}

// UpsertRole creates or updates a tenant role, compiles its Cedar policy, reloads CedarEngine,
// and publishes an HA IAM invalidation event inside the same transaction.
func (s *Service) UpsertRole(ctx context.Context, p iam.Principal, in UpsertRoleInput) (db.CoreRole, error) {
	traceID, err := s.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.roles.manage", true)
	if err != nil {
		return db.CoreRole{}, err
	}

	code := strings.TrimSpace(in.Code)
	name := strings.TrimSpace(in.Name)
	if code == "" || name == "" {
		return db.CoreRole{}, errcontract.ValidationFailed("err.validation.failed")
	}
	if _, reserved := reservedSystemRoleCodes[code]; reserved {
		return db.CoreRole{}, errcontract.PermissionDenied("err.admin.reserved_role_forbidden")
	}

	branchScope := strings.TrimSpace(in.BranchScope)
	if branchScope != BranchScopeOwnBranch && branchScope != BranchScopeAllBranches {
		return db.CoreRole{}, errcontract.ValidationFailed("err.validation.failed")
	}

	perms := normalizeStrings(in.PermissionCodes)
	compiledCedar := CompileRolePolicy(p.TenantID, code, perms, branchScope)

	var saved db.CoreRole
	err = s.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		q := db.New(tx)
		catalog, cErr := q.ListPermissionsCatalog(ctx)
		if cErr != nil {
			return cErr
		}
		allowedSet := make(map[string]struct{}, len(catalog))
		for _, item := range catalog {
			allowedSet[item.Code] = struct{}{}
		}
		for _, pc := range perms {
			if _, ok := allowedSet[pc]; !ok {
				return errcontract.ValidationFailed("err.admin.unknown_permission")
			}
		}

		roleID, uErr := uuid.NewV7()
		if uErr != nil {
			return uErr
		}
		saved, uErr = q.UpsertTenantRole(ctx, db.UpsertTenantRoleParams{
			ID:              roleID,
			TenantID:        uuid.NullUUID{UUID: p.TenantID, Valid: true},
			Code:            code,
			Name:            name,
			Description:     pgtype.Text{String: strings.TrimSpace(in.Description), Valid: strings.TrimSpace(in.Description) != ""},
			IsSystem:        false,
			PermissionCodes: perms,
			BranchScope:     branchScope,
			CreatedBy:       uuid.NullUUID{UUID: p.UserID, Valid: p.UserID != uuid.Nil},
			UpdatedBy:       uuid.NullUUID{UUID: p.UserID, Valid: p.UserID != uuid.Nil},
		})
		if uErr != nil {
			return uErr
		}

		policyID := "role_" + code
		polUUID, uErr := uuid.NewV7()
		if uErr != nil {
			return uErr
		}
		if compiledCedar == "" {
			compiledCedar = fmt.Sprintf(`// empty role placeholder for %s`, code)
		}
		if _, pErr := q.UpsertTenantAccessPolicy(ctx, db.UpsertTenantAccessPolicyParams{
			ID:          polUUID,
			TenantID:    uuid.NullUUID{UUID: p.TenantID, Valid: true},
			PolicyID:    policyID,
			Name:        name,
			Description: pgtype.Text{String: fmt.Sprintf("Auto-managed access policy for role %s (%s)", code, branchScope), Valid: true},
			CedarText:   compiledCedar,
			IsActive:    len(perms) > 0,
			CreatedBy:   uuid.NullUUID{UUID: p.UserID, Valid: p.UserID != uuid.Nil},
			UpdatedBy:   uuid.NullUUID{UUID: p.UserID, Valid: p.UserID != uuid.Nil},
		}); pErr != nil {
			return pErr
		}

		if s.bus != nil {
			if bErr := s.bus.PublishTx(ctx, tx, ha.Message{
				Topic:    ha.TopicIAMInvalidate,
				TenantID: p.TenantID.String(),
				Key:      code,
				TraceID:  traceID,
			}); bErr != nil {
				return bErr
			}
		}
		return nil
	})
	if err != nil {
		return db.CoreRole{}, err
	}

	if rErr := s.ReloadTenantPolicies(ctx, p.TenantID, traceID); rErr != nil {
		s.logger.ErrorContext(ctx, "admin: reload tenant policies after upsert failed",
			slog.String("tenant_id", p.TenantID.String()),
			slog.String("role_code", code),
			slog.String("error", rErr.Error()),
		)
		return db.CoreRole{}, errcontract.Internal(rErr)
	}
	return saved, nil
}

// TestAccessResult describes the server-side simulation of a member's effective access.
type TestAccessResult struct {
	Allowed              bool
	ReasonI18nKey        string
	MatchedRoles         []string
	EffectiveBranchScope string
}

// TestAccess evaluates a target member's roles, branch scope, and live Cedar policies
// for a specific permission code and optional org unit resource.
func (s *Service) TestAccess(ctx context.Context, p iam.Principal, targetUserID uuid.UUID, permissionCode string, resourceOrgUnitID uuid.UUID) (TestAccessResult, error) {
	traceID, err := s.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.roles.read", false)
	if err != nil {
		return TestAccessResult{}, err
	}
	if targetUserID == uuid.Nil || strings.TrimSpace(permissionCode) == "" {
		return TestAccessResult{}, errcontract.ValidationFailed("err.validation.failed")
	}

	var (
		member       *db.ListTenantMembersDetailedRow
		rolesCatalog []db.CoreRole
		targetOU     *db.CoreOrgUnit
	)
	err = s.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		q := db.New(tx)
		members, mErr := q.ListTenantMembersDetailed(ctx, db.ListTenantMembersDetailedParams{
			Limit: 200,
		})
		if mErr != nil {
			return mErr
		}
		for i := range members {
			if members[i].UserID == targetUserID {
				m := members[i]
				member = &m
				break
			}
		}
		if member == nil {
			return errcontract.NotFound("err.membership.not_found")
		}
		rolesCatalog, mErr = q.ListActiveRoles(ctx)
		if mErr != nil {
			return mErr
		}
		if resourceOrgUnitID != uuid.Nil {
			ou, oErr := q.GetOrgUnitByID(ctx, resourceOrgUnitID)
			if oErr != nil {
				if errors.Is(oErr, pgx.ErrNoRows) {
					return errcontract.NotFound("err.org_unit.not_found")
				}
				return oErr
			}
			if ou.TenantID != p.TenantID {
				return errcontract.NotFound("err.org_unit.not_found")
			}
			targetOU = &ou
		}
		return nil
	})
	if err != nil {
		return TestAccessResult{}, err
	}

	if !member.UserActive || member.Status != "active" {
		return TestAccessResult{
			Allowed:       false,
			ReasonI18nKey: "admin.roles.test_denied_inactive",
		}, nil
	}

	roleMap := make(map[string]db.CoreRole, len(rolesCatalog))
	for _, r := range rolesCatalog {
		if r.TenantID.Valid && r.TenantID.UUID != p.TenantID {
			continue
		}
		// Tenant-scoped role overrides global role definition with the same code.
		if _, exists := roleMap[r.Code]; !exists || r.TenantID.Valid {
			roleMap[r.Code] = r
		}
	}

	var (
		matchedRoles   []string
		effectiveScope = BranchScopeOwnBranch
		hasAllBranches bool
		isBuiltinAdmin bool
	)
	for _, rc := range member.Roles {
		if _, ok := reservedSystemRoleCodes[rc]; ok {
			isBuiltinAdmin = true
			hasAllBranches = true
			matchedRoles = append(matchedRoles, rc)
			continue
		}
		def, ok := roleMap[rc]
		if !ok {
			continue
		}
		if slices.Contains(def.PermissionCodes, permissionCode) {
			matchedRoles = append(matchedRoles, rc)
			if def.BranchScope == BranchScopeAllBranches {
				hasAllBranches = true
			}
		}
	}
	if hasAllBranches {
		effectiveScope = BranchScopeAllBranches
	}

	var memberOrgUnitID uuid.UUID
	if member.DefaultOrgUnitID.Valid {
		memberOrgUnitID = member.DefaultOrgUnitID.UUID
	}
	simPrincipal := iam.Principal{
		UserID:        member.UserID,
		TenantID:      p.TenantID,
		OrgUnitID:     memberOrgUnitID,
		MembershipID:  member.ID,
		PrincipalType: txmanager.PrincipalUser,
		Roles:         normalizeStrings(member.Roles),
		Authenticated: true,
	}
	simCtx := iam.WithPrincipal(ctx, simPrincipal)

	tenantUID := cedar.NewEntityUID("Ygg::Tenant", cedar.String(p.TenantID.String()))
	ents := cedar.EntityMap{tenantUID: iam.NewTenantEntity(p.TenantID, "active")}
	resUID := tenantUID
	if targetOU != nil {
		ouUID := cedar.NewEntityUID("Ygg::OrgUnit", cedar.String(targetOU.ID.String()))
		ents[ouUID] = iam.NewOrgUnitEntity(p.TenantID, targetOU.ID, targetOU.Kind)
		resUID = ouUID
	}

	if authErr := iam.Authorize(simCtx, s.cedar, permissionCode, resUID, ents); authErr == nil {
		if len(matchedRoles) == 0 && isBuiltinAdmin {
			matchedRoles = normalizeStrings(member.Roles)
		}
		return TestAccessResult{
			Allowed:              true,
			ReasonI18nKey:        "admin.roles.test_allowed",
			MatchedRoles:         normalizeStrings(matchedRoles),
			EffectiveBranchScope: effectiveScope,
		}, nil
	}

	reasonKey := "admin.roles.test_denied_missing_permission"
	if targetOU != nil && len(matchedRoles) > 0 && effectiveScope == BranchScopeOwnBranch && memberOrgUnitID != targetOU.ID {
		reasonKey = "admin.roles.test_denied_branch_scope"
	}
	return TestAccessResult{
		Allowed:              false,
		ReasonI18nKey:        reasonKey,
		MatchedRoles:         normalizeStrings(matchedRoles),
		EffectiveBranchScope: effectiveScope,
	}, nil
}

func normalizeStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, s := range items {
		trimmed := strings.TrimSpace(s)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	slices.Sort(out)
	return out
}

func escapeCedarString(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return strings.ReplaceAll(s, `"`, `\"`)
}

func sanitizeCedarID(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}
