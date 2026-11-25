package admin

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	adminv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/admin/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/admin/v1/adminv1connect"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	shellv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/shell/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	_ adminv1connect.AdminServiceHandler = (*RPCHandler)(nil)
	_ app.Module                         = (*RPCHandler)(nil)
)

// DefaultAdminNavItems returns the shell navigation items for Admin Console v1.
func DefaultAdminNavItems() []*shellv1.NavItem {
	return []*shellv1.NavItem{
		{
			Id:              "admin.users",
			Label:           "Users & Branches",
			I18NKey:         "admin.nav.users",
			Icon:            "users",
			Route:           "/admin/users",
			Module:          "admin",
			RenderMode:      shellv1.RenderMode_RENDER_MODE_BUILTIN,
			Order:           900,
			RequiredActions: []string{"core.admin.users.read"},
		},
		{
			Id:              "admin.roles",
			Label:           "Roles & Permissions",
			I18NKey:         "admin.nav.roles",
			Icon:            "shield",
			Route:           "/admin/roles",
			Module:          "admin",
			RenderMode:      shellv1.RenderMode_RENDER_MODE_BUILTIN,
			Order:           910,
			RequiredActions: []string{"core.admin.roles.read"},
		},
		{
			Id:              "admin.workflows",
			Label:           "Workflows",
			I18NKey:         "admin.nav.workflows",
			Icon:            "git-branch",
			Route:           "/admin/workflows",
			Module:          "admin",
			RenderMode:      shellv1.RenderMode_RENDER_MODE_BUILTIN,
			Order:           920,
			RequiredActions: []string{"core.admin.workflows.manage"},
		},
		{
			Id:              "admin.settings",
			Label:           "Settings & Vault",
			I18NKey:         "admin.nav.settings",
			Icon:            "settings",
			Route:           "/admin/settings",
			Module:          "admin",
			RenderMode:      shellv1.RenderMode_RENDER_MODE_BUILTIN,
			Order:           930,
			RequiredActions: []string{"core.admin.config.manage"},
		},
		{
			Id:              "admin.audit",
			Label:           "Audit Logs & Sessions",
			I18NKey:         "admin.nav.audit",
			Icon:            "file-text",
			Route:           "/admin/audit",
			Module:          "admin",
			RenderMode:      shellv1.RenderMode_RENDER_MODE_BUILTIN,
			Order:           940,
			RequiredActions: []string{"core.admin.audit.read"},
		},
		{
			Id:              "admin.jobs",
			Label:           "Job Queue Monitor",
			I18NKey:         "admin.nav.jobs",
			Icon:            "activity",
			Route:           "/admin/jobs",
			Module:          "admin",
			RenderMode:      shellv1.RenderMode_RENDER_MODE_BUILTIN,
			Order:           950,
			RequiredActions: []string{"core.admin.jobs.manage"},
		},
	}
}

// DefaultAdminActionProbes returns Admin Console & IAM capability actions surfaced
// in GetManifest.GrantedPermissions for UI gating.
func DefaultAdminActionProbes() []string {
	return []string{
		"core.iam.impersonate",
		"core.iam.sessions.manage",
		"core.admin.users.read",
		"core.admin.users.manage",
		"core.admin.roles.read",
		"core.admin.roles.manage",
		"core.admin.workflows.manage",
		"core.admin.config.manage",
		"core.admin.audit.read",
		"core.admin.jobs.manage",
	}
}

// RPCHandlerConfig configures the AdminService ConnectRPC handler.
type RPCHandlerConfig struct {
	Service   *Service
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler implements adminv1connect.AdminServiceHandler and app.Module.
type RPCHandler struct {
	svc       *Service
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler constructs an AdminService ConnectRPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Service == nil {
		return nil, errors.New("admin: service is required")
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, err
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &RPCHandler{
		svc:       cfg.Service,
		validator: validator,
		logger:    logger,
	}, nil
}

// Name implements app.Module.
func (h *RPCHandler) Name() string {
	return "kernel.admin"
}

// RegisterRoutes registers AdminService on ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("admin: connect server is required")
	}
	adminv1connect.RegisterAdminServiceHandler(rpc, h)
	return nil
}

// Start implements app.Module.
func (h *RPCHandler) Start(context.Context) error {
	return nil
}

// Stop releases HA bus subscriptions held by the admin service.
func (h *RPCHandler) Stop(context.Context) error {
	if h != nil && h.svc != nil {
		h.svc.Close()
	}
	return nil
}

// ListOrgUnits returns active organizational units for the caller's tenant.
func (h *RPCHandler) ListOrgUnits(ctx context.Context, req *adminv1.ListOrgUnitsRequest) (*adminv1.ListOrgUnitsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	traceID, err := h.svc.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.users.read", false)
	if err != nil {
		return nil, err
	}

	var rows []db.CoreOrgUnit
	err = h.svc.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListOrgUnits(ctx)
		return qErr
	})
	if err != nil {
		return nil, err
	}

	items := make([]*adminv1.OrgUnitItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, orgUnitToProto(r))
	}
	return &adminv1.ListOrgUnitsResponse{Items: items}, nil
}

// CreateOrgUnit inserts a new org unit inside the caller's active tenant.
func (h *RPCHandler) CreateOrgUnit(ctx context.Context, req *adminv1.CreateOrgUnitRequest) (*adminv1.CreateOrgUnitResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	traceID, err := h.svc.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.users.manage", true)
	if err != nil {
		return nil, err
	}

	var parentUUID uuid.NullUUID
	if raw := strings.TrimSpace(req.GetParentId()); raw != "" {
		parsed, pErr := uuid.Parse(raw)
		if pErr != nil || parsed == uuid.Nil {
			return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "parent_id",
				Code:    "INVALID_UUID",
				I18NKey: "err.validation.failed",
			})
		}
		parentUUID = uuid.NullUUID{UUID: parsed, Valid: true}
	}

	newID, err := uuid.NewV7()
	if err != nil {
		return nil, err
	}

	var created db.CoreOrgUnit
	err = h.svc.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		var qErr error
		created, qErr = db.New(tx).CreateOrgUnit(ctx, db.CreateOrgUnitParams{
			ID:          newID,
			TenantID:    p.TenantID,
			ParentID:    parentUUID,
			Kind:        req.GetKind(),
			Code:        strings.ToUpper(strings.TrimSpace(req.GetCode())),
			Name:        strings.TrimSpace(req.GetName()),
			Description: pgtype.Text{String: strings.TrimSpace(req.GetDescription()), Valid: strings.TrimSpace(req.GetDescription()) != ""},
			CreatedBy:   uuid.NullUUID{UUID: p.UserID, Valid: p.UserID != uuid.Nil},
			UpdatedBy:   uuid.NullUUID{UUID: p.UserID, Valid: p.UserID != uuid.Nil},
		})
		return qErr
	})
	if err != nil {
		return nil, err
	}

	return &adminv1.CreateOrgUnitResponse{Item: orgUnitToProto(created)}, nil
}

// ListMembers returns filtered memberships inside the caller's tenant.
func (h *RPCHandler) ListMembers(ctx context.Context, req *adminv1.ListMembersRequest) (*adminv1.ListMembersResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	traceID, err := h.svc.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.users.read", false)
	if err != nil {
		return nil, err
	}

	limit := req.GetLimit()
	if limit <= 0 || limit > 200 {
		limit = 100
	}

	var orgUnitFilter uuid.NullUUID
	if raw := strings.TrimSpace(req.GetOrgUnitId()); raw != "" {
		parsed, pErr := uuid.Parse(raw)
		if pErr != nil {
			return nil, errcontract.ValidationFailed("err.validation.failed")
		}
		orgUnitFilter = uuid.NullUUID{UUID: parsed, Valid: true}
	}

	var statusFilter pgtype.Text
	if s := strings.TrimSpace(req.GetStatus()); s != "" {
		statusFilter = pgtype.Text{String: s, Valid: true}
	}

	var searchFilter pgtype.Text
	if q := strings.TrimSpace(req.GetSearch()); q != "" {
		searchFilter = pgtype.Text{String: q, Valid: true}
	}

	var rows []db.ListTenantMembersDetailedRow
	err = h.svc.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListTenantMembersDetailed(ctx, db.ListTenantMembersDetailedParams{
			Limit:     limit,
			OrgUnitID: orgUnitFilter,
			Status:    statusFilter,
			Search:    searchFilter,
		})
		return qErr
	})
	if err != nil {
		return nil, err
	}

	items := make([]*adminv1.MemberItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, listMemberRowToProto(r))
	}
	return &adminv1.ListMembersResponse{Items: items}, nil
}

// CreateMember creates or attaches a user membership inside the active tenant.
func (h *RPCHandler) CreateMember(ctx context.Context, req *adminv1.CreateMemberRequest) (*adminv1.CreateMemberResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	var ouID uuid.UUID
	if raw := strings.TrimSpace(req.GetDefaultOrgUnitId()); raw != "" {
		parsed, err := uuid.Parse(raw)
		if err != nil {
			return nil, errcontract.ValidationFailed("err.validation.failed")
		}
		ouID = parsed
	}

	row, err := h.svc.CreateMember(ctx, iam.PrincipalFromContext(ctx), CreateMemberInput{
		Email:            req.GetEmail(),
		DisplayName:      req.GetDisplayName(),
		Password:         req.GetPassword(),
		DefaultOrgUnitID: ouID,
		JobTitle:         req.GetJobTitle(),
		Roles:            req.GetRoles(),
	})
	if err != nil {
		return nil, err
	}
	return &adminv1.CreateMemberResponse{Item: detailMemberRowToProto(row)}, nil
}

// UpdateMember updates a tenant membership's default org unit, roles, job title, and status.
func (h *RPCHandler) UpdateMember(ctx context.Context, req *adminv1.UpdateMemberRequest) (*adminv1.UpdateMemberResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	traceID, err := h.svc.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.users.manage", true)
	if err != nil {
		return nil, err
	}

	membershipID, err := uuid.Parse(strings.TrimSpace(req.GetMembershipId()))
	if err != nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}

	var ouNull uuid.NullUUID
	if raw := strings.TrimSpace(req.GetDefaultOrgUnitId()); raw != "" {
		parsed, pErr := uuid.Parse(raw)
		if pErr != nil {
			return nil, errcontract.ValidationFailed("err.validation.failed")
		}
		ouNull = uuid.NullUUID{UUID: parsed, Valid: true}
	}

	roles := normalizeStrings(req.GetRoles())
	if len(roles) == 0 {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}

	var out db.GetTenantMemberDetailedRow
	err = h.svc.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		q := db.New(tx)
		existing, gErr := q.GetTenantMemberDetailed(ctx, membershipID)
		if gErr != nil {
			if errors.Is(gErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.membership.not_found")
			}
			return gErr
		}
		if ouNull.Valid {
			ou, oErr := q.GetOrgUnitByID(ctx, ouNull.UUID)
			if oErr != nil {
				if errors.Is(oErr, pgx.ErrNoRows) {
					return errcontract.NotFound("err.org_unit.not_found")
				}
				return oErr
			}
			if ou.TenantID != p.TenantID {
				return errcontract.NotFound("err.org_unit.not_found")
			}
		}

		expectedVersion := req.GetExpectedVersion()
		if expectedVersion <= 0 {
			expectedVersion = existing.Version
		}
		if _, uErr := q.UpdateTenantMembershipAdmin(ctx, db.UpdateTenantMembershipAdminParams{
			ID:               membershipID,
			Version:          expectedVersion,
			DefaultOrgUnitID: ouNull,
			JobTitle:         pgtype.Text{String: strings.TrimSpace(req.GetJobTitle()), Valid: strings.TrimSpace(req.GetJobTitle()) != ""},
			Roles:            roles,
			Status:           req.GetStatus(),
			UpdatedBy:        uuid.NullUUID{UUID: p.UserID, Valid: p.UserID != uuid.Nil},
		}); uErr != nil {
			if errors.Is(uErr, pgx.ErrNoRows) {
				return errcontract.VersionConflict("err.concurrency.version_conflict")
			}
			return uErr
		}

		var qErr error
		out, qErr = q.GetTenantMemberDetailed(ctx, membershipID)
		return qErr
	})
	if err != nil {
		return nil, err
	}

	return &adminv1.UpdateMemberResponse{Item: detailMemberRowToProto(out)}, nil
}

// ResetMemberPassword sets a new password for a member verified inside the admin's active tenant.
func (h *RPCHandler) ResetMemberPassword(ctx context.Context, req *adminv1.ResetMemberPasswordRequest) (*adminv1.ResetMemberPasswordResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	traceID, err := h.svc.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.users.manage", true)
	if err != nil {
		return nil, err
	}

	membershipID, err := uuid.Parse(strings.TrimSpace(req.GetMembershipId()))
	if err != nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}

	var targetUserID uuid.UUID
	err = h.svc.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		member, gErr := db.New(tx).GetTenantMemberDetailed(ctx, membershipID)
		if gErr != nil {
			if errors.Is(gErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.membership.not_found")
			}
			return gErr
		}
		targetUserID = member.UserID
		return nil
	})
	if err != nil {
		return nil, err
	}

	pwHash, err := iam.HashPassword(req.GetNewPassword())
	if err != nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}

	err = h.svc.txManager.WithinSystemTx(ctx, traceID, p.UserID, func(tx pgx.Tx) error {
		q := db.New(tx)
		u, uErr := q.GetUserByID(ctx, targetUserID)
		if uErr != nil {
			if errors.Is(uErr, pgx.ErrNoRows) {
				return errcontract.NotFound("err.user.not_found")
			}
			return uErr
		}
		_, upErr := q.UpdateUserPasswordHash(ctx, db.UpdateUserPasswordHashParams{
			ID:           u.ID,
			PasswordHash: pwHash,
			Version:      u.Version,
		})
		if errors.Is(upErr, pgx.ErrNoRows) {
			return errcontract.VersionConflict("err.concurrency.version_conflict")
		}
		return upErr
	})
	if err != nil {
		return nil, err
	}
	return &adminv1.ResetMemberPasswordResponse{}, nil
}

// ListPermissions lists the global permission catalog used in the Role × Permission matrix.
func (h *RPCHandler) ListPermissions(ctx context.Context, req *adminv1.ListPermissionsRequest) (*adminv1.ListPermissionsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	traceID, err := h.svc.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.roles.read", false)
	if err != nil {
		return nil, err
	}

	var rows []db.CorePermission
	err = h.svc.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListPermissionsCatalog(ctx)
		return qErr
	})
	if err != nil {
		return nil, err
	}

	items := make([]*adminv1.PermissionItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, &adminv1.PermissionItem{
			Code:        r.Code,
			Module:      r.Module,
			Resource:    r.Resource,
			Action:      r.Action,
			Description: r.Description,
		})
	}
	return &adminv1.ListPermissionsResponse{Items: items}, nil
}

// ListRoles returns visible active system and tenant-scoped roles.
func (h *RPCHandler) ListRoles(ctx context.Context, req *adminv1.ListRolesRequest) (*adminv1.ListRolesResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	traceID, err := h.svc.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.roles.read", false)
	if err != nil {
		return nil, err
	}

	var rows []db.CoreRole
	err = h.svc.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListActiveRoles(ctx)
		return qErr
	})
	if err != nil {
		return nil, err
	}

	items := make([]*adminv1.RoleItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, roleToProto(r))
	}
	return &adminv1.ListRolesResponse{Items: items}, nil
}

// UpsertRole creates or updates a custom tenant role with branch scope and permission rules.
func (h *RPCHandler) UpsertRole(ctx context.Context, req *adminv1.UpsertRoleRequest) (*adminv1.UpsertRoleResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	saved, err := h.svc.UpsertRole(ctx, iam.PrincipalFromContext(ctx), UpsertRoleInput{
		Code:            req.GetCode(),
		Name:            req.GetName(),
		Description:     req.GetDescription(),
		PermissionCodes: req.GetPermissionCodes(),
		BranchScope:     req.GetBranchScope(),
	})
	if err != nil {
		return nil, err
	}
	return &adminv1.UpsertRoleResponse{Item: roleToProto(saved)}, nil
}

// TestAccess simulates access evaluation ("Uji Hak Akses") for a target user, permission, and branch.
func (h *RPCHandler) TestAccess(ctx context.Context, req *adminv1.TestAccessRequest) (*adminv1.TestAccessResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	targetUserID, err := uuid.Parse(strings.TrimSpace(req.GetTargetUserId()))
	if err != nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	var resOUID uuid.UUID
	if raw := strings.TrimSpace(req.GetResourceOrgUnitId()); raw != "" {
		parsed, pErr := uuid.Parse(raw)
		if pErr != nil {
			return nil, errcontract.ValidationFailed("err.validation.failed")
		}
		resOUID = parsed
	}

	res, err := h.svc.TestAccess(ctx, iam.PrincipalFromContext(ctx), targetUserID, req.GetPermissionCode(), resOUID)
	if err != nil {
		return nil, err
	}
	return &adminv1.TestAccessResponse{
		Allowed:              res.Allowed,
		ReasonI18NKey:        res.ReasonI18nKey,
		MatchedRoles:         res.MatchedRoles,
		EffectiveBranchScope: res.EffectiveBranchScope,
	}, nil
}

// ListAuditLogs queries immutable tenant audit logs with actor/impersonation filters.
func (h *RPCHandler) ListAuditLogs(ctx context.Context, req *adminv1.ListAuditLogsRequest) (*adminv1.ListAuditLogsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	traceID, err := h.svc.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.audit.read", false)
	if err != nil {
		return nil, err
	}

	limit := req.GetLimit()
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	var tableParam pgtype.Text
	if tbl := strings.TrimSpace(req.GetTableName()); tbl != "" {
		if dot := strings.LastIndex(tbl, "."); dot >= 0 && dot < len(tbl)-1 {
			tbl = tbl[dot+1:]
		}
		tableParam = pgtype.Text{String: tbl, Valid: true}
	}

	var actionParam pgtype.Text
	if act := strings.TrimSpace(req.GetAction()); act != "" {
		actionParam = pgtype.Text{String: act, Valid: true}
	}

	var traceParam pgtype.Text
	if tr := strings.TrimSpace(req.GetTraceId()); tr != "" {
		traceParam = pgtype.Text{String: tr, Valid: true}
	}

	var userParam uuid.NullUUID
	if raw := strings.TrimSpace(req.GetUserId()); raw != "" {
		parsed, pErr := uuid.Parse(raw)
		if pErr != nil {
			return nil, errcontract.ValidationFailed("err.validation.failed")
		}
		userParam = uuid.NullUUID{UUID: parsed, Valid: true}
	}

	var actorParam uuid.NullUUID
	if raw := strings.TrimSpace(req.GetActorUserId()); raw != "" {
		parsed, pErr := uuid.Parse(raw)
		if pErr != nil {
			return nil, errcontract.ValidationFailed("err.validation.failed")
		}
		actorParam = uuid.NullUUID{UUID: parsed, Valid: true}
	}

	var beforeSeqParam pgtype.Int8
	if req.GetBeforeSeq() > 0 {
		beforeSeqParam = pgtype.Int8{Int64: req.GetBeforeSeq(), Valid: true}
	}

	var rows []db.ListAuditLogsFilteredRow
	err = h.svc.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListAuditLogsFiltered(ctx, db.ListAuditLogsFilteredParams{
			Limit:            limit + 1,
			TableName:        tableParam,
			Action:           actionParam,
			TraceID:          traceParam,
			UserID:           userParam,
			ActorUserID:      actorParam,
			ImpersonatedOnly: req.GetImpersonatedOnly(),
			BeforeSeq:        beforeSeqParam,
		})
		return qErr
	})
	if err != nil {
		return nil, err
	}

	hasMore := len(rows) > int(limit)
	if hasMore {
		rows = rows[:limit]
	}

	items := make([]*adminv1.AuditLogItem, 0, len(rows))
	var nextBeforeSeq int64
	for _, r := range rows {
		items = append(items, auditLogToProto(r))
		nextBeforeSeq = r.Seq
	}
	return &adminv1.ListAuditLogsResponse{
		Items:         items,
		NextBeforeSeq: nextBeforeSeq,
		HasMore:       hasMore,
	}, nil
}

// ListJobs returns River jobs scoped strictly to the caller's active tenant.
func (h *RPCHandler) ListJobs(ctx context.Context, req *adminv1.ListJobsRequest) (*adminv1.ListJobsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	traceID, err := h.svc.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.jobs.manage", false)
	if err != nil {
		return nil, err
	}

	limit := req.GetLimit()
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	var stateParam pgtype.Text
	if st := strings.TrimSpace(req.GetState()); st != "" {
		stateParam = pgtype.Text{String: st, Valid: true}
	}
	var queueParam pgtype.Text
	if q := strings.TrimSpace(req.GetQueue()); q != "" {
		queueParam = pgtype.Text{String: q, Valid: true}
	}

	tenantStr := p.TenantID.String()
	var (
		rows   []db.ListTenantRiverJobsRow
		counts []db.CountTenantRiverJobsByStateRow
	)
	err = h.svc.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		q := db.New(tx)
		var qErr error
		rows, qErr = q.ListTenantRiverJobs(ctx, db.ListTenantRiverJobsParams{
			Limit:    limit,
			TenantID: tenantStr,
			State:    stateParam,
			Queue:    queueParam,
		})
		if qErr != nil {
			return qErr
		}
		counts, qErr = q.CountTenantRiverJobsByState(ctx, tenantStr)
		return qErr
	})
	if err != nil {
		return nil, err
	}

	items := make([]*adminv1.JobItem, 0, len(rows))
	for _, r := range rows {
		items = append(items, &adminv1.JobItem{
			Id:          r.ID,
			Kind:        r.Kind,
			Queue:       r.Queue,
			State:       r.State,
			Attempt:     int32(r.Attempt),
			MaxAttempts: int32(r.MaxAttempts),
			Priority:    int32(r.Priority),
			ArgsJson:    r.ArgsJson,
			LastError:   r.LastError,
			CreatedAt:   tsPtr(r.CreatedAt),
			ScheduledAt: tsPtr(r.ScheduledAt),
			AttemptedAt: tsPtr(r.AttemptedAt),
			FinalizedAt: tsPtr(r.FinalizedAt),
		})
	}
	stateCounts := make(map[string]int64, len(counts))
	for _, c := range counts {
		stateCounts[c.State] = c.Total
	}
	return &adminv1.ListJobsResponse{
		Items:       items,
		StateCounts: stateCounts,
	}, nil
}

// RetryJob schedules an eligible failed/cancelled/scheduled tenant job for immediate retry.
func (h *RPCHandler) RetryJob(ctx context.Context, req *adminv1.RetryJobRequest) (*adminv1.RetryJobResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	traceID, err := h.svc.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.jobs.manage", false)
	if err != nil {
		return nil, err
	}

	var updated db.RetryTenantRiverJobRow
	err = h.svc.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		var qErr error
		updated, qErr = db.New(tx).RetryTenantRiverJob(ctx, db.RetryTenantRiverJobParams{
			ID:       req.GetJobId(),
			TenantID: p.TenantID.String(),
		})
		if errors.Is(qErr, pgx.ErrNoRows) {
			return errcontract.InvalidStateTransition("err.admin.job_not_actionable")
		}
		return qErr
	})
	if err != nil {
		return nil, err
	}

	return &adminv1.RetryJobResponse{
		Item: &adminv1.JobItem{
			Id:          updated.ID,
			Kind:        updated.Kind,
			Queue:       updated.Queue,
			State:       updated.State,
			Attempt:     int32(updated.Attempt),
			MaxAttempts: int32(updated.MaxAttempts),
			Priority:    int32(updated.Priority),
			ArgsJson:    updated.ArgsJson,
			LastError:   updated.LastError,
			CreatedAt:   tsPtr(updated.CreatedAt),
			ScheduledAt: tsPtr(updated.ScheduledAt),
			AttemptedAt: tsPtr(updated.AttemptedAt),
			FinalizedAt: tsPtr(updated.FinalizedAt),
		},
	}, nil
}

// CancelJob cancels an eligible pending/available/scheduled/retryable tenant job.
func (h *RPCHandler) CancelJob(ctx context.Context, req *adminv1.CancelJobRequest) (*adminv1.CancelJobResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p := iam.PrincipalFromContext(ctx)
	traceID, err := h.svc.authorizeTenantOrImpersonateGuard(ctx, p, "core.admin.jobs.manage", false)
	if err != nil {
		return nil, err
	}

	var updated db.CancelTenantRiverJobRow
	err = h.svc.txManager.WithinTx(ctx, p.ToTxContext(traceID), func(tx pgx.Tx) error {
		var qErr error
		updated, qErr = db.New(tx).CancelTenantRiverJob(ctx, db.CancelTenantRiverJobParams{
			ID:       req.GetJobId(),
			TenantID: p.TenantID.String(),
		})
		if errors.Is(qErr, pgx.ErrNoRows) {
			return errcontract.InvalidStateTransition("err.admin.job_not_actionable")
		}
		return qErr
	})
	if err != nil {
		return nil, err
	}

	return &adminv1.CancelJobResponse{
		Item: &adminv1.JobItem{
			Id:          updated.ID,
			Kind:        updated.Kind,
			Queue:       updated.Queue,
			State:       updated.State,
			Attempt:     int32(updated.Attempt),
			MaxAttempts: int32(updated.MaxAttempts),
			Priority:    int32(updated.Priority),
			ArgsJson:    updated.ArgsJson,
			LastError:   updated.LastError,
			CreatedAt:   tsPtr(updated.CreatedAt),
			ScheduledAt: tsPtr(updated.ScheduledAt),
			AttemptedAt: tsPtr(updated.AttemptedAt),
			FinalizedAt: tsPtr(updated.FinalizedAt),
		},
	}, nil
}

func orgUnitToProto(o db.CoreOrgUnit) *adminv1.OrgUnitItem {
	var parentID string
	if o.ParentID.Valid {
		parentID = o.ParentID.UUID.String()
	}
	return &adminv1.OrgUnitItem{
		Id:          o.ID.String(),
		TenantId:    o.TenantID.String(),
		ParentId:    parentID,
		Kind:        o.Kind,
		Code:        o.Code,
		Name:        o.Name,
		Description: o.Description.String,
		Path:        o.Path,
		Version:     o.Version,
	}
}

func listMemberRowToProto(r db.ListTenantMembersDetailedRow) *adminv1.MemberItem {
	var ouID string
	if r.DefaultOrgUnitID.Valid {
		ouID = r.DefaultOrgUnitID.UUID.String()
	}
	return &adminv1.MemberItem{
		MembershipId:     r.ID.String(),
		TenantId:         r.TenantID.String(),
		UserId:           r.UserID.String(),
		Email:            r.Email,
		DisplayName:      r.DisplayName,
		DefaultOrgUnitId: ouID,
		OrgUnitCode:      r.OrgUnitCode,
		OrgUnitName:      r.OrgUnitName,
		JobTitle:         r.JobTitle.String,
		Roles:            slices.Clone(r.Roles),
		Status:           r.Status,
		UserActive:       r.UserActive,
		Locale:           r.Locale,
		Timezone:         r.Timezone,
		Version:          r.Version,
		UpdatedAt:        tsPtr(r.UpdatedAt),
	}
}

func detailMemberRowToProto(r db.GetTenantMemberDetailedRow) *adminv1.MemberItem {
	var ouID string
	if r.DefaultOrgUnitID.Valid {
		ouID = r.DefaultOrgUnitID.UUID.String()
	}
	return &adminv1.MemberItem{
		MembershipId:     r.ID.String(),
		TenantId:         r.TenantID.String(),
		UserId:           r.UserID.String(),
		Email:            r.Email,
		DisplayName:      r.DisplayName,
		DefaultOrgUnitId: ouID,
		OrgUnitCode:      r.OrgUnitCode,
		OrgUnitName:      r.OrgUnitName,
		JobTitle:         r.JobTitle.String,
		Roles:            slices.Clone(r.Roles),
		Status:           r.Status,
		UserActive:       r.UserActive,
		Locale:           r.Locale,
		Timezone:         r.Timezone,
		Version:          r.Version,
		UpdatedAt:        tsPtr(r.UpdatedAt),
	}
}

func roleToProto(r db.CoreRole) *adminv1.RoleItem {
	var tenantID string
	if r.TenantID.Valid {
		tenantID = r.TenantID.UUID.String()
	}
	return &adminv1.RoleItem{
		Id:              r.ID.String(),
		TenantId:        tenantID,
		Code:            r.Code,
		Name:            r.Name,
		Description:     r.Description.String,
		IsSystem:        r.IsSystem,
		PermissionCodes: slices.Clone(r.PermissionCodes),
		BranchScope:     r.BranchScope,
		Version:         r.Version,
		UpdatedAt:       tsPtr(r.UpdatedAt),
	}
}

func auditLogToProto(r db.ListAuditLogsFilteredRow) *adminv1.AuditLogItem {
	var tenantID, userID, actorID, recordID string
	if r.TenantID.Valid {
		tenantID = r.TenantID.UUID.String()
	}
	if r.UserID.Valid {
		userID = r.UserID.UUID.String()
	}
	if r.ActorUserID.Valid {
		actorID = r.ActorUserID.UUID.String()
	}
	if r.RecordID.Valid {
		recordID = r.RecordID.UUID.String()
	}
	return &adminv1.AuditLogItem{
		Seq:              r.Seq,
		Id:               r.ID.String(),
		TenantId:         tenantID,
		UserId:           userID,
		UserEmail:        r.UserEmail,
		UserDisplayName:  r.UserDisplayName,
		ActorUserId:      actorID,
		ActorEmail:       r.ActorEmail,
		ActorDisplayName: r.ActorDisplayName,
		PrincipalType:    r.PrincipalType,
		TraceId:          r.TraceID.String,
		SchemaName:       r.SchemaName,
		TableName:        r.TableName,
		RecordId:         recordID,
		Action:           r.Action,
		OldDataJson:      string(r.OldData),
		NewDataJson:      string(r.NewData),
		CreatedAt:        tsPtr(r.CreatedAt),
	}
}

func tsPtr(t pgtype.Timestamptz) *timestamppb.Timestamp {
	if !t.Valid {
		return nil
	}
	return timestamppb.New(t.Time)
}
