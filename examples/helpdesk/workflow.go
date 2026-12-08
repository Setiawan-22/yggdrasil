package helpdesk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"

	helpdeskdb "github.com/Setiawan-22/yggdrasil/examples/helpdesk/db"
	"github.com/Setiawan-22/yggdrasil/kernel/notify"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/workflow"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	// WorkflowKeyTicket identifies the code-first Helpdesk ticket lifecycle state machine.
	WorkflowKeyTicket = "helpdesk.ticket"
	// WorkflowVersionTicket is the active schema/state machine version registered in kernel/workflow.
	WorkflowVersionTicket int32 = 1
	// EntityTypeTicket identifies ticket instances inside core.workflow_instances and core.approval_tasks.
	EntityTypeTicket = "helpdesk.ticket"

	// Transition keys for Helpdesk ticket lifecycle.
	TransitionStartWork = "start_work"
	TransitionResolve   = "resolve"
	TransitionClose     = "close"
	TransitionReopen    = "reopen"

	// DefaultApprovalCostThresholdMinor is the default minor-unit estimated cost threshold
	// requiring multi-level approval (100,000,000 minor = IDR 1,000,000.00).
	DefaultApprovalCostThresholdMinor int64 = 100_000_000
)

// PriorityLabel converts Helpdesk numeric priority (1..4) into canonical labels.
func PriorityLabel(priority int16) string {
	switch priority {
	case 1:
		return "URGENT"
	case 2:
		return "HIGH"
	case 3:
		return "MEDIUM"
	case 4:
		return "LOW"
	default:
		return "MEDIUM"
	}
}

type roleRecipient struct {
	MembershipID uuid.UUID
	UserID       uuid.UUID
	Email        string
	DisplayName  string
}

// NewTicketWorkflowDefinition declares the v0.2 code-first Helpdesk ticket workflow
// (`open` -> `pending_approval` -> `in_progress` -> `resolved` -> `closed`, with reject back to `open`).
func NewTicketWorkflowDefinition(txm *txmanager.TxManager, notifySvc *notify.Service, logger *slog.Logger) workflow.Definition {
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}

	syncStatusHook := func(targetStatus string) workflow.TransitionHookFunc {
		return func(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, ev workflow.HookEvent) error {
			updated, err := helpdeskdb.New(tx).UpdateTicketStatusInternal(ctx, helpdeskdb.UpdateTicketStatusInternalParams{
				ID:        ev.EntityID,
				Status:    targetStatus,
				UpdatedBy: nullActorUUID(tc.UserID),
			})
			if err != nil {
				return fmt.Errorf("helpdesk: sync ticket status %s: %w", targetStatus, err)
			}

			if notifySvc == nil {
				return nil
			}

			switch ev.Decision {
			case "pending":
				return notifyRoleRecipientsTx(ctx, tx, tc, notifySvc, "supervisor",
					"helpdesk.approval.requested",
					fmt.Sprintf("Approval Level 1 Diperlukan: %s", updated.TicketNo),
					fmt.Sprintf("Tiket %s (%s) membutuhkan persetujuan Level 1.", updated.TicketNo, updated.Title),
					updated,
				)
			case "approved":
				return notifyTicketRequesterTx(ctx, tx, tc, notifySvc,
					"helpdesk.approval.approved",
					fmt.Sprintf("Tiket Disetujui: %s", updated.TicketNo),
					fmt.Sprintf("Tiket %s (%s) telah disetujui dan berstatus In Progress.", updated.TicketNo, updated.Title),
					updated,
				)
			case "rejected":
				reason := ev.Comment
				if reason == "" {
					reason = "Ditolak oleh approver."
				}
				return notifyTicketRequesterTx(ctx, tx, tc, notifySvc,
					"helpdesk.approval.rejected",
					fmt.Sprintf("Tiket Ditolak: %s", updated.TicketNo),
					fmt.Sprintf("Tiket %s (%s) dikembalikan ke Open. Alasan: %s", updated.TicketNo, updated.Title, reason),
					updated,
				)
			}
			return nil
		}
	}

	allowedWorkRoles := []string{"agent", "supervisor", "admin", "tenant_admin", "super_admin"}
	_ = txm // Reserved if hooks later need cross-system lookup outside caller tx.

	return workflow.Definition{
		WorkflowKey: WorkflowKeyTicket,
		EntityType:  EntityTypeTicket,
		DefVersion:  WorkflowVersionTicket,
		States: []workflow.StateDef{
			{Key: "open", Label: "Open", I18NKey: "helpdesk.status.open", IsInitial: true, Category: "open"},
			{Key: "pending_approval", Label: "Pending Approval", I18NKey: "helpdesk.status.pending_approval", Category: "approval"},
			{Key: "in_progress", Label: "In Progress", I18NKey: "helpdesk.status.in_progress", Category: "active"},
			{Key: "resolved", Label: "Resolved", I18NKey: "helpdesk.status.resolved", Category: "done"},
			{Key: "closed", Label: "Closed", I18NKey: "helpdesk.status.closed", IsTerminal: true, Category: "closed"},
		},
		Transitions: []workflow.TransitionDef{
			{
				Key:                    TransitionStartWork,
				Label:                  "Start Work",
				I18NKey:                "helpdesk.workflow.start_work",
				FromState:              "open",
				ToState:                "in_progress",
				ApprovalState:          "pending_approval",
				RejectState:            "open",
				RequiredPermission:     "helpdesk.ticket.update",
				AllowedRoles:           slices.Clone(allowedWorkRoles),
				OnEnterPendingApproval: syncStatusHook("pending_approval"),
				OnTransition:           syncStatusHook("in_progress"),
				OnReject:               syncStatusHook("open"),
			},
			{
				Key:                TransitionResolve,
				Label:              "Resolve",
				I18NKey:            "helpdesk.workflow.resolve",
				FromState:          "in_progress",
				ToState:            "resolved",
				RequiredPermission: "helpdesk.ticket.update",
				AllowedRoles:       slices.Clone(allowedWorkRoles),
				OnTransition:       syncStatusHook("resolved"),
			},
			{
				Key:                TransitionClose,
				Label:              "Close",
				I18NKey:            "helpdesk.workflow.close",
				FromState:          "resolved",
				ToState:            "closed",
				RequiredPermission: "helpdesk.ticket.update",
				AllowedRoles:       slices.Clone(allowedWorkRoles),
				OnTransition:       syncStatusHook("closed"),
			},
			{
				Key:                TransitionReopen,
				Label:              "Reopen",
				I18NKey:            "helpdesk.workflow.reopen",
				FromState:          "resolved",
				ToState:            "open",
				RequiredPermission: "helpdesk.ticket.update",
				AllowedRoles:       slices.Clone(allowedWorkRoles),
				OnTransition:       syncStatusHook("open"),
			},
		},
	}
}

// NewWorkflowEventHandler handles asynchronous workflow escalation events such as notifying
// Level 2 (`admin`) approvers after Level 1 (`supervisor`) approves a step.
func NewWorkflowEventHandler(txm *txmanager.TxManager, notifySvc *notify.Service, logger *slog.Logger) workflow.WorkflowJobHandler {
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return func(ctx context.Context, args workflow.WorkflowEventJobArgs) error {
		if txm == nil || notifySvc == nil {
			return nil
		}
		if args.WorkflowKey != WorkflowKeyTicket || args.EventName != "workflow.approval.step_approved" {
			return nil
		}

		traceID := obs.ResolveTraceID(args.TraceID, "wf-step-notify")
		tc := txmanager.TxContext{
			TenantID:      args.TenantID,
			UserID:        args.TenantID,
			TraceID:       traceID,
			PrincipalType: txmanager.PrincipalSystem,
		}
		return txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
			row, err := helpdeskdb.New(tx).GetTicketByID(ctx, args.EntityID)
			if err != nil {
				return err
			}
			ticketModel := helpdeskdb.AppHelpdeskTicket{
				ID:                    row.ID,
				TenantID:              row.TenantID,
				OrgUnitID:             row.OrgUnitID,
				TicketNo:              row.TicketNo,
				Title:                 row.Title,
				Status:                row.Status,
				Priority:              row.Priority,
				EstimatedCostMinor:    row.EstimatedCostMinor,
				CurrencyCode:          row.CurrencyCode,
				RequesterMembershipID: row.RequesterMembershipID,
			}
			return notifyRoleRecipientsTx(ctx, tx, tc, notifySvc, "admin",
				"helpdesk.approval.level2",
				fmt.Sprintf("Approval Level 2 Diperlukan: %s", ticketModel.TicketNo),
				fmt.Sprintf("Level 1 disetujui. Tiket %s (%s) menunggu persetujuan Level 2 (Admin).", ticketModel.TicketNo, ticketModel.Title),
				ticketModel,
			)
		})
	}
}

func notifyRoleRecipientsTx(
	ctx context.Context,
	tx pgx.Tx,
	tc txmanager.TxContext,
	notifySvc *notify.Service,
	roleCode string,
	templateKey string,
	title string,
	body string,
	ticket helpdeskdb.AppHelpdeskTicket,
) error {
	roles := []string{roleCode}
	if roleCode == "admin" {
		roles = []string{"admin", "tenant_admin"}
	}
	recipients, err := resolveRoleRecipientsTx(ctx, tx, tc.TenantID, roles)
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(map[string]any{
		"ticket_id": ticket.ID.String(),
		"ticket_no": ticket.TicketNo,
		"status":    ticket.Status,
		"priority":  ticket.Priority,
		"role":      roleCode,
	})
	for _, r := range recipients {
		memNull := uuid.NullUUID{UUID: r.MembershipID, Valid: true}
		userNull := uuid.NullUUID{UUID: r.UserID, Valid: r.UserID != uuid.Nil}
		ouNull := uuid.NullUUID{UUID: ticket.OrgUnitID, Valid: ticket.OrgUnitID != uuid.Nil}
		if _, err := notifySvc.EnqueueTx(ctx, tx, tc, notify.SendRequest{
			Channel:               notify.ChannelInApp,
			RecipientMembershipID: memNull,
			RecipientAddress:      r.Email,
			OrgUnitID:             ouNull,
			UserID:                userNull,
			TemplateKey:           templateKey,
			Title:                 title,
			Body:                  body,
			Payload:               payload,
		}); err != nil {
			return err
		}
		if r.Email != "" {
			if _, err := notifySvc.EnqueueTx(ctx, tx, tc, notify.SendRequest{
				Channel:               notify.ChannelEmail,
				RecipientMembershipID: memNull,
				RecipientAddress:      r.Email,
				OrgUnitID:             ouNull,
				UserID:                userNull,
				TemplateKey:           templateKey,
				Title:                 title,
				Body:                  body,
				Payload:               payload,
			}); err != nil {
				return err
			}
		}
	}
	return nil
}

func notifyTicketRequesterTx(
	ctx context.Context,
	tx pgx.Tx,
	tc txmanager.TxContext,
	notifySvc *notify.Service,
	templateKey string,
	title string,
	body string,
	ticket helpdeskdb.AppHelpdeskTicket,
) error {
	var userID uuid.UUID
	var email string
	err := tx.QueryRow(ctx, `
SELECT tm.user_id, COALESCE(u.email, '')
FROM core.tenant_memberships tm
JOIN core.users u ON u.id = tm.user_id
WHERE tm.id = $1
  AND tm.deleted_at IS NULL
  AND u.deleted_at IS NULL`, ticket.RequesterMembershipID).Scan(&userID, &email)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	payload, _ := json.Marshal(map[string]any{
		"ticket_id": ticket.ID.String(),
		"ticket_no": ticket.TicketNo,
		"status":    ticket.Status,
	})
	memNull := uuid.NullUUID{UUID: ticket.RequesterMembershipID, Valid: true}
	userNull := uuid.NullUUID{UUID: userID, Valid: userID != uuid.Nil}
	ouNull := uuid.NullUUID{UUID: ticket.OrgUnitID, Valid: ticket.OrgUnitID != uuid.Nil}

	if _, err := notifySvc.EnqueueTx(ctx, tx, tc, notify.SendRequest{
		Channel:               notify.ChannelInApp,
		RecipientMembershipID: memNull,
		RecipientAddress:      email,
		OrgUnitID:             ouNull,
		UserID:                userNull,
		TemplateKey:           templateKey,
		Title:                 title,
		Body:                  body,
		Payload:               payload,
	}); err != nil {
		return err
	}
	if email != "" {
		if _, err := notifySvc.EnqueueTx(ctx, tx, tc, notify.SendRequest{
			Channel:               notify.ChannelEmail,
			RecipientMembershipID: memNull,
			RecipientAddress:      email,
			OrgUnitID:             ouNull,
			UserID:                userNull,
			TemplateKey:           templateKey,
			Title:                 title,
			Body:                  body,
			Payload:               payload,
		}); err != nil {
			return err
		}
	}
	return nil
}

func resolveRoleRecipientsTx(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID, roleCodes []string) ([]roleRecipient, error) {
	rows, err := tx.Query(ctx, `
SELECT tm.id, tm.user_id, u.email, COALESCE(u.display_name, u.email, '')
FROM core.tenant_memberships tm
JOIN core.users u ON u.id = tm.user_id
WHERE tm.tenant_id = $1
  AND tm.status = 'active'
  AND tm.deleted_at IS NULL
  AND u.is_active = true
  AND u.deleted_at IS NULL
  AND tm.roles && $2::text[]
ORDER BY tm.created_at ASC`, tenantID, roleCodes)
	if err != nil {
		return nil, fmt.Errorf("helpdesk: query role recipients: %w", err)
	}
	defer rows.Close()

	var out []roleRecipient
	for rows.Next() {
		var r roleRecipient
		if scanErr := rows.Scan(&r.MembershipID, &r.UserID, &r.Email, &r.DisplayName); scanErr != nil {
			return nil, scanErr
		}
		out = append(out, r)
	}
	return out, rows.Err()
}
