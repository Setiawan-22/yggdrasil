package cedarspike

import (
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/cedar-policy/cedar-go"
)

func req(principalType, principalID, actionID, resourceID string) cedar.Request {
	return cedar.Request{
		Principal: cedar.NewEntityUID(cedar.EntityType(principalType), cedar.String(principalID)),
		Action:    cedar.NewEntityUID("Ygg::Action", cedar.String(actionID)),
		Resource:  cedar.NewEntityUID("Ygg::Ticket", cedar.String(resourceID)),
		Context:   cedar.NewRecord(nil),
	}
}

func TestDatasetScaleAndParsing(t *testing.T) {
	entities := BuildEntities()
	if len(entities) < 100 {
		t.Fatalf("expected >= 100 entities, got %d", len(entities))
	}

	doc120 := BuildBenchmarkPolicies(120)
	if !strings.Contains(string(doc120), `Ygg::Role::"webhook_ingestor"`) || !strings.Contains(string(doc120), `Ygg::Role::"integration_sync"`) {
		t.Fatal("expected BuildBenchmarkPolicies(120) to emit both ServiceAccount forbid (webhook_ingestor) and permit (integration_sync) rules")
	}

	eng120, err := NewEngine(doc120)
	if err != nil {
		t.Fatalf("NewEngine(120) failed: %v", err)
	}
	if eng120.PolicyCount() != 120 {
		t.Fatalf("expected 120 policies, got %d", eng120.PolicyCount())
	}

	eng1000, err := NewEngine(BuildBenchmarkPolicies(1000))
	if err != nil {
		t.Fatalf("NewEngine(1000) failed: %v", err)
	}
	if eng1000.PolicyCount() != 1000 {
		t.Fatalf("expected 1000 policies, got %d", eng1000.PolicyCount())
	}
}

func TestAuthorize_UserAllowDenyAndForbidOverride(t *testing.T) {
	eng, err := NewEngine(CorePolicies())
	if err != nil {
		t.Fatalf("NewEngine failed: %v", err)
	}
	entities := BuildEntities()

	cases := []struct {
		name         string
		request      cedar.Request
		wantDecision cedar.Decision
		wantReason   bool
	}{
		{
			name:         "branch_approver_amount_49999999_same_branch_allow",
			request:      req("Ygg::User", "user-01", "approve", "ticket-01"),
			wantDecision: cedar.Allow,
			wantReason:   true,
		},
		{
			name:         "branch_approver_amount_50000000_boundary_deny",
			request:      req("Ygg::User", "user-01", "approve", "ticket-02"),
			wantDecision: cedar.Deny,
		},
		{
			name:         "branch_approver_branch_mismatch_deny",
			request:      req("Ygg::User", "user-01", "approve", "ticket-03"),
			wantDecision: cedar.Deny,
		},
		{
			name:         "branch_approver_cross_tenant_forbid",
			request:      req("Ygg::User", "user-01", "approve", "ticket-04"),
			wantDecision: cedar.Deny,
			wantReason:   true,
		},
		{
			name:         "branch_approver_legal_hold_forbid_overrides_permit",
			request:      req("Ygg::User", "user-01", "approve", "ticket-06"),
			wantDecision: cedar.Deny,
			wantReason:   true,
		},
		{
			name:         "operator_unlocked_update_allow",
			request:      req("Ygg::User", "user-02", "update", "ticket-01"),
			wantDecision: cedar.Allow,
			wantReason:   true,
		},
		{
			name:         "operator_locked_update_forbid_overrides_permit",
			request:      req("Ygg::User", "user-02", "update", "ticket-05"),
			wantDecision: cedar.Deny,
			wantReason:   true,
		},
		{
			name:         "director_mfa_tiered_approval_50000000_allow",
			request:      req("Ygg::User", "user-03", "approve", "ticket-02"),
			wantDecision: cedar.Allow,
			wantReason:   true,
		},
		{
			name:         "inactive_user_forbid",
			request:      req("Ygg::User", "user-39", "view", "ticket-01"),
			wantDecision: cedar.Deny,
			wantReason:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, diag, evalErr := eng.Evaluate(tc.request, entities)
			if evalErr != nil {
				t.Fatalf("Evaluate returned unexpected error: %v", evalErr)
			}
			if got != tc.wantDecision {
				t.Fatalf("decision = %v, want %v (reasons=%v, errors=%v)", got, tc.wantDecision, diag.Reasons, diag.Errors)
			}
			if tc.wantReason && len(diag.Reasons) == 0 {
				t.Fatalf("expected non-empty diagnostic reasons for %s", tc.name)
			}
		})
	}
}

func TestAuthorize_ServiceAccountAllowDenyAndForbidOverride(t *testing.T) {
	eng, err := NewEngine(CorePolicies())
	if err != nil {
		t.Fatalf("NewEngine failed: %v", err)
	}
	entities := BuildEntities()

	cases := []struct {
		name         string
		request      cedar.Request
		wantDecision cedar.Decision
		wantReason   bool
	}{
		{
			name:         "integration_sync_webhook_ingest_same_branch_allow",
			request:      req("Ygg::ServiceAccount", "sa-01", "webhook_ingest", "ticket-01"),
			wantDecision: cedar.Allow,
			wantReason:   true,
		},
		{
			name:         "integration_sync_amount_50000000_boundary_deny",
			request:      req("Ygg::ServiceAccount", "sa-01", "webhook_ingest", "ticket-02"),
			wantDecision: cedar.Deny,
		},
		{
			name:         "integration_sync_branch_mismatch_deny",
			request:      req("Ygg::ServiceAccount", "sa-01", "create", "ticket-03"),
			wantDecision: cedar.Deny,
		},
		{
			name:         "service_account_delete_explicit_forbid",
			request:      req("Ygg::ServiceAccount", "sa-01", "delete", "ticket-01"),
			wantDecision: cedar.Deny,
			wantReason:   true,
		},
		{
			name:         "integration_sync_quarantined_forbid_overrides_permit",
			request:      req("Ygg::ServiceAccount", "sa-01", "webhook_ingest", "ticket-07"),
			wantDecision: cedar.Deny,
			wantReason:   true,
		},
		{
			name:         "inactive_service_account_forbid",
			request:      req("Ygg::ServiceAccount", "sa-15", "view", "ticket-01"),
			wantDecision: cedar.Deny,
			wantReason:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, diag, evalErr := eng.Evaluate(tc.request, entities)
			if evalErr != nil {
				t.Fatalf("Evaluate returned unexpected error: %v", evalErr)
			}
			if got != tc.wantDecision {
				t.Fatalf("decision = %v, want %v (reasons=%v, errors=%v)", got, tc.wantDecision, diag.Reasons, diag.Errors)
			}
			if tc.wantReason && len(diag.Reasons) == 0 {
				t.Fatalf("expected non-empty diagnostic reasons for %s", tc.name)
			}
		})
	}
}

func TestAuthorize_SystemAllowDenyAndForbidOverride(t *testing.T) {
	eng, err := NewEngine(CorePolicies())
	if err != nil {
		t.Fatalf("NewEngine failed: %v", err)
	}
	entities := BuildEntities()

	cases := []struct {
		name         string
		request      cedar.Request
		wantDecision cedar.Decision
		wantReason   bool
	}{
		{
			name:         "global_workflow_engine_system_sweep_allow",
			request:      req("Ygg::System", "sys-01", "system_sweep", "ticket-04"),
			wantDecision: cedar.Allow,
			wantReason:   true,
		},
		{
			name:         "tenant_scoped_system_matching_tenant_allow",
			request:      req("Ygg::System", "sys-02", "approve", "ticket-01"),
			wantDecision: cedar.Allow,
			wantReason:   true,
		},
		{
			name:         "tenant_scoped_system_other_tenant_deny",
			request:      req("Ygg::System", "sys-02", "approve", "ticket-04"),
			wantDecision: cedar.Deny,
		},
		{
			name:         "untrusted_system_deny",
			request:      req("Ygg::System", "sys-04", "system_sweep", "ticket-01"),
			wantDecision: cedar.Deny,
		},
		{
			name:         "system_legal_hold_approve_forbid_overrides_permit",
			request:      req("Ygg::System", "sys-01", "approve", "ticket-06"),
			wantDecision: cedar.Deny,
			wantReason:   true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, diag, evalErr := eng.Evaluate(tc.request, entities)
			if evalErr != nil {
				t.Fatalf("Evaluate returned unexpected error: %v", evalErr)
			}
			if got != tc.wantDecision {
				t.Fatalf("decision = %v, want %v (reasons=%v, errors=%v)", got, tc.wantDecision, diag.Reasons, diag.Errors)
			}
			if tc.wantReason && len(diag.Reasons) == 0 {
				t.Fatalf("expected non-empty diagnostic reasons for %s", tc.name)
			}
		})
	}
}

func TestAuthorize_FailClosedEdgeCases(t *testing.T) {
	var uninitialized Engine
	got, _, err := uninitialized.Evaluate(req("Ygg::User", "user-01", "approve", "ticket-01"), BuildEntities())
	if !errors.Is(err, ErrPolicySetNotLoaded) {
		t.Fatalf("expected ErrPolicySetNotLoaded, got %v", err)
	}
	if got != cedar.Deny {
		t.Fatalf("expected Deny for uninitialized engine, got %v", got)
	}

	eng, err := NewEngine(CorePolicies())
	if err != nil {
		t.Fatalf("NewEngine failed: %v", err)
	}
	entities := BuildEntities()

	// Unknown principal must fail closed.
	got, _, err = eng.Evaluate(req("Ygg::User", "ghost-999", "approve", "ticket-01"), entities)
	if err != nil {
		t.Fatalf("Evaluate returned unexpected error: %v", err)
	}
	if got != cedar.Deny {
		t.Fatalf("expected Deny for unknown principal, got %v", got)
	}

	// Missing required attributes on principal must fail closed without panicking.
	sparseEntities := entities.Clone()
	incompleteUID := cedar.NewEntityUID("Ygg::User", "incomplete-user")
	sparseEntities[incompleteUID] = cedar.Entity{
		UID:        incompleteUID,
		Parents:    cedar.NewEntityUIDSet(cedar.NewEntityUID("Ygg::Role", "branch_approver")),
		Attributes: cedar.NewRecord(cedar.RecordMap{"active": cedar.True}),
		Tags:       cedar.NewRecord(nil),
	}
	got, diag, err := eng.Evaluate(req("Ygg::User", "incomplete-user", "approve", "ticket-01"), sparseEntities)
	if err != nil {
		t.Fatalf("Evaluate returned unexpected error: %v", err)
	}
	if got != cedar.Deny {
		t.Fatalf("expected Deny for principal missing attributes, got %v", got)
	}
	if len(diag.Errors) == 0 {
		t.Fatalf("expected evaluation error diagnostic for missing attributes")
	}
}

func TestEngineReload_PreservesActivePolicyOnInvalidInput(t *testing.T) {
	eng, err := NewEngine(CorePolicies())
	if err != nil {
		t.Fatalf("NewEngine failed: %v", err)
	}
	entities := BuildEntities()
	approveReq := req("Ygg::User", "user-01", "approve", "ticket-01")

	if err := eng.Reload([]byte("permit ( broken syntax ===")); err == nil {
		t.Fatal("expected Reload error on invalid Cedar syntax, got nil")
	}

	if err := eng.Reload([]byte("   \n\t  ")); !errors.Is(err, ErrEmptyPolicyDocument) {
		t.Fatalf("expected ErrEmptyPolicyDocument, got %v", err)
	}

	// Previously loaded PolicySet must remain intact.
	got, _, err := eng.Evaluate(approveReq, entities)
	if err != nil {
		t.Fatalf("Evaluate after failed Reload returned error: %v", err)
	}
	if got != cedar.Allow {
		t.Fatalf("expected Allow from preserved PolicySet, got %v", got)
	}

	// Valid reload adding a global forbid must immediately take effect.
	restrictive := append(CorePolicies(), []byte("\nforbid (principal, action, resource);\n")...)
	if err := eng.Reload(restrictive); err != nil {
		t.Fatalf("valid Reload failed: %v", err)
	}
	got, _, err = eng.Evaluate(approveReq, entities)
	if err != nil {
		t.Fatalf("Evaluate after restrictive Reload returned error: %v", err)
	}
	if got != cedar.Deny {
		t.Fatalf("expected Deny after restrictive Reload, got %v", got)
	}
}

func TestEngineConcurrentEvaluateAndReload(t *testing.T) {
	policySetA := BuildBenchmarkPolicies(120)
	policySetB := append([]byte(nil), policySetA...)
	policySetB = append(policySetB, []byte(`
permit (
    principal is Ygg::User in Ygg::Role::"auditor",
    action == Ygg::Action::"export",
    resource is Ygg::Ticket
) when {
    principal.active &&
    resource.tenant_id == principal.tenant_id
};
`)...)

	eng, err := NewEngine(policySetA)
	if err != nil {
		t.Fatalf("NewEngine failed: %v", err)
	}
	entities := BuildEntities()

	requests := []cedar.Request{
		req("Ygg::User", "user-01", "approve", "ticket-01"),
		req("Ygg::ServiceAccount", "sa-01", "webhook_ingest", "ticket-01"),
		req("Ygg::System", "sys-01", "system_sweep", "ticket-04"),
		req("Ygg::User", "user-01", "approve", "ticket-02"),
	}

	const readers = 16
	const evalsPerReader = 400
	const reloads = 40

	var wg sync.WaitGroup
	errCh := make(chan error, readers+1)

	for r := range readers {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := range evalsPerReader {
				rIdx := (workerID + i) % len(requests)
				dec, _, evalErr := eng.Evaluate(requests[rIdx], entities)
				if evalErr != nil {
					errCh <- evalErr
					return
				}
				// First 3 requests are always Allow in both A and B; 4th is always Deny.
				want := rIdx < 3
				if bool(dec) != want {
					errCh <- errors.New("unexpected decision drift during concurrent reload")
					return
				}
			}
		}(r)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range reloads {
			if i%5 == 4 {
				// Inject periodic bad reload to prove failed parses never corrupt concurrent readers.
				if reloadErr := eng.Reload([]byte("invalid cedar {")); reloadErr == nil {
					errCh <- errors.New("expected parse error for invalid reload")
					return
				}
				continue
			}
			doc := policySetA
			if i%2 == 1 {
				doc = policySetB
			}
			if reloadErr := eng.Reload(doc); reloadErr != nil {
				errCh <- reloadErr
				return
			}
		}
	}()

	wg.Wait()
	close(errCh)

	for e := range errCh {
		t.Fatalf("concurrent evaluate/reload failure: %v", e)
	}
}
