package helpdesk

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/seeder"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

// DemoPassword is the shared local development password for Helpdesk demo accounts.
// Strictly intended for local demo seeding; production deployments must provision users externally.
const DemoPassword = "YggdrasilDemo!2026"

// DemoFixtures holds deterministic UUIDv7 identifiers for seeded Helpdesk demo entities.
type DemoFixtures struct {
	AcmeTenantID          uuid.UUID
	GlobexTenantID        uuid.UUID
	AcmeCompanyID         uuid.UUID
	JakartaBranchID       uuid.UUID
	BandungBranchID       uuid.UUID
	GlobexCompanyID       uuid.UUID
	SurabayaBranchID      uuid.UUID
	SupervisorUserID      uuid.UUID
	AgentJakartaUserID    uuid.UUID
	AgentBandungUserID    uuid.UUID
	AgentSurabayaUserID   uuid.UUID
	AdminUserID           uuid.UUID
	SupervisorAcmeMemID   uuid.UUID
	SupervisorGlobexMemID uuid.UUID
	AgentJakartaMemID     uuid.UUID
	AgentBandungMemID     uuid.UUID
	AgentSurabayaMemID    uuid.UUID
	AdminAcmeMemID        uuid.UUID
	AdminGlobexMemID      uuid.UUID
	TicketIDs             []uuid.UUID
}

// GetDemoFixtures returns a copy of the deterministic UUIDv7 demo fixture identifiers.
func GetDemoFixtures() DemoFixtures {
	return DemoFixtures{
		AcmeTenantID:          uuid.MustParse("01930000-0001-7000-8000-000000000101"),
		GlobexTenantID:        uuid.MustParse("01930000-0001-7000-8000-000000000102"),
		AcmeCompanyID:         uuid.MustParse("01930000-0002-7000-8000-000000000201"),
		JakartaBranchID:       uuid.MustParse("01930000-0002-7000-8000-000000000202"),
		BandungBranchID:       uuid.MustParse("01930000-0002-7000-8000-000000000203"),
		GlobexCompanyID:       uuid.MustParse("01930000-0002-7000-8000-000000000204"),
		SurabayaBranchID:      uuid.MustParse("01930000-0002-7000-8000-000000000205"),
		SupervisorUserID:      uuid.MustParse("01930000-0003-7000-8000-000000000301"),
		AgentJakartaUserID:    uuid.MustParse("01930000-0003-7000-8000-000000000302"),
		AgentBandungUserID:    uuid.MustParse("01930000-0003-7000-8000-000000000303"),
		AgentSurabayaUserID:   uuid.MustParse("01930000-0003-7000-8000-000000000304"),
		AdminUserID:           uuid.MustParse("01930000-0003-7000-8000-000000000305"),
		SupervisorAcmeMemID:   uuid.MustParse("01930000-0004-7000-8000-000000000401"),
		SupervisorGlobexMemID: uuid.MustParse("01930000-0004-7000-8000-000000000402"),
		AgentJakartaMemID:     uuid.MustParse("01930000-0004-7000-8000-000000000403"),
		AgentBandungMemID:     uuid.MustParse("01930000-0004-7000-8000-000000000404"),
		AgentSurabayaMemID:    uuid.MustParse("01930000-0004-7000-8000-000000000405"),
		AdminAcmeMemID:        uuid.MustParse("01930000-0004-7000-8000-000000000406"),
		AdminGlobexMemID:      uuid.MustParse("01930000-0004-7000-8000-000000000407"),
		TicketIDs: []uuid.UUID{
			uuid.MustParse("01930000-0005-7000-8000-000000000501"),
			uuid.MustParse("01930000-0005-7000-8000-000000000502"),
			uuid.MustParse("01930000-0005-7000-8000-000000000503"),
			uuid.MustParse("01930000-0005-7000-8000-000000000504"),
			uuid.MustParse("01930000-0005-7000-8000-000000000505"),
			uuid.MustParse("01930000-0005-7000-8000-000000000506"),
		},
	}
}

type demoUserSpec struct {
	id          uuid.UUID
	email       string
	displayName string
}

type demoOrgUnitSpec struct {
	id       uuid.UUID
	parentID uuid.NullUUID
	kind     string
	code     string
	name     string
}

type demoTicketSpec struct {
	id          uuid.UUID
	orgUnitID   uuid.UUID
	ticketNo    string
	title       string
	description string
	status      string
	priority    int16
	costMinor   int64
	currency    string
	requesterID uuid.UUID
	assigneeID  uuid.NullUUID
	commentID   uuid.UUID
	commentBody string
}

// SeedDemoData idempotently provisions two tenants (Acme Corp, Globex Industries),
// org units, four demo users across branches, memberships, groups, Cedar policies,
// and six demo tickets with initial comments.
func SeedDemoData(ctx context.Context, txm *txmanager.TxManager, logger *slog.Logger) error {
	if txm == nil {
		return errors.New("helpdesk: txmanager is required for demo seeding")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	traceID := obs.TraceIDFromContext(ctx)
	if !obs.IsSafeTraceID(traceID) {
		traceID = "helpdesk-demo-seed"
	}

	fx := GetDemoFixtures()
	runner, err := seeder.New(txm, logger)
	if err != nil {
		return err
	}

	resolvedUsers, err := seedDemoUsers(ctx, txm, traceID, fx)
	if err != nil {
		return err
	}

	if err := seedGlobalPolicies(ctx, runner, traceID); err != nil {
		return err
	}

	if err := seedAcmeTenant(ctx, runner, traceID, fx, resolvedUsers); err != nil {
		return err
	}
	if err := seedGlobexTenant(ctx, runner, traceID, fx, resolvedUsers); err != nil {
		return err
	}
	if err := seedV2OperationalData(ctx, runner, traceID, fx, resolvedUsers); err != nil {
		return err
	}
	return nil
}

func seedDemoUsers(ctx context.Context, txm *txmanager.TxManager, traceID string, fx DemoFixtures) (map[string]uuid.UUID, error) {
	specs := []demoUserSpec{
		{id: fx.SupervisorUserID, email: "supervisor@acme.test", displayName: "Sari Supervisor"},
		{id: fx.AgentJakartaUserID, email: "agent.jkt@acme.test", displayName: "Joko Jakarta"},
		{id: fx.AgentBandungUserID, email: "agent.bdg@acme.test", displayName: "Budi Bandung"},
		{id: fx.AgentSurabayaUserID, email: "agent.sby@globex.test", displayName: "Sinta Surabaya"},
		{id: fx.AdminUserID, email: "admin@acme.test", displayName: "Andi Admin"},
	}

	resolved := make(map[string]uuid.UUID, len(specs))
	err := txm.WithinSystemTx(ctx, traceID, uuid.Nil, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(pg_catalog.hashtext('helpdesk.demo.users'), 1)`); err != nil {
			return fmt.Errorf("helpdesk: acquire user seed lock: %w", err)
		}

		q := db.New(tx)
		for _, spec := range specs {
			existing, err := q.GetUserByEmail(ctx, spec.email)
			if err == nil {
				resolved[spec.email] = existing.ID
				continue
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return fmt.Errorf("helpdesk: lookup user %s: %w", spec.email, err)
			}

			pwHash, err := iam.HashPassword(DemoPassword)
			if err != nil {
				return fmt.Errorf("helpdesk: hash demo password: %w", err)
			}
			if _, err := tx.Exec(ctx, `
INSERT INTO core.users (id, email, password_hash, display_name, locale, timezone, is_active)
VALUES ($1, $2, $3, $4, 'id-ID', 'Asia/Jakarta', true)
ON CONFLICT DO NOTHING`,
				spec.id, spec.email, pwHash, spec.displayName,
			); err != nil {
				return fmt.Errorf("helpdesk: insert user %s: %w", spec.email, err)
			}

			inserted, err := q.GetUserByEmail(ctx, spec.email)
			if err != nil {
				return fmt.Errorf("helpdesk: resolve user %s after insert: %w", spec.email, err)
			}
			resolved[spec.email] = inserted.ID
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resolved, nil
}

func seedGlobalPolicies(ctx context.Context, runner *seeder.Runner, traceID string) error {
	policies := DefaultHelpdeskPolicies()
	return runner.RunGlobal(ctx, traceID, seeder.Seed{
		Key:          "helpdesk.cedar.policies.v1",
		TenantScoped: false,
		Checksum:     seeder.ChecksumBytes(policies),
		Run: func(ctx context.Context, tx pgx.Tx) error {
			const policyCode = "helpdesk-default-v1"
			var existingID uuid.UUID
			err := tx.QueryRow(ctx, `
SELECT id FROM core.cedar_policies
WHERE tenant_id IS NULL AND policy_id = $1 AND deleted_at IS NULL`,
				policyCode,
			).Scan(&existingID)
			if err == nil {
				_, err = tx.Exec(ctx, `
UPDATE core.cedar_policies
SET name = $2, description = $3, cedar_text = $4, is_active = true
WHERE id = $1`,
					existingID,
					"Helpdesk Default Policies",
					"Default Cedar policy catalog for Core IAM and Helpdesk module",
					string(policies),
				)
				return err
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return err
			}

			polUUID := uuid.MustParse("01930000-0006-7000-8000-000000000601")
			_, err = tx.Exec(ctx, `
INSERT INTO core.cedar_policies (id, tenant_id, policy_id, name, description, cedar_text, is_active)
VALUES ($1, NULL, $2, $3, $4, $5, true)
ON CONFLICT DO NOTHING`,
				polUUID,
				policyCode,
				"Helpdesk Default Policies",
				"Default Cedar policy catalog for Core IAM and Helpdesk module",
				string(policies),
			)
			return err
		},
	})
}

func seedAcmeTenant(
	ctx context.Context,
	runner *seeder.Runner,
	traceID string,
	fx DemoFixtures,
	users map[string]uuid.UUID,
) error {
	supUserID := users["supervisor@acme.test"]
	jktUserID := users["agent.jkt@acme.test"]
	bdgUserID := users["agent.bdg@acme.test"]

	tc := txmanager.TxContext{
		TenantID:      fx.AcmeTenantID,
		UserID:        supUserID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalSystem,
	}

	checksum := seeder.ChecksumBytes([]byte("acme-demo-v1"), []byte(fx.AcmeTenantID.String()))
	return runner.RunForTenant(ctx, tc, seeder.Seed{
		Key:          "helpdesk.demo.acme.v1",
		TenantScoped: true,
		Checksum:     checksum,
		Run: func(ctx context.Context, tx pgx.Tx) error {
			if err := ensureTenantRow(ctx, tx, fx.AcmeTenantID, "acme", "Acme Corp"); err != nil {
				return err
			}

			orgUnits := []demoOrgUnitSpec{
				{id: fx.AcmeCompanyID, kind: "company", code: "ACME_HQ", name: "Acme HQ"},
				{id: fx.JakartaBranchID, parentID: uuid.NullUUID{UUID: fx.AcmeCompanyID, Valid: true}, kind: "branch", code: "JKT_HQ", name: "Jakarta HQ"},
				{id: fx.BandungBranchID, parentID: uuid.NullUUID{UUID: fx.AcmeCompanyID, Valid: true}, kind: "branch", code: "BDG_01", name: "Bandung Branch"},
			}
			if err := ensureOrgUnits(ctx, tx, fx.AcmeTenantID, orgUnits); err != nil {
				return err
			}

			supMemID, err := ensureMembership(ctx, tx, fx.SupervisorAcmeMemID, fx.AcmeTenantID, supUserID, fx.JakartaBranchID, "IT Operations Supervisor", []string{"supervisor"})
			if err != nil {
				return err
			}
			jktMemID, err := ensureMembership(ctx, tx, fx.AgentJakartaMemID, fx.AcmeTenantID, jktUserID, fx.JakartaBranchID, "Jakarta Support Agent", []string{"agent"})
			if err != nil {
				return err
			}
			bdgMemID, err := ensureMembership(ctx, tx, fx.AgentBandungMemID, fx.AcmeTenantID, bdgUserID, fx.BandungBranchID, "Bandung Support Agent", []string{"agent"})
			if err != nil {
				return err
			}

			if err := ensureGroupWithMembers(ctx, tx, fx.AcmeTenantID, uuid.MustParse("01930000-0007-7000-8000-000000000701"), uuid.NullUUID{}, "ACME_SUPERVISORS", "Acme Supervisors", []string{"supervisor"},
				groupMemberPair{membershipID: supMemID, role: "lead", rowID: uuid.MustParse("01930000-0008-7000-8000-000000000801")},
			); err != nil {
				return err
			}
			if err := ensureGroupWithMembers(ctx, tx, fx.AcmeTenantID, uuid.MustParse("01930000-0007-7000-8000-000000000702"), uuid.NullUUID{UUID: fx.JakartaBranchID, Valid: true}, "ACME_JKT_DESK", "Jakarta Support Desk", []string{"agent"},
				groupMemberPair{membershipID: jktMemID, role: "member", rowID: uuid.MustParse("01930000-0008-7000-8000-000000000802")},
			); err != nil {
				return err
			}
			if err := ensureGroupWithMembers(ctx, tx, fx.AcmeTenantID, uuid.MustParse("01930000-0007-7000-8000-000000000703"), uuid.NullUUID{UUID: fx.BandungBranchID, Valid: true}, "ACME_BDG_DESK", "Bandung Support Desk", []string{"agent"},
				groupMemberPair{membershipID: bdgMemID, role: "member", rowID: uuid.MustParse("01930000-0008-7000-8000-000000000803")},
			); err != nil {
				return err
			}

			tickets := []demoTicketSpec{
				{
					id: fx.TicketIDs[0], orgUnitID: fx.JakartaBranchID, ticketNo: "TKT-2026-0001",
					title:       "Core router packet loss in Jakarta HQ",
					description: "Intermittent 15% packet loss on floor 8 uplink switch since 09:00 WIB.",
					status:      "open", priority: 1, costMinor: 15000000, currency: "IDR",
					requesterID: jktMemID, assigneeID: uuid.NullUUID{UUID: supMemID, Valid: true},
					commentID:   uuid.MustParse("01930000-0009-7000-8000-000000000901"),
					commentBody: "Escalated to Jakarta network team for SFP transceiver check.",
				},
				{
					id: fx.TicketIDs[1], orgUnitID: fx.JakartaBranchID, ticketNo: "TKT-2026-0002",
					title:       "POS thermal printer offline at Lobby Desk",
					description: "USB thermal receipt printer fails handshake after workstation reboot.",
					status:      "in_progress", priority: 2, costMinor: 45000000, currency: "IDR",
					requesterID: jktMemID, assigneeID: uuid.NullUUID{UUID: jktMemID, Valid: true},
					commentID:   uuid.MustParse("01930000-0009-7000-8000-000000000902"),
					commentBody: "Spare USB cable and driver reinstall scheduled.",
				},
				{
					id: fx.TicketIDs[2], orgUnitID: fx.BandungBranchID, ticketNo: "TKT-2026-0003",
					title:       "VPN MFA token resync for Bandung finance",
					description: "Hardware TOTP token drifted beyond two windows.",
					status:      "resolved", priority: 3, costMinor: 7500050, currency: "IDR",
					requesterID: bdgMemID, assigneeID: uuid.NullUUID{UUID: bdgMemID, Valid: true},
					commentID:   uuid.MustParse("01930000-0009-7000-8000-000000000903"),
					commentBody: "Token resynchronized and verified login.",
				},
				{
					id: fx.TicketIDs[3], orgUnitID: fx.BandungBranchID, ticketNo: "TKT-2026-0004",
					title:       "Quarterly badge reader firmware audit",
					description: "Routine compliance check for Bandung ground floor turnstiles.",
					status:      "closed", priority: 4, costMinor: 0, currency: "IDR",
					requesterID: supMemID, assigneeID: uuid.NullUUID{UUID: bdgMemID, Valid: true},
					commentID:   uuid.MustParse("01930000-0009-7000-8000-000000000904"),
					commentBody: "All turnstile readers verified on latest firmware.",
				},
			}
			if err := ensureTicketsAndComments(ctx, tx, fx.AcmeTenantID, supUserID, tickets); err != nil {
				return err
			}
			return ensureTicketSequenceBaseline(ctx, tx, fx.AcmeTenantID, 4)
		},
	})
}

func seedGlobexTenant(
	ctx context.Context,
	runner *seeder.Runner,
	traceID string,
	fx DemoFixtures,
	users map[string]uuid.UUID,
) error {
	supUserID := users["supervisor@acme.test"]
	sbyUserID := users["agent.sby@globex.test"]

	tc := txmanager.TxContext{
		TenantID:      fx.GlobexTenantID,
		UserID:        supUserID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalSystem,
	}

	checksum := seeder.ChecksumBytes([]byte("globex-demo-v1"), []byte(fx.GlobexTenantID.String()))
	return runner.RunForTenant(ctx, tc, seeder.Seed{
		Key:          "helpdesk.demo.globex.v1",
		TenantScoped: true,
		Checksum:     checksum,
		Run: func(ctx context.Context, tx pgx.Tx) error {
			if err := ensureTenantRow(ctx, tx, fx.GlobexTenantID, "globex", "Globex Industries"); err != nil {
				return err
			}

			orgUnits := []demoOrgUnitSpec{
				{id: fx.GlobexCompanyID, kind: "company", code: "GLX_HQ", name: "Globex HQ"},
				{id: fx.SurabayaBranchID, parentID: uuid.NullUUID{UUID: fx.GlobexCompanyID, Valid: true}, kind: "branch", code: "SBY_01", name: "Surabaya Hub"},
			}
			if err := ensureOrgUnits(ctx, tx, fx.GlobexTenantID, orgUnits); err != nil {
				return err
			}

			supMemID, err := ensureMembership(ctx, tx, fx.SupervisorGlobexMemID, fx.GlobexTenantID, supUserID, fx.SurabayaBranchID, "Regional Supervisor", []string{"supervisor"})
			if err != nil {
				return err
			}
			sbyMemID, err := ensureMembership(ctx, tx, fx.AgentSurabayaMemID, fx.GlobexTenantID, sbyUserID, fx.SurabayaBranchID, "Surabaya Hub Agent", []string{"agent"})
			if err != nil {
				return err
			}

			if err := ensureGroupWithMembers(ctx, tx, fx.GlobexTenantID, uuid.MustParse("01930000-0007-7000-8000-000000000704"), uuid.NullUUID{UUID: fx.SurabayaBranchID, Valid: true}, "GLX_SBY_DESK", "Surabaya Support Desk", []string{"agent"},
				groupMemberPair{membershipID: supMemID, role: "lead", rowID: uuid.MustParse("01930000-0008-7000-8000-000000000804")},
				groupMemberPair{membershipID: sbyMemID, role: "member", rowID: uuid.MustParse("01930000-0008-7000-8000-000000000805")},
			); err != nil {
				return err
			}

			tickets := []demoTicketSpec{
				{
					id: fx.TicketIDs[4], orgUnitID: fx.SurabayaBranchID, ticketNo: "TKT-2026-0001",
					title:       "Warehouse barcode scanner Wi-Fi roam drop",
					description: "Handheld scanners disconnect moving between Loading Bay A and B.",
					status:      "open", priority: 1, costMinor: 32000000, currency: "IDR",
					requesterID: sbyMemID, assigneeID: uuid.NullUUID{UUID: supMemID, Valid: true},
					commentID:   uuid.MustParse("01930000-0009-7000-8000-000000000905"),
					commentBody: "Inspecting AP channel overlap in Surabaya warehouse.",
				},
				{
					id: fx.TicketIDs[5], orgUnitID: fx.SurabayaBranchID, ticketNo: "TKT-2026-0002",
					title:       "ERP label spooler queue stuck on Port 9100",
					description: "Shipping label print jobs remain spooled after shift change.",
					status:      "in_progress", priority: 2, costMinor: 12500000, currency: "IDR",
					requesterID: supMemID, assigneeID: uuid.NullUUID{UUID: sbyMemID, Valid: true},
					commentID:   uuid.MustParse("01930000-0009-7000-8000-000000000906"),
					commentBody: "Restarted spooler service and testing batch output.",
				},
			}
			if err := ensureTicketsAndComments(ctx, tx, fx.GlobexTenantID, supUserID, tickets); err != nil {
				return err
			}
			return ensureTicketSequenceBaseline(ctx, tx, fx.GlobexTenantID, 2)
		},
	})
}

func ensureTenantRow(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, slug, name string) error {
	_, err := tx.Exec(ctx, `
INSERT INTO core.tenants (id, slug, name, status, theme_tokens)
VALUES ($1, $2, $3, 'active', '{}'::jsonb)
ON CONFLICT DO NOTHING`,
		tenantID, slug, name,
	)
	if err != nil {
		return fmt.Errorf("helpdesk: insert tenant %s: %w", slug, err)
	}
	return nil
}

func ensureOrgUnits(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, units []demoOrgUnitSpec) error {
	for _, u := range units {
		_, err := tx.Exec(ctx, `
INSERT INTO core.org_units (id, tenant_id, parent_id, kind, code, name)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT DO NOTHING`,
			u.id, tenantID, u.parentID, u.kind, u.code, u.name,
		)
		if err != nil {
			return fmt.Errorf("helpdesk: insert org_unit %s: %w", u.code, err)
		}
	}
	return nil
}

func ensureMembership(
	ctx context.Context,
	tx pgx.Tx,
	memID, tenantID, userID, defaultOrgUnitID uuid.UUID,
	jobTitle string,
	roles []string,
) (uuid.UUID, error) {
	_, err := tx.Exec(ctx, `
INSERT INTO core.tenant_memberships (id, tenant_id, user_id, default_org_unit_id, job_title, roles, status)
VALUES ($1, $2, $3, $4, $5, $6, 'active')
ON CONFLICT DO NOTHING`,
		memID, tenantID, userID, defaultOrgUnitID, pgtype.Text{String: jobTitle, Valid: true}, slices.Clone(roles),
	)
	if err != nil {
		return uuid.Nil, fmt.Errorf("helpdesk: insert membership %s: %w", memID, err)
	}

	var resolvedID uuid.UUID
	if err := tx.QueryRow(ctx, `
SELECT id FROM core.tenant_memberships
WHERE tenant_id = $1 AND user_id = $2 AND deleted_at IS NULL`,
		tenantID, userID,
	).Scan(&resolvedID); err != nil {
		return uuid.Nil, fmt.Errorf("helpdesk: resolve membership for user %s: %w", userID, err)
	}
	return resolvedID, nil
}

type groupMemberPair struct {
	rowID        uuid.UUID
	membershipID uuid.UUID
	role         string
}

func ensureGroupWithMembers(
	ctx context.Context,
	tx pgx.Tx,
	tenantID, groupID uuid.UUID,
	orgUnitID uuid.NullUUID,
	code, name string,
	roles []string,
	members ...groupMemberPair,
) error {
	if _, err := tx.Exec(ctx, `
INSERT INTO core.groups (id, tenant_id, org_unit_id, code, name, roles)
VALUES ($1, $2, $3, $4, $5, $6)
ON CONFLICT DO NOTHING`,
		groupID, tenantID, orgUnitID, code, name, slices.Clone(roles),
	); err != nil {
		return fmt.Errorf("helpdesk: insert group %s: %w", code, err)
	}

	var resolvedGroupID uuid.UUID
	if err := tx.QueryRow(ctx, `
SELECT id FROM core.groups
WHERE tenant_id = $1 AND lower(code) = lower($2) AND deleted_at IS NULL`,
		tenantID, code,
	).Scan(&resolvedGroupID); err != nil {
		return fmt.Errorf("helpdesk: resolve group %s: %w", code, err)
	}

	for _, m := range members {
		if _, err := tx.Exec(ctx, `
INSERT INTO core.group_members (id, tenant_id, group_id, membership_id, role_in_group)
VALUES ($1, $2, $3, $4, $5)
ON CONFLICT DO NOTHING`,
			m.rowID, tenantID, resolvedGroupID, m.membershipID, m.role,
		); err != nil {
			return fmt.Errorf("helpdesk: insert group member %s: %w", m.membershipID, err)
		}
	}
	return nil
}

func ensureTicketsAndComments(
	ctx context.Context,
	tx pgx.Tx,
	tenantID, actorUserID uuid.UUID,
	tickets []demoTicketSpec,
) error {
	actor := uuid.NullUUID{UUID: actorUserID, Valid: actorUserID != uuid.Nil}
	for _, tk := range tickets {
		if _, err := tx.Exec(ctx, `
INSERT INTO app_helpdesk.tickets (
  id, tenant_id, org_unit_id, ticket_no, title, description,
  status, priority, estimated_cost_minor, currency_code,
  requester_membership_id, assignee_membership_id, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6,
  $7, $8, $9, $10,
  $11, $12, $13, $14
) ON CONFLICT DO NOTHING`,
			tk.id, tenantID, tk.orgUnitID, tk.ticketNo, tk.title, tk.description,
			tk.status, tk.priority, tk.costMinor, tk.currency,
			tk.requesterID, tk.assigneeID, actor, actor,
		); err != nil {
			return fmt.Errorf("helpdesk: insert demo ticket %s: %w", tk.ticketNo, err)
		}

		var resolvedTicketID uuid.UUID
		if err := tx.QueryRow(ctx, `
SELECT id FROM app_helpdesk.tickets
WHERE tenant_id = $1 AND ticket_no = $2 AND deleted_at IS NULL`,
			tenantID, tk.ticketNo,
		).Scan(&resolvedTicketID); err != nil {
			return fmt.Errorf("helpdesk: resolve demo ticket %s: %w", tk.ticketNo, err)
		}

		if _, err := tx.Exec(ctx, `
INSERT INTO app_helpdesk.ticket_comments (
  id, tenant_id, ticket_id, author_membership_id, body, created_by, updated_by
) VALUES (
  $1, $2, $3, $4, $5, $6, $7
) ON CONFLICT DO NOTHING`,
			tk.commentID, tenantID, resolvedTicketID, tk.requesterID, tk.commentBody, actor, actor,
		); err != nil {
			return fmt.Errorf("helpdesk: insert demo comment for %s: %w", tk.ticketNo, err)
		}
	}
	return nil
}

func seedV2OperationalData(
	ctx context.Context,
	runner *seeder.Runner,
	traceID string,
	fx DemoFixtures,
	users map[string]uuid.UUID,
) error {
	if err := runner.RunGlobal(ctx, traceID, seeder.Seed{
		Key:          "helpdesk.permissions.catalog.v1",
		TenantScoped: false,
		Checksum:     seeder.ChecksumBytes([]byte("helpdesk-permissions-catalog-v1")),
		Run:          ensureHelpdeskPermissionCatalog,
	}); err != nil {
		return err
	}

	adminUserID := users["admin@acme.test"]
	if adminUserID == uuid.Nil {
		adminUserID = fx.AdminUserID
	}

	acmeTC := txmanager.TxContext{
		TenantID:      fx.AcmeTenantID,
		UserID:        adminUserID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalSystem,
	}
	acmeChecksum := seeder.ChecksumBytes([]byte("helpdesk-v2-acme-v1"), []byte(fx.AcmeTenantID.String()))
	if err := runner.RunForTenant(ctx, acmeTC, seeder.Seed{
		Key:          "helpdesk.v2.acme.v1",
		TenantScoped: true,
		Checksum:     acmeChecksum,
		Run: func(ctx context.Context, tx pgx.Tx) error {
			if _, err := ensureMembership(ctx, tx, fx.AdminAcmeMemID, fx.AcmeTenantID, adminUserID, fx.JakartaBranchID, "Tenant Administrator", []string{"admin", "tenant_admin"}); err != nil {
				return err
			}
			if err := ensureDemoRoles(ctx, tx, fx.AcmeTenantID, adminUserID); err != nil {
				return err
			}
			return ensureDefaultApprovalPolicy(ctx, tx, fx.AcmeTenantID, adminUserID)
		},
	}); err != nil {
		return err
	}

	globexTC := txmanager.TxContext{
		TenantID:      fx.GlobexTenantID,
		UserID:        adminUserID,
		TraceID:       traceID,
		PrincipalType: txmanager.PrincipalSystem,
	}
	globexChecksum := seeder.ChecksumBytes([]byte("helpdesk-v2-globex-v1"), []byte(fx.GlobexTenantID.String()))
	return runner.RunForTenant(ctx, globexTC, seeder.Seed{
		Key:          "helpdesk.v2.globex.v1",
		TenantScoped: true,
		Checksum:     globexChecksum,
		Run: func(ctx context.Context, tx pgx.Tx) error {
			if _, err := ensureMembership(ctx, tx, fx.AdminGlobexMemID, fx.GlobexTenantID, adminUserID, fx.SurabayaBranchID, "Globex Administrator", []string{"admin", "tenant_admin"}); err != nil {
				return err
			}
			if err := ensureDemoRoles(ctx, tx, fx.GlobexTenantID, adminUserID); err != nil {
				return err
			}
			return ensureDefaultApprovalPolicy(ctx, tx, fx.GlobexTenantID, adminUserID)
		},
	})
}

func ensureHelpdeskPermissionCatalog(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
INSERT INTO core.permissions (code, module, resource, action, description)
VALUES
  ('helpdesk.ticket.list', 'helpdesk', 'ticket', 'list', 'List helpdesk tickets within authorized branch scope'),
  ('helpdesk.ticket.list_all_branches', 'helpdesk', 'ticket', 'list_all_branches', 'List helpdesk tickets across all tenant branches'),
  ('helpdesk.ticket.read', 'helpdesk', 'ticket', 'read', 'Read helpdesk ticket details, comments, and attachments'),
  ('helpdesk.ticket.create', 'helpdesk', 'ticket', 'create', 'Create new helpdesk tickets'),
  ('helpdesk.ticket.update', 'helpdesk', 'ticket', 'update', 'Update helpdesk ticket metadata and fields'),
  ('helpdesk.ticket.delete', 'helpdesk', 'ticket', 'delete', 'Soft-delete helpdesk tickets'),
  ('helpdesk.ticket.comment', 'helpdesk', 'ticket', 'comment', 'Post comments on helpdesk tickets'),
  ('helpdesk.ticket.attach', 'helpdesk', 'ticket', 'attach', 'Upload file attachments onto helpdesk tickets'),
  ('helpdesk.summary.read', 'helpdesk', 'summary', 'read', 'Read branch helpdesk queue summary metrics')
ON CONFLICT (code) DO NOTHING`)
	return err
}

func ensureDemoRoles(ctx context.Context, tx pgx.Tx, tenantID, actorUserID uuid.UUID) error {
	actor := uuid.NullUUID{UUID: actorUserID, Valid: actorUserID != uuid.Nil}
	roles := []struct {
		code  string
		name  string
		desc  string
		perms []string
	}{
		{
			code: "admin",
			name: "Administrator",
			desc: "Full operational and administration permissions across the tenant",
			perms: []string{
				"shell.manifest.read", "shell.nav.view",
				"core.admin.users.read", "core.admin.users.manage",
				"core.admin.roles.read", "core.admin.roles.manage",
				"core.admin.workflows.manage", "core.admin.config.manage",
				"core.admin.audit.read", "core.admin.jobs.manage",
				"core.iam.sessions.manage", "core.iam.impersonate",
				"helpdesk.ticket.list", "helpdesk.ticket.list_all_branches", "helpdesk.ticket.read",
				"helpdesk.ticket.create", "helpdesk.ticket.update", "helpdesk.ticket.delete",
				"helpdesk.ticket.comment", "helpdesk.ticket.attach", "helpdesk.summary.read",
			},
		},
		{
			code: "tenant_admin",
			name: "Tenant Administrator",
			desc: "Tenant-wide administration and escalation approval",
			perms: []string{
				"shell.manifest.read", "shell.nav.view",
				"core.admin.users.read", "core.admin.users.manage",
				"core.admin.roles.read", "core.admin.roles.manage",
				"core.admin.workflows.manage", "core.admin.config.manage",
				"core.admin.audit.read", "core.admin.jobs.manage",
				"core.iam.sessions.manage", "core.iam.impersonate",
				"helpdesk.ticket.list", "helpdesk.ticket.list_all_branches", "helpdesk.ticket.read",
				"helpdesk.ticket.create", "helpdesk.ticket.update", "helpdesk.ticket.delete",
				"helpdesk.ticket.comment", "helpdesk.ticket.attach", "helpdesk.summary.read",
			},
		},
		{
			code: "supervisor",
			name: "Supervisor",
			desc: "Multi-branch oversight and Level 1 approval authority",
			perms: []string{
				"shell.manifest.read", "shell.nav.view",
				"helpdesk.ticket.list", "helpdesk.ticket.list_all_branches", "helpdesk.ticket.read",
				"helpdesk.ticket.create", "helpdesk.ticket.update",
				"helpdesk.ticket.comment", "helpdesk.ticket.attach", "helpdesk.summary.read",
			},
		},
		{
			code: "agent",
			name: "Branch Agent",
			desc: "Branch-scoped ticket execution and customer support",
			perms: []string{
				"shell.manifest.read", "shell.nav.view",
				"helpdesk.ticket.list", "helpdesk.ticket.read",
				"helpdesk.ticket.create", "helpdesk.ticket.update",
				"helpdesk.ticket.comment", "helpdesk.ticket.attach", "helpdesk.summary.read",
			},
		},
	}

	for _, r := range roles {
		roleID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
INSERT INTO core.roles (id, tenant_id, code, name, description, is_system, permission_codes, created_by, updated_by)
VALUES ($1, $2, $3, $4, $5, true, $6, $7, $8)
ON CONFLICT DO NOTHING`,
			roleID, tenantID, r.code, r.name, r.desc, r.perms, actor, actor,
		); err != nil {
			return fmt.Errorf("helpdesk: seed role %s: %w", r.code, err)
		}
	}
	return nil
}

func ensureDefaultApprovalPolicy(ctx context.Context, tx pgx.Tx, tenantID, actorUserID uuid.UUID) error {
	var existingID uuid.UUID
	err := tx.QueryRow(ctx, `
SELECT id FROM core.approval_policies
WHERE tenant_id = $1
  AND workflow_key = $2
  AND transition_key = $3
  AND deleted_at IS NULL
LIMIT 1`, tenantID, WorkflowKeyTicket, TransitionStartWork).Scan(&existingID)
	if err == nil {
		return nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("helpdesk: lookup approval policy: %w", err)
	}

	policyID, err := uuid.NewV7()
	if err != nil {
		return err
	}
	conditionJSON := fmt.Sprintf(`{"any":[{"field":"priority","op":"eq","value":"URGENT"},{"field":"estimated_cost_minor","op":"gte","value":%d}]}`, DefaultApprovalCostThresholdMinor)
	stepsJSON := `[{"step_order":1,"required_role":"supervisor","label":"Level 1 Supervisor"},{"step_order":2,"required_role":"admin","label":"Level 2 Admin"}]`
	actor := uuid.NullUUID{UUID: actorUserID, Valid: actorUserID != uuid.Nil}
	if _, err := tx.Exec(ctx, `
INSERT INTO core.approval_policies (
  id, tenant_id, org_unit_id, workflow_key, transition_key, name,
  condition_json, steps_json, is_active, created_by, updated_by
) VALUES (
  $1, $2, NULL, $3, $4, $5,
  $6::jsonb, $7::jsonb, true, $8, $9
)`,
		policyID,
		tenantID,
		WorkflowKeyTicket,
		TransitionStartWork,
		"URGENT or High-Cost Ticket Two-Level Approval",
		conditionJSON,
		stepsJSON,
		actor,
		actor,
	); err != nil {
		return fmt.Errorf("helpdesk: insert default approval policy: %w", err)
	}
	return nil
}

func ensureTicketSequenceBaseline(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, minVal int64) error {
	years := []int{2026}
	if currYear := time.Now().UTC().Year(); currYear != 2026 {
		years = append(years, currYear)
	}
	for _, y := range years {
		seqID, err := uuid.NewV7()
		if err != nil {
			return err
		}
		seqScope := fmt.Sprintf("helpdesk.ticket.%d", y)
		seqPrefix := fmt.Sprintf("TKT-%d-", y)
		if _, err := tx.Exec(ctx, `
INSERT INTO core.sequences (id, tenant_id, org_unit_id, scope_key, prefix, current_value, pad_length)
VALUES ($1, $2, NULL, $3, $4, $5, 4)
ON CONFLICT (tenant_id, org_unit_id, scope_key) DO UPDATE
SET current_value = GREATEST(core.sequences.current_value, EXCLUDED.current_value),
    prefix = EXCLUDED.prefix,
    pad_length = EXCLUDED.pad_length,
    updated_at = now()`,
			seqID, tenantID, seqScope, seqPrefix, minVal,
		); err != nil {
			return fmt.Errorf("helpdesk: upsert demo sequence %s: %w", seqScope, err)
		}
	}
	return nil
}
