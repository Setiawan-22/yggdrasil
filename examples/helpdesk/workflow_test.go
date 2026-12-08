package helpdesk_test

import (
	"context"
	"crypto/sha256"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"github.com/Setiawan-22/yggdrasil/examples/helpdesk"
	helpdeskv1 "github.com/Setiawan-22/yggdrasil/gen/go/helpdesk/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/helpdesk/v1/helpdeskv1connect"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/admin/v1/adminv1connect"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/config/v1/configv1connect"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	notifyv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/notify/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/notify/v1/notifyv1connect"
	workflowv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/workflow/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/workflow/v1/workflowv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/jackc/pgx/v5/pgxpool"
)

type runtimeNode struct {
	rt             *helpdesk.ServerRuntime
	server         *httptest.Server
	authClient     iamv1connect.AuthServiceClient
	ticketClient   helpdeskv1connect.TicketServiceClient
	workflowClient workflowv1connect.WorkflowServiceClient
	notifyClient   notifyv1connect.NotificationServiceClient
	configClient   configv1connect.ConfigServiceClient
	adminClient    adminv1connect.AdminServiceClient
}

func newTestVaultKey() []byte {
	sum := sha256.Sum256([]byte("yggdrasil-helpdesk-v02-test-vault-master-key"))
	return sum[:]
}

func startRuntimeNode(t *testing.T, dsn, instanceID, smtpAddr string, seedDemo bool) *runtimeNode {
	t.Helper()

	ctx := context.Background()
	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		t.Fatalf("pgxpool.ParseConfig: %v", err)
	}
	poolCfg.MaxConns = 12

	pool, err := pgxpool.NewWithConfig(ctx, poolCfg)
	if err != nil {
		t.Fatalf("pgxpool.NewWithConfig: %v", err)
	}
	t.Cleanup(pool.Close)

	rt, err := helpdesk.BuildServerRuntime(ctx, helpdesk.ServerRuntimeConfig{
		DSN:            dsn,
		Pool:           pool,
		InstanceID:     instanceID,
		ServerVersion:  "0.2.0-test",
		JWTSecret:      testJWTSecret,
		VaultMasterKey: newTestVaultKey(),
		SMTPAddr:       smtpAddr,
		SMTPFrom:       "helpdesk-test@yggdrasil.local",
		StorageDir:     t.TempDir(),
		SeedDemo:       seedDemo,
		TestJobsOnly:   true,
		ConfigCacheTTL: 5 * time.Minute,
		PolicyCacheTTL: 5 * time.Minute,
	})
	if err != nil {
		t.Fatalf("BuildServerRuntime(%s): %v", instanceID, err)
	}
	t.Cleanup(rt.Close)

	if err := rt.App.Start(ctx); err != nil {
		t.Fatalf("rt.App.Start(%s): %v", instanceID, err)
	}
	t.Cleanup(func() {
		stopCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := rt.App.Stop(stopCtx); err != nil {
			t.Errorf("rt.App.Stop(%s): %v", instanceID, err)
		}
	})

	handler, err := rt.App.Handler()
	if err != nil {
		t.Fatalf("rt.App.Handler(%s): %v", instanceID, err)
	}
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)

	transport := connecthttp.NewTransport(srv.Client(), srv.URL)
	return &runtimeNode{
		rt:             rt,
		server:         srv,
		authClient:     iamv1connect.NewAuthServiceClient(connect.NewClient(transport)),
		ticketClient:   helpdeskv1connect.NewTicketServiceClient(connect.NewClient(transport)),
		workflowClient: workflowv1connect.NewWorkflowServiceClient(connect.NewClient(transport)),
		notifyClient:   notifyv1connect.NewNotificationServiceClient(connect.NewClient(transport)),
		configClient:   configv1connect.NewConfigServiceClient(connect.NewClient(transport)),
		adminClient:    adminv1connect.NewAdminServiceClient(connect.NewClient(transport)),
	}
}

func TestHelpdeskWorkflowMultiLevelApprovalAndNotifications(t *testing.T) {
	env := testkit.NewEnv(t, testkit.WithMaxConns(8))
	smtp := startEphemeralSMTPServer(t)
	node := startRuntimeNode(t, env.DSN, "wf-test-node", smtp.addr, true)
	fx := helpdesk.GetDemoFixtures()

	// 1. Assert app_helpdesk contains strictly 3 tables (zero workflow tables).
	rows, err := env.Pool.Query(context.Background(), `
SELECT table_name
FROM information_schema.tables
WHERE table_schema = 'app_helpdesk'
  AND table_type = 'BASE TABLE'
ORDER BY table_name ASC`)
	if err != nil {
		t.Fatalf("query app_helpdesk tables: %v", err)
	}
	defer rows.Close()

	var tables []string
	for rows.Next() {
		var tbl string
		if err := rows.Scan(&tbl); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		tables = append(tables, tbl)
	}
	if len(tables) != 3 || tables[0] != "ticket_attachments" || tables[1] != "ticket_comments" || tables[2] != "tickets" {
		t.Fatalf("app_helpdesk tables = %v, want strictly [ticket_attachments ticket_comments tickets]", tables)
	}

	ctx := context.Background()
	agentToken := loginTestUser(t, ctx, node.authClient, "agent.jkt@acme.test", helpdesk.DemoPassword, "acme")
	supToken := loginTestUser(t, ctx, node.authClient, "supervisor@acme.test", helpdesk.DemoPassword, "acme")
	adminToken := loginTestUser(t, ctx, node.authClient, "admin@acme.test", helpdesk.DemoPassword, "acme")

	// 2. Assert code-first workflow definition helpdesk.ticket v1 is seeded and queryable.
	graphResp, err := node.workflowClient.GetDefinitionGraph(
		authedCtx(ctx, agentToken, "wf-graph-1"),
		&workflowv1.GetDefinitionGraphRequest{WorkflowKey: helpdesk.WorkflowKeyTicket},
	)
	if err != nil {
		t.Fatalf("GetDefinitionGraph: %v", err)
	}
	if len(graphResp.GetGraph().GetStates()) < 5 {
		t.Fatalf("workflow states count = %d, want >= 5", len(graphResp.GetGraph().GetStates()))
	}

	// 3. Normal priority low-cost ticket stays 'open'.
	normalResp, err := node.ticketClient.CreateTicket(
		authedCtx(ctx, agentToken, "wf-normal-1"),
		&helpdeskv1.CreateTicketRequest{
			Title:         "Monitor flickering in Lobby",
			Description:   "Low cost display cable replacement",
			Priority:      3,
			EstimatedCost: "50000.00",
			CurrencyCode:  "IDR",
			OrgUnitId:     fx.JakartaBranchID.String(),
		},
	)
	if err != nil {
		t.Fatalf("CreateTicket(normal): %v", err)
	}
	if normalResp.GetTicket().GetStatus() != helpdeskv1.TicketStatus_TICKET_STATUS_OPEN {
		t.Fatalf("normal ticket status = %v, want OPEN", normalResp.GetTicket().GetStatus())
	}

	// 4. URGENT ticket enters pending_approval with 2 approval levels (supervisor -> admin).
	urgentResp, err := node.ticketClient.CreateTicket(
		authedCtx(ctx, agentToken, "wf-urgent-1"),
		&helpdeskv1.CreateTicketRequest{
			Title:         "Core Firewall Failover Down",
			Description:   "Urgent network outage impacting Jakarta HQ",
			Priority:      1,
			EstimatedCost: "250000.00",
			CurrencyCode:  "IDR",
			OrgUnitId:     fx.JakartaBranchID.String(),
		},
	)
	if err != nil {
		t.Fatalf("CreateTicket(urgent): %v", err)
	}
	urgentTicket := urgentResp.GetTicket()
	if urgentTicket.GetStatus() != helpdeskv1.TicketStatus_TICKET_STATUS_PENDING_APPROVAL {
		t.Fatalf("urgent ticket status = %v, want PENDING_APPROVAL", urgentTicket.GetStatus())
	}

	progResp, err := node.workflowClient.GetInstanceProgress(
		authedCtx(ctx, supToken, "wf-prog-1"),
		&workflowv1.GetInstanceProgressRequest{
			EntityType: helpdesk.EntityTypeTicket,
			EntityId:   urgentTicket.GetId(),
		},
	)
	if err != nil {
		t.Fatalf("GetInstanceProgress: %v", err)
	}
	if len(progResp.GetTasks()) != 2 {
		t.Fatalf("approval tasks len = %d, want 2", len(progResp.GetTasks()))
	}
	step1 := progResp.GetTasks()[0]
	step2 := progResp.GetTasks()[1]

	// 5. Role & step order enforcement: agent cannot approve Step 1; admin cannot approve Step 2 early.
	_, err = node.workflowClient.DecideApproval(
		authedCtx(ctx, agentToken, "wf-unauth-step1"),
		&workflowv1.DecideApprovalRequest{
			TaskId:          step1.GetId(),
			Approve:         true,
			Comment:         "Unauthorized self approve",
			ExpectedVersion: step1.GetVersion(),
		},
	)
	assertConnectDetailCode(t, err, connect.CodePermissionDenied, "PERMISSION_DENIED")

	_, err = node.workflowClient.DecideApproval(
		authedCtx(ctx, adminToken, "wf-ooo-step2"),
		&workflowv1.DecideApprovalRequest{
			TaskId:          step2.GetId(),
			Approve:         true,
			Comment:         "Out of order step 2",
			ExpectedVersion: step2.GetVersion(),
		},
	)
	if err == nil {
		t.Fatalf("expected out-of-order Step 2 decision before Step 1 to fail")
	}

	// 6. Supervisor approves Step 1 -> escalates to Admin (Step 2) & creates in-app notification for Admin.
	_, err = node.workflowClient.DecideApproval(
		authedCtx(ctx, supToken, "wf-approve-step1"),
		&workflowv1.DecideApprovalRequest{
			TaskId:          step1.GetId(),
			Approve:         true,
			Comment:         "Level 1 Supervisor approved",
			ExpectedVersion: step1.GetVersion(),
		},
	)
	if err != nil {
		t.Fatalf("Supervisor DecideApproval(Step 1): %v", err)
	}

	// Admin completes Step 2 -> ticket becomes IN_PROGRESS atomically.
	_, err = node.workflowClient.DecideApproval(
		authedCtx(ctx, adminToken, "wf-approve-step2"),
		&workflowv1.DecideApprovalRequest{
			TaskId:          step2.GetId(),
			Approve:         true,
			Comment:         "Level 2 Admin approved",
			ExpectedVersion: step2.GetVersion(),
		},
	)
	if err != nil {
		t.Fatalf("Admin DecideApproval(Step 2): %v", err)
	}

	updatedUrgent, err := node.ticketClient.GetTicket(
		authedCtx(ctx, agentToken, "wf-get-approved"),
		&helpdeskv1.GetTicketRequest{Id: urgentTicket.GetId()},
	)
	if err != nil {
		t.Fatalf("GetTicket after approval: %v", err)
	}
	if updatedUrgent.GetTicket().GetStatus() != helpdeskv1.TicketStatus_TICKET_STATUS_IN_PROGRESS {
		t.Fatalf("ticket status after Level 2 approval = %v, want IN_PROGRESS", updatedUrgent.GetTicket().GetStatus())
	}

	// Verify In-App notifications exist and SMTP emails arrived.
	waitCondition(t, 10*time.Second, "admin escalation notification & SMTP email", func() (bool, error) {
		notifs, nErr := node.notifyClient.ListNotifications(
			authedCtx(ctx, adminToken, "wf-notifs"),
			&notifyv1.ListNotificationsRequest{PageSize: 20},
		)
		if nErr != nil {
			return false, nErr
		}
		if len(notifs.GetItems()) == 0 {
			return false, nil
		}
		if err := smtp.waitForMessage(200*time.Millisecond, func(msg string) bool {
			return strings.Contains(msg, urgentTicket.GetTicketNo())
		}); err != nil {
			return false, err
		}
		return true, nil
	})

	// 7. Reject path returns ticket back to OPEN.
	rejectTicketResp, err := node.ticketClient.CreateTicket(
		authedCtx(ctx, agentToken, "wf-reject-create"),
		&helpdeskv1.CreateTicketRequest{
			Title:         "Expensive Hardware Upgrade",
			Description:   "Cost above default threshold triggers approval",
			Priority:      3,
			EstimatedCost: "1500000.00",
			CurrencyCode:  "IDR",
			OrgUnitId:     fx.JakartaBranchID.String(),
		},
	)
	if err != nil {
		t.Fatalf("CreateTicket(high-cost): %v", err)
	}
	rejTicket := rejectTicketResp.GetTicket()
	if rejTicket.GetStatus() != helpdeskv1.TicketStatus_TICKET_STATUS_PENDING_APPROVAL {
		t.Fatalf("high-cost ticket status = %v, want PENDING_APPROVAL", rejTicket.GetStatus())
	}

	rejProg, err := node.workflowClient.GetInstanceProgress(
		authedCtx(ctx, supToken, "wf-rej-prog"),
		&workflowv1.GetInstanceProgressRequest{
			EntityType: helpdesk.EntityTypeTicket,
			EntityId:   rejTicket.GetId(),
		},
	)
	if err != nil {
		t.Fatalf("GetInstanceProgress(reject): %v", err)
	}
	_, err = node.workflowClient.DecideApproval(
		authedCtx(ctx, supToken, "wf-reject-step1"),
		&workflowv1.DecideApprovalRequest{
			TaskId:          rejProg.GetTasks()[0].GetId(),
			Approve:         false,
			Comment:         "Budget deferred to next quarter",
			ExpectedVersion: rejProg.GetTasks()[0].GetVersion(),
		},
	)
	if err != nil {
		t.Fatalf("Supervisor DecideApproval(reject): %v", err)
	}

	afterReject, err := node.ticketClient.GetTicket(
		authedCtx(ctx, agentToken, "wf-get-rejected"),
		&helpdeskv1.GetTicketRequest{Id: rejTicket.GetId()},
	)
	if err != nil {
		t.Fatalf("GetTicket after reject: %v", err)
	}
	if afterReject.GetTicket().GetStatus() != helpdeskv1.TicketStatus_TICKET_STATUS_OPEN {
		t.Fatalf("ticket status after rejection = %v, want OPEN", afterReject.GetTicket().GetStatus())
	}

	// 8. Live approval policy threshold change takes effect immediately without restart.
	existingPols, err := node.workflowClient.ListApprovalPolicies(
		authedCtx(ctx, adminToken, "wf-pol-list"),
		&workflowv1.ListApprovalPoliciesRequest{WorkflowKey: helpdesk.WorkflowKeyTicket},
	)
	if err != nil || len(existingPols.GetItems()) == 0 {
		t.Fatalf("ListApprovalPolicies failed: len=%d err=%v", len(existingPols.GetItems()), err)
	}
	pol := existingPols.GetItems()[0]
	restoreSteps := pol.GetSteps()
	t.Cleanup(func() {
		latestPols, lErr := node.workflowClient.ListApprovalPolicies(
			authedCtx(context.Background(), adminToken, "wf-pol-restore-list"),
			&workflowv1.ListApprovalPoliciesRequest{WorkflowKey: helpdesk.WorkflowKeyTicket},
		)
		if lErr != nil || len(latestPols.GetItems()) == 0 {
			return
		}
		cur := latestPols.GetItems()[0]
		_, _ = node.workflowClient.UpsertApprovalPolicy(
			authedCtx(context.Background(), adminToken, "wf-pol-restore"),
			&workflowv1.UpsertApprovalPolicyRequest{
				Id:              cur.GetId(),
				WorkflowKey:     helpdesk.WorkflowKeyTicket,
				TransitionKey:   helpdesk.TransitionStartWork,
				Name:            pol.GetName(),
				ConditionJson:   pol.GetConditionJson(),
				Steps:           restoreSteps,
				IsActive:        pol.GetIsActive(),
				ExpectedVersion: cur.GetVersion(),
			},
		)
	})
	_, err = node.workflowClient.UpsertApprovalPolicy(
		authedCtx(ctx, adminToken, "wf-pol-upsert"),
		&workflowv1.UpsertApprovalPolicyRequest{
			Id:              pol.GetId(),
			WorkflowKey:     helpdesk.WorkflowKeyTicket,
			TransitionKey:   helpdesk.TransitionStartWork,
			Name:            pol.GetName(),
			ConditionJson:   `{"field":"estimated_cost_minor","op":"gte","value":10000}`,
			Steps:           []*workflowv1.ApprovalStep{{StepOrder: 1, RequiredRole: "supervisor", Label: "Quick Supervisor Approval"}},
			IsActive:        true,
			ExpectedVersion: pol.GetVersion(),
		},
	)
	if err != nil {
		t.Fatalf("UpsertApprovalPolicy: %v", err)
	}

	lowThresholdResp, err := node.ticketClient.CreateTicket(
		authedCtx(ctx, agentToken, "wf-low-thresh"),
		&helpdeskv1.CreateTicketRequest{
			Title:         "Small Cable Procurement",
			Description:   "Now requires approval due to updated live threshold",
			Priority:      3,
			EstimatedCost: "200.00",
			CurrencyCode:  "IDR",
			OrgUnitId:     fx.JakartaBranchID.String(),
		},
	)
	if err != nil {
		t.Fatalf("CreateTicket after policy change: %v", err)
	}
	if lowThresholdResp.GetTicket().GetStatus() != helpdeskv1.TicketStatus_TICKET_STATUS_PENDING_APPROVAL {
		t.Fatalf("ticket after live threshold update = %v, want PENDING_APPROVAL", lowThresholdResp.GetTicket().GetStatus())
	}
}
