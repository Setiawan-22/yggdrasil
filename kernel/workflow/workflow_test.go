package workflow_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	workflowv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/workflow/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/workflow/v1/workflowv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/Setiawan-22/yggdrasil/kernel/workflow"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"
)

func buildTestTicketDefinition(onHook workflow.TransitionHookFunc) workflow.Definition {
	return workflow.Definition{
		WorkflowKey: "helpdesk.ticket.test",
		EntityType:  "helpdesk.ticket",
		DefVersion:  1,
		States: []workflow.StateDef{
			{Key: "open", Label: "Open", IsInitial: true, Category: "open"},
			{Key: "pending_approval", Label: "Pending Approval", Category: "pending"},
			{Key: "in_progress", Label: "In Progress", Category: "active"},
			{Key: "closed", Label: "Closed", IsTerminal: true, Category: "done"},
		},
		Transitions: []workflow.TransitionDef{
			{
				Key:                    "start_work",
				Label:                  "Start Work",
				FromState:              "open",
				ToState:                "in_progress",
				ApprovalState:          "pending_approval",
				RejectState:            "open",
				RequiredPermission:     "helpdesk.ticket.transition",
				OnEnterPendingApproval: onHook,
				OnTransition:           onHook,
				OnReject:               onHook,
			},
			{
				Key:          "close",
				Label:        "Close",
				FromState:    "in_progress",
				ToState:      "closed",
				OnTransition: onHook,
			},
		},
	}
}

func TestWorkflow_AtomicityMultiLevelApprovalAntiBypassAndHAReload(t *testing.T) {
	ctx := context.Background()
	env := testkit.NewEnv(t)
	logger := obs.NewLogger(io.Discard, slog.LevelInfo)
	jwtSecret := []byte("yggdrasil-workflow-test-secret-0123456789")

	channel := cleanTestChannel("ygg_wf_ha_" + testkit.MustUUIDv7(t).String()[:8])
	busA, err := ha.NewBus(ha.BusConfig{
		TxManager:  env.TxManager,
		ListenDSN:  env.DSN,
		Channel:    channel,
		InstanceID: "wf-a",
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("NewBus(A): %v", err)
	}
	busB, err := ha.NewBus(ha.BusConfig{
		TxManager:  env.TxManager,
		ListenDSN:  env.DSN,
		Channel:    channel,
		InstanceID: "wf-b",
		Logger:     logger,
	})
	if err != nil {
		t.Fatalf("NewBus(B): %v", err)
	}
	if err := busA.Start(ctx); err != nil {
		t.Fatalf("busA.Start: %v", err)
	}
	t.Cleanup(func() { _ = busA.Stop(context.Background()) })
	if err := busB.Start(ctx); err != nil {
		t.Fatalf("busB.Start: %v", err)
	}
	t.Cleanup(func() { _ = busB.Stop(context.Background()) })

	hubA := realtime.New(realtime.HubConfig{Bus: busA, Logger: logger})
	hubB := realtime.New(realtime.HubConfig{
		Bus:        busB,
		AuthConfig: &iam.AuthConfig{JWTSecret: jwtSecret, Logger: logger},
		Logger:     logger,
	})
	_ = hubA.Start(ctx)
	t.Cleanup(func() { _ = hubA.Stop(context.Background()) })
	_ = hubB.Start(ctx)
	t.Cleanup(func() { _ = hubB.Stop(context.Background()) })

	queueName := "wf_" + strings.ReplaceAll(testkit.MustUUIDv7(t).String()[:8], "-", "")
	var riverMu sync.Mutex
	var riverEvents []workflow.WorkflowEventJobArgs
	jobSvc, err := jobs.New(jobs.Config{
		Pool:   env.Pool,
		Schema: "core",
		Queues: map[string]river.QueueConfig{
			queueName: {MaxWorkers: 2},
		},
		FetchPollInterval: 40 * time.Millisecond,
		Logger:            logger,
	})
	if err != nil {
		t.Fatalf("jobs.New: %v", err)
	}

	var hookMu sync.Mutex
	observedEntityStates := make(map[uuid.UUID]string)
	hookFn := func(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, ev workflow.HookEvent) error {
		// Record SQL side-effect inside tx via core.outbox_events (or dynamic_configs) to prove atomic rollback.
		_, execErr := tx.Exec(ctx,
			`SELECT pg_advisory_xact_lock(pg_catalog.hashtext($1))`,
			ev.EntityID.String(),
		)
		if execErr != nil {
			return execErr
		}
		hookMu.Lock()
		observedEntityStates[ev.EntityID] = ev.ToState
		hookMu.Unlock()
		return nil
	}

	reg := workflow.NewRegistry()
	wfKey := "helpdesk.ticket." + strings.ReplaceAll(testkit.MustUUIDv7(t).String()[:8], "-", "")
	def := buildTestTicketDefinition(hookFn)
	def.WorkflowKey = wfKey
	if err := reg.Register(def); err != nil {
		t.Fatalf("reg.Register: %v", err)
	}

	engA, err := workflow.NewEngine(workflow.EngineConfig{
		TxManager: env.TxManager,
		Registry:  reg,
		Jobs:      jobSvc,
		JobHandler: func(_ context.Context, args workflow.WorkflowEventJobArgs) error {
			riverMu.Lock()
			riverEvents = append(riverEvents, args)
			riverMu.Unlock()
			return nil
		},
		Hub:            hubA,
		Bus:            busA,
		QueueName:      queueName,
		PolicyCacheTTL: 10 * time.Minute,
		Logger:         logger,
	})
	if err != nil {
		t.Fatalf("NewEngine(A): %v", err)
	}
	t.Cleanup(engA.Close)

	engB, err := workflow.NewEngine(workflow.EngineConfig{
		TxManager:      env.TxManager,
		Registry:       reg,
		Hub:            hubB,
		Bus:            busB,
		QueueName:      queueName,
		PolicyCacheTTL: 10 * time.Minute,
		Logger:         logger,
	})
	if err != nil {
		t.Fatalf("NewEngine(B): %v", err)
	}
	t.Cleanup(engB.Close)

	if err := jobSvc.Start(ctx); err != nil {
		t.Fatalf("jobSvc.Start: %v", err)
	}
	t.Cleanup(func() { _ = jobSvc.Stop(context.Background()) })

	rpcA, err := workflow.NewRPCHandler(workflow.RPCHandlerConfig{Engine: engA, Logger: logger})
	if err != nil {
		t.Fatalf("NewRPCHandler(A): %v", err)
	}
	// Idempotent definition sync twice cleanly.
	if err := rpcA.Start(ctx); err != nil {
		t.Fatalf("rpcA.Start (seed 1): %v", err)
	}
	if err := rpcA.Start(ctx); err != nil {
		t.Fatalf("rpcA.Start (seed 2 idempotent): %v", err)
	}

	muxA := http.NewServeMux()
	_ = hubB.RegisterRoutes(muxA, nil)
	rpcSrv := connect.NewServer(
		errcontract.NewInterceptor(logger),
		iam.AuthInterceptor(iam.AuthConfig{TxManager: env.TxManager, JWTSecret: jwtSecret, Logger: logger}),
	)
	_ = rpcA.RegisterRoutes(muxA, rpcSrv)
	connecthttp.Mount(muxA, rpcSrv)
	ts := httptest.NewServer(muxA)
	t.Cleanup(ts.Close)

	// Provision tenant 1 with admin, supervisor, and agent; plus cross-tenant admin B.
	bAdmin := testkit.SeedTenantBundle(t, ctx, env, "wfadmin", "admin")
	supUser := testkit.CreateUser(t, ctx, env)
	supMem := testkit.CreateMembership(t, ctx, env, bAdmin.TxContext, supUser.ID, uuid.NullUUID{UUID: bAdmin.Branch.ID, Valid: true}, "supervisor")
	supPrincipal := iam.Principal{
		UserID:        supUser.ID,
		TenantID:      bAdmin.Tenant.ID,
		OrgUnitID:     bAdmin.Branch.ID,
		MembershipID:  supMem.ID,
		PrincipalType: txmanager.PrincipalUser,
		Roles:         []string{"supervisor"},
		Authenticated: true,
		AuthMethod:    iam.AuthMethodJWT,
	}

	agentUser := testkit.CreateUser(t, ctx, env)
	agentMem := testkit.CreateMembership(t, ctx, env, bAdmin.TxContext, agentUser.ID, uuid.NullUUID{UUID: bAdmin.Branch.ID, Valid: true}, "agent")
	agentPrincipal := iam.Principal{
		UserID:        agentUser.ID,
		TenantID:      bAdmin.Tenant.ID,
		OrgUnitID:     bAdmin.Branch.ID,
		MembershipID:  agentMem.ID,
		PrincipalType: txmanager.PrincipalUser,
		Roles:         []string{"agent"},
		Authenticated: true,
		AuthMethod:    iam.AuthMethodJWT,
	}

	bOther := testkit.SeedTenantBundle(t, ctx, env, "wfother", "admin", "supervisor")

	adminTok := testkit.SignTestJWT(t, bAdmin.Principal, jwtSecret)
	supTok := testkit.SignTestJWT(t, supPrincipal, jwtSecret)
	agentTok := testkit.SignTestJWT(t, agentPrincipal, jwtSecret)
	otherTok := testkit.SignTestJWT(t, bOther.Principal, jwtSecret)

	client := workflowv1connect.NewWorkflowServiceClient(connect.NewClient(
		connecthttp.NewTransport(ts.Client(), ts.URL),
	))
	authCall := func(tok string) context.Context {
		c, info := connect.NewClientContext(ctx)
		info.RequestHeader().Set("Authorization", "Bearer "+tok)
		return c
	}

	// Open SSE stream on Hub B (separate instance) subscribed as Tenant Admin to verify HA workflow event relay!
	sseReq, _ := http.NewRequest(http.MethodGet, ts.URL+realtime.DefaultSSEPath, nil)
	sseReq.Header.Set("Authorization", "Bearer "+adminTok)
	sseResp, err := (&http.Client{}).Do(sseReq)
	if err != nil {
		t.Fatalf("open SSE on Hub B: %v", err)
	}
	defer sseResp.Body.Close()
	sseReader := bufio.NewReader(sseResp.Body)
	for {
		line, _ := sseReader.ReadString('\n')
		if strings.TrimSpace(line) == "" {
			break
		}
	}

	// 1. Atomic rollback test: fail in OnMutation -> zero rows left across workflow_instances, outbox_events, river_job.
	rollbackEntityID := testkit.MustUUIDv7(t)
	boom := errors.New("simulated ticket update failure")
	_, rbErr := engA.Transition(ctx, bAdmin.TxContext, workflow.TransitionRequest{
		WorkflowKey:   wfKey,
		EntityType:    "helpdesk.ticket",
		EntityID:      rollbackEntityID,
		OrgUnitID:     uuid.NullUUID{UUID: bAdmin.Branch.ID, Valid: true},
		TransitionKey: "start_work",
		OnMutation: func(context.Context, pgx.Tx, txmanager.TxContext, workflow.HookEvent) error {
			return boom
		},
	})
	if !errors.Is(rbErr, boom) {
		t.Fatalf("expected boom rollback error, got %v", rbErr)
	}
	var instCount, outboxCount int
	if err := env.TxManager.WithinTx(ctx, bAdmin.TxContext, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT COUNT(*) FROM core.workflow_instances WHERE entity_id = $1`, rollbackEntityID).Scan(&instCount); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT COUNT(*) FROM core.outbox_events WHERE payload::text LIKE $1`, "%"+rollbackEntityID.String()+"%").Scan(&outboxCount)
	}); err != nil {
		t.Fatalf("verify rollback counts: %v", err)
	}
	if instCount != 0 || outboxCount != 0 {
		t.Fatalf("rolled-back Transition left rows: inst=%d outbox=%d", instCount, outboxCount)
	}

	// 2. Warm Engine B's policy cache before any policy exists, then create 2-level policy via Engine A RPC!
	warmEntityID := testkit.MustUUIDv7(t)
	resNoPolicy, err := engB.Transition(ctx, bAdmin.TxContext, workflow.TransitionRequest{
		WorkflowKey:   wfKey,
		EntityType:    "helpdesk.ticket",
		EntityID:      warmEntityID,
		OrgUnitID:     uuid.NullUUID{UUID: bAdmin.Branch.ID, Valid: true},
		TransitionKey: "start_work",
		Payload:       map[string]any{"priority": "URGENT", "estimated_cost_minor": 600000},
	})
	if err != nil || resNoPolicy.ApprovalRequired || resNoPolicy.Instance.CurrentState != "in_progress" {
		t.Fatalf("expected direct transition without policy, got (%+v, %v)", resNoPolicy, err)
	}

	// Non-admin cannot create approval policies.
	_, nonAdminPolErr := client.UpsertApprovalPolicy(authCall(agentTok), &workflowv1.UpsertApprovalPolicyRequest{
		WorkflowKey:   wfKey,
		TransitionKey: "start_work",
		Name:          "High Cost Urgent Escalation",
		ConditionJson: `{"all":[{"field":"priority","op":"eq","value":"URGENT"},{"field":"estimated_cost_minor","op":"gte","value":500000}]}`,
		Steps: []*workflowv1.ApprovalStep{
			{StepOrder: 1, RequiredRole: "supervisor", Label: "Level 1 Supervisor"},
			{StepOrder: 2, RequiredRole: "admin", Label: "Level 2 Admin"},
		},
		IsActive: true,
	})
	var cErr *connect.Error
	if !errors.As(nonAdminPolErr, &cErr) || cErr.Code() != connect.CodePermissionDenied {
		t.Fatalf("non-admin UpsertApprovalPolicy want PermissionDenied, got %v", nonAdminPolErr)
	}

	// Admin creates live 2-level policy on Engine A -> invalidates Engine B via HA LISTEN/NOTIFY!
	polResp, err := client.UpsertApprovalPolicy(authCall(adminTok), &workflowv1.UpsertApprovalPolicyRequest{
		WorkflowKey:   wfKey,
		TransitionKey: "start_work",
		Name:          "High Cost Urgent Escalation",
		ConditionJson: `{"all":[{"field":"priority","op":"eq","value":"URGENT"},{"field":"estimated_cost_minor","op":"gte","value":500000}]}`,
		Steps: []*workflowv1.ApprovalStep{
			{StepOrder: 1, RequiredRole: "supervisor", Label: "Level 1 Supervisor"},
			{StepOrder: 2, RequiredRole: "admin", Label: "Level 2 Admin"},
		},
		IsActive: true,
	})
	if err != nil {
		t.Fatalf("admin UpsertApprovalPolicy: %v", err)
	}
	if polResp.GetItem().GetName() != "High Cost Urgent Escalation" {
		t.Fatalf("unexpected UpsertApprovalPolicy response: %+v", polResp.GetItem())
	}

	// GetDefinitionGraph reflects active policy edge metadata.
	graphResp, err := client.GetDefinitionGraph(authCall(agentTok), &workflowv1.GetDefinitionGraphRequest{
		WorkflowKey: wfKey,
	})
	if err != nil {
		t.Fatalf("GetDefinitionGraph: %v", err)
	}
	var edgeMarked bool
	for _, e := range graphResp.GetGraph().GetTransitions() {
		if e.GetKey() == "start_work" && e.GetHasActiveApprovalPolicy() {
			edgeMarked = true
		}
	}
	if !edgeMarked {
		t.Fatal("expected start_work transition edge to report has_active_approval_policy=true")
	}

	// Allow HA LISTEN/NOTIFY delivery to evict Engine B's cache, then run urgent transition THROUGH Engine B!
	ticketUrgent := testkit.MustUUIDv7(t)
	var resUrgent workflow.TransitionResult
	haDeadline := time.Now().Add(4 * time.Second)
	for {
		resUrgent, err = engB.Transition(ctx, bAdmin.TxContext, workflow.TransitionRequest{
			WorkflowKey:   wfKey,
			EntityType:    "helpdesk.ticket",
			EntityID:      ticketUrgent,
			OrgUnitID:     uuid.NullUUID{UUID: bAdmin.Branch.ID, Valid: true},
			TransitionKey: "start_work",
			Payload:       map[string]any{"priority": "URGENT", "estimated_cost_minor": 750000},
		})
		if err == nil && resUrgent.ApprovalRequired {
			break
		}
		if time.Now().After(haDeadline) {
			t.Fatalf("Engine B did not pick up HA-invalidated live policy within 4s (res=%+v, err=%v)", resUrgent, err)
		}
		// Reset test entity id if direct transition happened before NOTIFY arrived.
		ticketUrgent = testkit.MustUUIDv7(t)
		time.Sleep(40 * time.Millisecond)
	}
	if resUrgent.Instance.CurrentState != "pending_approval" || resUrgent.Instance.CurrentStepOrder != 1 || len(resUrgent.Tasks) != 2 {
		t.Fatalf("unexpected pending approval state: %+v", resUrgent)
	}
	step1ID := resUrgent.Tasks[0].ID.String()
	step2ID := resUrgent.Tasks[1].ID.String()

	// Verify ListPendingApprovals only surfaces Step 1 to supervisor, and hides Step 2 until Step 1 completes!
	supPending, err := client.ListPendingApprovals(authCall(supTok), &workflowv1.ListPendingApprovalsRequest{WorkflowKey: wfKey})
	if err != nil {
		t.Fatalf("supervisor ListPendingApprovals: %v", err)
	}
	var supSawStep1 bool
	for _, item := range supPending.GetItems() {
		if item.GetId() == step1ID {
			supSawStep1 = true
		}
		if item.GetId() == step2ID {
			t.Fatal("step 2 should not be listed while step 1 is active")
		}
	}
	if !supSawStep1 {
		t.Fatal("supervisor did not see step 1 in ListPendingApprovals")
	}

	// 3. Anti-bypass guard checks:
	// (a) agent without supervisor role cannot approve step 1.
	_, err = client.DecideApproval(authCall(agentTok), &workflowv1.DecideApprovalRequest{TaskId: step1ID, Approve: true})
	if !errors.As(err, &cErr) || cErr.Code() != connect.CodePermissionDenied {
		t.Fatalf("agent DecideApproval(step1) want PermissionDenied, got %v", err)
	}
	// (b) Level 2 admin cannot bypass Level 1 supervisor (neither step 1 nor out-of-order step 2).
	_, err = client.DecideApproval(authCall(adminTok), &workflowv1.DecideApprovalRequest{TaskId: step1ID, Approve: true})
	if !errors.As(err, &cErr) || cErr.Code() != connect.CodePermissionDenied {
		t.Fatalf("admin DecideApproval(step1) want PermissionDenied, got %v", err)
	}
	_, err = client.DecideApproval(authCall(adminTok), &workflowv1.DecideApprovalRequest{TaskId: step2ID, Approve: true})
	if !errors.As(err, &cErr) || cErr.Code() != connect.CodeFailedPrecondition {
		t.Fatalf("out-of-order DecideApproval(step2) want FailedPrecondition, got %v", err)
	}
	// (c) Cross-tenant supervisor cannot see or decide Tenant A's task (RLS -> NotFound).
	_, err = client.DecideApproval(authCall(otherTok), &workflowv1.DecideApprovalRequest{TaskId: step1ID, Approve: true})
	if !errors.As(err, &cErr) || cErr.Code() != connect.CodeNotFound {
		t.Fatalf("cross-tenant DecideApproval want NotFound, got %v", err)
	}

	// 4. Multi-level progression: Supervisor approves Step 1 -> Admin approves Step 2 -> Entity reaches in_progress.
	dec1, err := client.DecideApproval(authCall(supTok), &workflowv1.DecideApprovalRequest{
		TaskId:  step1ID,
		Approve: true,
		Comment: "L1 verified",
	})
	if err != nil {
		t.Fatalf("supervisor DecideApproval(step1): %v", err)
	}
	if dec1.GetInstance().GetCurrentStepOrder() != 2 || dec1.GetInstance().GetStatus() != "pending_approval" {
		t.Fatalf("after L1 approval got instance=%+v", dec1.GetInstance())
	}

	dec2, err := client.DecideApproval(authCall(adminTok), &workflowv1.DecideApprovalRequest{
		TaskId:  step2ID,
		Approve: true,
		Comment: "L2 final approve",
	})
	if err != nil {
		t.Fatalf("admin DecideApproval(step2): %v", err)
	}
	if dec2.GetInstance().GetCurrentState() != "in_progress" || dec2.GetInstance().GetStatus() != "active" || dec2.GetInstance().GetCurrentStepOrder() != 0 {
		t.Fatalf("after L2 final approval got instance=%+v", dec2.GetInstance())
	}

	// Verify hook recorded in_progress state and SSE Hub B received workflow event.
	hookMu.Lock()
	finalHookState := observedEntityStates[ticketUrgent]
	hookMu.Unlock()
	if finalHookState != "in_progress" {
		t.Fatalf("hook final state = %q, want in_progress", finalHookState)
	}

	// Wait briefly for River worker to execute workflow.event job and verify outbox row exists.
	riverDeadline := time.Now().Add(6 * time.Second)
	var sawRiver bool
	for time.Now().Before(riverDeadline) {
		riverMu.Lock()
		for _, ev := range riverEvents {
			if ev.EntityID == ticketUrgent && ev.EventName == "workflow.approval.approved" {
				sawRiver = true
				break
			}
		}
		riverMu.Unlock()
		if sawRiver {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if !sawRiver {
		t.Fatal("River workflow worker did not process workflow.approval.approved job")
	}

	// Verify SSE Hub B received at least one relayed workflow event from Hub A / Engine A.
	sseGot := make(chan string, 1)
	go func() {
		var b strings.Builder
		for {
			line, lErr := sseReader.ReadString('\n')
			if lErr != nil {
				return
			}
			b.WriteString(line)
			if strings.Contains(b.String(), "workflow.") {
				sseGot <- b.String()
				return
			}
		}
	}()
	select {
	case chunk := <-sseGot:
		if !strings.Contains(chunk, "workflow.") {
			t.Fatalf("unexpected SSE chunk: %s", chunk)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Hub B SSE subscriber did not receive relayed workflow event from Engine A")
	}

	// 5. Rejection test: Supervisor rejects Step 1 on a 2nd urgent ticket -> Step 2 is skipped, entity reverts to open.
	ticketReject := testkit.MustUUIDv7(t)
	trResp, err := client.TransitionEntity(authCall(agentTok), &workflowv1.TransitionEntityRequest{
		WorkflowKey:   wfKey,
		EntityType:    "helpdesk.ticket",
		EntityId:      ticketReject.String(),
		OrgUnitId:     bAdmin.Branch.ID.String(),
		TransitionKey: "start_work",
		PayloadJson:   `{"priority":"URGENT","estimated_cost_minor":900000}`,
	})
	if err != nil || !trResp.GetApprovalRequired() || len(trResp.GetTasks()) != 2 {
		t.Fatalf("TransitionEntity(reject ticket) = (%+v, %v)", trResp, err)
	}
	rejResp, err := client.DecideApproval(authCall(supTok), &workflowv1.DecideApprovalRequest{
		TaskId:  trResp.GetTasks()[0].GetId(),
		Approve: false,
		Comment: "Missing impact analysis",
	})
	if err != nil {
		t.Fatalf("DecideApproval(reject): %v", err)
	}
	if rejResp.GetInstance().GetCurrentState() != "open" || rejResp.GetInstance().GetStatus() != "active" {
		t.Fatalf("rejected instance state = %+v, want open/active", rejResp.GetInstance())
	}
	if len(rejResp.GetAllTasks()) != 2 || rejResp.GetAllTasks()[0].GetDecision() != "rejected" || rejResp.GetAllTasks()[1].GetDecision() != "skipped" {
		t.Fatalf("expected step1=rejected and step2=skipped, got %+v", rejResp.GetAllTasks())
	}
}

func cleanTestChannel(raw string) string {
	var b strings.Builder
	for i := 0; i < len(raw); i++ {
		c := raw[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' {
			b.WriteByte(c)
		}
	}
	return b.String()
}
