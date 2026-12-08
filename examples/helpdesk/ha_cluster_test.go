package helpdesk_test

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Setiawan-22/yggdrasil/examples/helpdesk"
	helpdeskv1 "github.com/Setiawan-22/yggdrasil/gen/go/helpdesk/v1"
	adminv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/admin/v1"
	configv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/config/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/testkit"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
)

type sseEventFrame struct {
	Event string
	Data  string
}

func openTestSSEStream(t *testing.T, ctx context.Context, baseURL, token string) <-chan sseEventFrame {
	t.Helper()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/api/v1/realtime/events", nil)
	if err != nil {
		t.Fatalf("http.NewRequestWithContext: %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "text/event-stream")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("open SSE %s: %v", baseURL, err)
	}
	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		t.Fatalf("open SSE status = %d, want 200", resp.StatusCode)
	}

	frames := make(chan sseEventFrame, 64)
	ready := make(chan struct{})
	go func() {
		defer close(frames)
		defer func() { _ = resp.Body.Close() }()

		readySignaled := false
		signalReady := func() {
			if !readySignaled {
				readySignaled = true
				close(ready)
			}
		}

		scanner := bufio.NewScanner(resp.Body)
		var cur sseEventFrame
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "retry:") || strings.HasPrefix(line, ":") {
				signalReady()
			}
			if line == "" {
				if cur.Event != "" || cur.Data != "" {
					signalReady()
					select {
					case frames <- cur:
					case <-ctx.Done():
						return
					}
					cur = sseEventFrame{}
				}
				continue
			}
			if after, ok := strings.CutPrefix(line, "event:"); ok {
				cur.Event = strings.TrimSpace(after)
			} else if after, ok := strings.CutPrefix(line, "data:"); ok {
				cur.Data = strings.TrimSpace(after)
			}
		}
	}()

	// Wait for the initial SSE handshake ("retry: ...") confirming subscriber registration.
	select {
	case <-ready:
		return frames
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for SSE handshake on %s", baseURL)
		return nil
	}
}

func TestHelpdeskMultiInstanceHAAndCrossNodeInvalidation(t *testing.T) {
	env := testkit.NewEnv(t, testkit.WithMaxConns(8))
	smtp := startEphemeralSMTPServer(t)

	// Start two completely independent server runtimes on distinct ports against 1 Postgres.
	nodeA := startRuntimeNode(t, env.DSN, "ha-node-a", smtp.addr, true)
	nodeB := startRuntimeNode(t, env.DSN, "ha-node-b", smtp.addr, false)
	if nodeA.server.URL == nodeB.server.URL {
		t.Fatalf("expected distinct ports for HA nodes, both resolved to %s", nodeA.server.URL)
	}

	fx := helpdesk.GetDemoFixtures()
	ctx := context.Background()
	adminToken := loginTestUser(t, ctx, nodeA.authClient, "admin@acme.test", helpdesk.DemoPassword, "acme")
	supAcmeToken := loginTestUser(t, ctx, nodeA.authClient, "supervisor@acme.test", helpdesk.DemoPassword, "acme")
	agentJktToken := loginTestUser(t, ctx, nodeA.authClient, "agent.jkt@acme.test", helpdesk.DemoPassword, "acme")
	agentSbyGlobexToken := loginTestUser(t, ctx, nodeA.authClient, "agent.sby@globex.test", helpdesk.DemoPassword, "globex")

	// 1. Live cross-instance Feature Flag invalidation (5m cache invalidated immediately via LISTEN/NOTIFY).
	acmeSystemTC := txmanager.TxContext{
		TenantID:      fx.AcmeTenantID,
		UserID:        fx.AdminUserID,
		TraceID:       "ha-config-check",
		PrincipalType: txmanager.PrincipalSystem,
	}
	flagKey := "helpdesk.ha_flag." + uuid.NewString()[:8]
	initialFlag, err := nodeB.rt.Config.GetBool(ctx, acmeSystemTC, uuid.NullUUID{}, flagKey, false)
	if err != nil {
		t.Fatalf("nodeB initial Config.GetBool: %v", err)
	}
	if initialFlag {
		t.Fatalf("expected initial %s=false on nodeB", flagKey)
	}

	if _, err := nodeA.configClient.UpsertConfig(
		authedCtx(ctx, adminToken, "ha-upsert-flag"),
		&configv1.UpsertConfigRequest{
			ConfigKey:     flagKey,
			ValueType:     "bool",
			ValueJson:     "true",
			IsFeatureFlag: true,
			Description:   "HA cluster propagation verification flag",
		},
	); err != nil {
		t.Fatalf("nodeA UpsertConfig: %v", err)
	}
	defer func() {
		_, _ = nodeA.configClient.DeleteConfig(
			authedCtx(context.Background(), adminToken, "ha-delete-flag"),
			&configv1.DeleteConfigRequest{ConfigKey: flagKey},
		)
	}()

	waitCondition(t, 5*time.Second, "nodeB feature flag invalidation", func() (bool, error) {
		val, gErr := nodeB.rt.Config.GetBool(ctx, acmeSystemTC, uuid.NullUUID{}, flagKey, false)
		if gErr != nil {
			return false, gErr
		}
		return val, nil
	})

	// 2. Live cross-instance Role & Access policy invalidation (CedarEngine reload on nodeB).
	beforeTest, err := nodeB.adminClient.TestAccess(
		authedCtx(ctx, adminToken, "ha-access-before"),
		&adminv1.TestAccessRequest{
			TargetUserId:   fx.AgentJakartaUserID.String(),
			PermissionCode: "core.admin.audit.read",
		},
	)
	if err != nil {
		t.Fatalf("nodeB TestAccess(before): %v", err)
	}
	if beforeTest.GetAllowed() {
		t.Fatalf("expected agent.jkt@acme.test NOT allowed for core.admin.audit.read initially")
	}

	if _, err := nodeA.adminClient.UpsertRole(
		authedCtx(ctx, adminToken, "ha-role-grant"),
		&adminv1.UpsertRoleRequest{
			Code:        "agent",
			Name:        "Branch Agent",
			Description: "Temporarily granted audit read across HA nodes",
			PermissionCodes: []string{
				"shell.manifest.read",
				"shell.nav.view",
				"core.admin.audit.read",
				"helpdesk.ticket.list",
				"helpdesk.ticket.read",
				"helpdesk.ticket.create",
				"helpdesk.ticket.update",
				"helpdesk.ticket.comment",
				"helpdesk.ticket.attach",
				"helpdesk.summary.read",
			},
			BranchScope: "own_branch",
		},
	); err != nil {
		t.Fatalf("nodeA UpsertRole(grant): %v", err)
	}

	waitCondition(t, 5*time.Second, "nodeB CedarEngine role invalidation", func() (bool, error) {
		res, tErr := nodeB.adminClient.TestAccess(
			authedCtx(ctx, adminToken, "ha-access-after"),
			&adminv1.TestAccessRequest{
				TargetUserId:   fx.AgentJakartaUserID.String(),
				PermissionCode: "core.admin.audit.read",
			},
		)
		if tErr != nil {
			return false, tErr
		}
		return res.GetAllowed(), nil
	})

	// Restore agent baseline permissions.
	if _, err := nodeA.adminClient.UpsertRole(
		authedCtx(ctx, adminToken, "ha-role-restore"),
		&adminv1.UpsertRoleRequest{
			Code: "agent",
			Name: "Branch Agent",
			PermissionCodes: []string{
				"shell.manifest.read",
				"shell.nav.view",
				"helpdesk.ticket.list",
				"helpdesk.ticket.read",
				"helpdesk.ticket.create",
				"helpdesk.ticket.update",
				"helpdesk.ticket.comment",
				"helpdesk.ticket.attach",
				"helpdesk.summary.read",
			},
			BranchScope: "own_branch",
		},
	); err != nil {
		t.Fatalf("nodeA UpsertRole(restore): %v", err)
	}

	// 3. Cross-instance SSE relay & strict tenant isolation:
	// Connect Acme & Globex SSE listeners to Node B, mutate on Node A.
	sseCtx, cancelSSE := context.WithCancel(ctx)
	defer cancelSSE()

	acmeStream := openTestSSEStream(t, sseCtx, nodeB.server.URL, supAcmeToken)
	globexStream := openTestSSEStream(t, sseCtx, nodeB.server.URL, agentSbyGlobexToken)

	createdResp, err := nodeA.ticketClient.CreateTicket(
		authedCtx(ctx, agentJktToken, "ha-sse-ticket"),
		&helpdeskv1.CreateTicketRequest{
			Title:         "HA Cross-Instance Urgent Ticket",
			Description:   "Triggered on Node A and observed over Node B SSE",
			Priority:      1,
			EstimatedCost: "300000.00",
			CurrencyCode:  "IDR",
			OrgUnitId:     fx.JakartaBranchID.String(),
		},
	)
	if err != nil {
		t.Fatalf("nodeA CreateTicket: %v", err)
	}
	createdID := createdResp.GetTicket().GetId()

	sawAcmeSSE := false
	sseDeadline := time.After(5 * time.Second)
	for !sawAcmeSSE {
		select {
		case frame, ok := <-acmeStream:
			if !ok {
				t.Fatalf("acmeStream on nodeB closed unexpectedly")
			}
			if strings.Contains(frame.Data, createdID) || frame.Event == "workflow.approval.requested" {
				sawAcmeSSE = true
			}
		case <-sseDeadline:
			t.Fatalf("timed out waiting for Acme SSE event for ticket %s on nodeB", createdID)
		}
	}

	// Ensure Globex SSE stream on Node B receives ZERO Acme ticket events.
	leakTimer := time.NewTimer(300 * time.Millisecond)
	defer leakTimer.Stop()
drainGlobex:
	for {
		select {
		case frame, ok := <-globexStream:
			if !ok {
				break drainGlobex
			}
			if frame.Event != "heartbeat" && frame.Event != "connected" {
				if strings.Contains(frame.Data, createdID) || strings.Contains(frame.Data, fx.AcmeTenantID.String()) {
					t.Fatalf("tenant isolation breach: Globex SSE stream on nodeB received Acme event %+v", frame)
				}
			}
		case <-leakTimer.C:
			break drainGlobex
		}
	}

	// 4. Cluster leader election & failover on core.cluster_leases.
	leaderCtxA, cancelLeaderA := context.WithCancel(ctx)
	defer cancelLeaderA()
	leaderCtxB, cancelLeaderB := context.WithCancel(ctx)
	defer cancelLeaderB()

	leaseTTL := 2 * time.Second
	nodeA.rt.StartLeaderLoop(leaderCtxA, leaseTTL)
	nodeB.rt.StartLeaderLoop(leaderCtxB, leaseTTL)

	waitCondition(t, 5*time.Second, "exactly one active HA leader", func() (bool, error) {
		return nodeA.rt.IsLeader() != nodeB.rt.IsLeader(), nil
	})

	var holderID string
	if err := env.Pool.QueryRow(ctx, `SELECT holder_id FROM core.cluster_leases WHERE lease_key = $1`, helpdesk.LeaseKeyCoordinator).Scan(&holderID); err != nil {
		t.Fatalf("query cluster_leases: %v", err)
	}
	if holderID != "ha-node-a" && holderID != "ha-node-b" {
		t.Fatalf("cluster lease holder_id = %q, want ha-node-a or ha-node-b", holderID)
	}

	firstLeaderIsA := nodeA.rt.IsLeader()
	if firstLeaderIsA {
		cancelLeaderA()
	} else {
		cancelLeaderB()
	}

	waitCondition(t, 6*time.Second, "standby node leader failover", func() (bool, error) {
		if firstLeaderIsA {
			return nodeB.rt.IsLeader() && !nodeA.rt.IsLeader(), nil
		}
		return nodeA.rt.IsLeader() && !nodeB.rt.IsLeader(), nil
	})
}
