package iam

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"

	connect "connectrpc.com/connect/v2"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
)

func TestCedarSchemaValidationAndHasGuards(t *testing.T) {
	t.Parallel()

	resolved, err := ValidateSchema(CoreCedarSchema())
	if err != nil {
		t.Fatalf("ValidateSchema(CoreCedarSchema) failed: %v", err)
	}
	for _, requiredEntity := range []cedar.EntityType{
		"Ygg::User", "Ygg::ServiceAccount", "Ygg::System", "Ygg::Role", "Ygg::Tenant", "Ygg::OrgUnit",
	} {
		if _, ok := resolved.Entities[requiredEntity]; !ok {
			t.Fatalf("core schema missing entity %s", requiredEntity)
		}
	}

	eng, err := NewCedarEngine(DefaultCorePolicies(), WithCoreSchema())
	if err != nil {
		t.Fatalf("NewCedarEngine(DefaultCorePolicies, WithCoreSchema) failed: %v", err)
	}
	if eng.PolicyCount() == 0 {
		t.Fatal("expected non-zero default core policies")
	}

	// Accessing optional attribute `org_unit_id` without a `has` guard must be rejected (H-2).
	unsafePolicy := []byte(`
permit (
    principal is Ygg::User,
    action == Ygg::Action::"iam.me",
    resource is Ygg::User
) when {
    principal.org_unit_id == "ou-1"
};
`)
	if err := eng.Reload(unsafePolicy); err == nil {
		t.Fatal("expected Reload to reject policy accessing optional attribute without `has` guard")
	}

	// Guarded optional attribute access must pass strict validation.
	safePolicy := []byte(`
permit (
    principal is Ygg::User,
    action == Ygg::Action::"iam.me",
    resource is Ygg::User
) when {
    principal has org_unit_id && principal.org_unit_id == "ou-1"
};
`)
	if err := eng.Reload(safePolicy); err != nil {
		t.Fatalf("expected Reload to accept `has`-guarded optional attribute, got: %v", err)
	}
}

func TestCedarEngine_ThreePrincipalTypesAndForbidOverride(t *testing.T) {
	t.Parallel()

	eng, err := NewCedarEngine(DefaultCorePolicies(), WithCoreSchema())
	if err != nil {
		t.Fatalf("NewCedarEngine failed: %v", err)
	}

	tenantA := uuid.MustParse("01930000-0000-7000-8000-000000000010")
	tenantB := uuid.MustParse("01930000-0000-7000-8000-000000000020")
	userID := uuid.MustParse("01930000-0000-7000-8000-000000000001")
	saID := uuid.MustParse("01930000-0000-7000-8000-000000000002")
	sysID := uuid.MustParse("01930000-0000-7000-8000-000000000003")

	tenantAUID := cedar.NewEntityUID("Ygg::Tenant", cedar.String(tenantA.String()))
	tenantBUID := cedar.NewEntityUID("Ygg::Tenant", cedar.String(tenantB.String()))
	entities := cedar.EntityMap{
		tenantAUID: NewTenantEntity(tenantA, "active"),
		tenantBUID: NewTenantEntity(tenantB, "active"),
	}

	// Unauthenticated must fail with Unauthenticated.
	err = Authorize(context.Background(), eng, "shell.manifest.read", tenantAUID, entities)
	var ce *errcontract.Error
	if !errors.As(err, &ce) || ce.ConnectCode != connect.CodeUnauthenticated {
		t.Fatalf("expected Unauthenticated, got %v", err)
	}

	// User same tenant -> Allow.
	userCtx := WithPrincipal(context.Background(), Principal{
		UserID:        userID,
		TenantID:      tenantA,
		PrincipalType: txmanager.PrincipalUser,
		Roles:         []string{"operator"},
		Authenticated: true,
	})
	if err := Authorize(userCtx, eng, "shell.manifest.read", tenantAUID, entities); err != nil {
		t.Fatalf("expected user same-tenant manifest read allow, got %v", err)
	}

	// User cross tenant -> PermissionDenied("err.iam.permission_denied").
	err = Authorize(userCtx, eng, "shell.manifest.read", tenantBUID, entities)
	if !errors.As(err, &ce) || ce.ConnectCode != connect.CodePermissionDenied || ce.I18nKey != "err.iam.permission_denied" {
		t.Fatalf("expected PermissionDenied(err.iam.permission_denied), got %v", err)
	}

	// ServiceAccount same tenant manifest -> Allow, but switch_tenant -> Forbid!
	saCtx := WithPrincipal(context.Background(), Principal{
		UserID:        saID,
		TenantID:      tenantA,
		PrincipalType: txmanager.PrincipalServiceAccount,
		Roles:         []string{"integration_sync"},
		Scopes:        []string{"tickets:read"},
		Authenticated: true,
	})
	if err := Authorize(saCtx, eng, "shell.manifest.read", tenantAUID, entities); err != nil {
		t.Fatalf("expected service account same-tenant manifest read allow, got %v", err)
	}
	err = Authorize(saCtx, eng, "iam.switch_tenant", tenantBUID, entities)
	if !errors.As(err, &ce) || ce.ConnectCode != connect.CodePermissionDenied {
		t.Fatalf("expected ServiceAccount switch_tenant forbid, got %v", err)
	}

	// System global principal -> Allow across tenants, unless untrusted!
	sysCtx := WithPrincipal(context.Background(), Principal{
		UserID:        sysID,
		PrincipalType: txmanager.PrincipalSystem,
		Roles:         []string{"workflow_engine"},
		Authenticated: true,
	})
	if err := Authorize(sysCtx, eng, "shell.manifest.read", tenantBUID, entities); err != nil {
		t.Fatalf("expected trusted System manifest read allow, got %v", err)
	}

	// Explicit forbid override on suspended tenant.
	suspendedEntities := cedar.EntityMap{
		tenantAUID: NewTenantEntity(tenantA, "suspended"),
	}
	err = Authorize(userCtx, eng, "shell.manifest.read", tenantAUID, suspendedEntities)
	if !errors.As(err, &ce) || ce.ConnectCode != connect.CodePermissionDenied {
		t.Fatalf("expected suspended tenant to deny User manifest read, got %v", err)
	}

	// Explicit forbid override on inactive User.
	userUID := cedar.NewEntityUID("Ygg::User", cedar.String(userID.String()))
	inactiveEntities := cedar.EntityMap{
		tenantAUID: NewTenantEntity(tenantA, "active"),
		userUID: cedar.Entity{
			UID:        userUID,
			Parents:    cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(cedar.RecordMap{"active": cedar.False, "tenant_id": cedar.String(tenantA.String())}),
			Tags:       cedar.NewRecord(nil),
		},
	}
	err = Authorize(userCtx, eng, "shell.manifest.read", tenantAUID, inactiveEntities)
	if !errors.As(err, &ce) || ce.ConnectCode != connect.CodePermissionDenied {
		t.Fatalf("expected inactive user forbid override, got %v", err)
	}
}

func TestCedarEngine_IndexedBucketsAndEquivalence(t *testing.T) {
	t.Parallel()

	var doc strings.Builder
	doc.WriteString(`
forbid (principal, action, resource) when {
    (principal is Ygg::User || principal is Ygg::ServiceAccount) && !principal.active
};
forbid (principal is Ygg::ServiceAccount, action == Ygg::Action::"delete", resource);
`)

	actions := []string{"view", "create", "update", "delete", "approve", "export", "assign", "close", "reopen", "archive"}
	for i := range 1000 {
		act := actions[i%len(actions)]
		switch i % 3 {
		case 0:
			fmt.Fprintf(&doc, `
permit (principal is Ygg::User in Ygg::Role::"r_%d", action == Ygg::Action::%q, resource is Ygg::Ticket)
when { principal.active && resource.tenant_id == principal.tenant_id };
`, i%20, act)
		case 1:
			fmt.Fprintf(&doc, `
permit (principal is Ygg::ServiceAccount in Ygg::Role::"sa_%d", action == Ygg::Action::%q, resource is Ygg::Ticket)
when { principal.active && resource.tenant_id == principal.tenant_id };
`, i%10, act)
		default:
			fmt.Fprintf(&doc, `
permit (principal is Ygg::System in Ygg::Role::"sys_%d", action == Ygg::Action::%q, resource is Ygg::Ticket)
when { principal.trusted };
`, i%5, act)
		}
	}

	raw := []byte(doc.String())
	eng, err := NewCedarEngine(raw)
	if err != nil {
		t.Fatalf("NewCedarEngine(1002 policies) failed: %v", err)
	}
	if eng.PolicyCount() != 1002 {
		t.Fatalf("expected 1002 policies, got %d", eng.PolicyCount())
	}

	// Verify O(1) bucket partitioning scans only a small slice of the 1002 policies!
	candidates := eng.CandidatePolicyCount("Ygg::User", cedar.NewEntityUID("Ygg::Action", "approve"))
	if candidates >= 80 {
		t.Fatalf("expected indexed bucket lookup to scan < 80 policies out of 1002, scanned %d", candidates)
	}

	// Verify full semantic equivalence against unindexed cedar.NewPolicySetFromBytes.
	fullSet, err := cedar.NewPolicySetFromBytes("ref.cedar", raw)
	if err != nil {
		t.Fatalf("NewPolicySetFromBytes failed: %v", err)
	}

	entities := cedar.EntityMap{
		cedar.NewEntityUID("Ygg::User", "u1"): {
			UID:        cedar.NewEntityUID("Ygg::User", "u1"),
			Parents:    cedar.NewEntityUIDSet(cedar.NewEntityUID("Ygg::Role", "r_3")),
			Attributes: cedar.NewRecord(cedar.RecordMap{"active": cedar.True, "tenant_id": cedar.String("t1")}),
			Tags:       cedar.NewRecord(nil),
		},
		cedar.NewEntityUID("Ygg::User", "u_inactive"): {
			UID:        cedar.NewEntityUID("Ygg::User", "u_inactive"),
			Parents:    cedar.NewEntityUIDSet(cedar.NewEntityUID("Ygg::Role", "r_3")),
			Attributes: cedar.NewRecord(cedar.RecordMap{"active": cedar.False, "tenant_id": cedar.String("t1")}),
			Tags:       cedar.NewRecord(nil),
		},
		cedar.NewEntityUID("Ygg::ServiceAccount", "sa1"): {
			UID:        cedar.NewEntityUID("Ygg::ServiceAccount", "sa1"),
			Parents:    cedar.NewEntityUIDSet(cedar.NewEntityUID("Ygg::Role", "sa_1")),
			Attributes: cedar.NewRecord(cedar.RecordMap{"active": cedar.True, "tenant_id": cedar.String("t1")}),
			Tags:       cedar.NewRecord(nil),
		},
		cedar.NewEntityUID("Ygg::System", "sys1"): {
			UID:        cedar.NewEntityUID("Ygg::System", "sys1"),
			Parents:    cedar.NewEntityUIDSet(cedar.NewEntityUID("Ygg::Role", "sys_2")),
			Attributes: cedar.NewRecord(cedar.RecordMap{"trusted": cedar.True}),
			Tags:       cedar.NewRecord(nil),
		},
		cedar.NewEntityUID("Ygg::Ticket", "tkt1"): {
			UID:        cedar.NewEntityUID("Ygg::Ticket", "tkt1"),
			Parents:    cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(cedar.RecordMap{"tenant_id": cedar.String("t1")}),
			Tags:       cedar.NewRecord(nil),
		},
		cedar.NewEntityUID("Ygg::Ticket", "tkt_other"): {
			UID:        cedar.NewEntityUID("Ygg::Ticket", "tkt_other"),
			Parents:    cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(cedar.RecordMap{"tenant_id": cedar.String("t2")}),
			Tags:       cedar.NewRecord(nil),
		},
	}

	reqs := []cedar.Request{
		{
			Principal: cedar.NewEntityUID("Ygg::User", "u1"),
			Action:    cedar.NewEntityUID("Ygg::Action", "delete"),
			Resource:  cedar.NewEntityUID("Ygg::Ticket", "tkt1"),
		},
		{
			Principal: cedar.NewEntityUID("Ygg::User", "u_inactive"),
			Action:    cedar.NewEntityUID("Ygg::Action", "delete"),
			Resource:  cedar.NewEntityUID("Ygg::Ticket", "tkt1"),
		},
		{
			Principal: cedar.NewEntityUID("Ygg::ServiceAccount", "sa1"),
			Action:    cedar.NewEntityUID("Ygg::Action", "create"),
			Resource:  cedar.NewEntityUID("Ygg::Ticket", "tkt1"),
		},
		{
			Principal: cedar.NewEntityUID("Ygg::ServiceAccount", "sa1"),
			Action:    cedar.NewEntityUID("Ygg::Action", "delete"),
			Resource:  cedar.NewEntityUID("Ygg::Ticket", "tkt1"),
		},
		{
			Principal: cedar.NewEntityUID("Ygg::User", "u1"),
			Action:    cedar.NewEntityUID("Ygg::Action", "delete"),
			Resource:  cedar.NewEntityUID("Ygg::Ticket", "tkt_other"),
		},
		{
			Principal: cedar.NewEntityUID("Ygg::System", "sys1"),
			Action:    cedar.NewEntityUID("Ygg::Action", "update"),
			Resource:  cedar.NewEntityUID("Ygg::Ticket", "tkt_other"),
		},
	}

	for i, r := range reqs {
		gotDec, _, err := eng.Evaluate(r, entities)
		if err != nil {
			t.Fatalf("req %d Evaluate failed: %v", i, err)
		}
		wantDec, _ := cedar.Authorize(fullSet, entities, r)
		if gotDec != wantDec {
			t.Fatalf("req %d decision mismatch: indexed=%v full=%v", i, gotDec, wantDec)
		}
	}
}

func TestCedarEngine_AtomicReloadAndConcurrency(t *testing.T) {
	t.Parallel()

	docA := DefaultCorePolicies()
	docB := append(append([]byte(nil), docA...), []byte(`
permit (
    principal is Ygg::User,
    action == Ygg::Action::"iam.switch_tenant",
    resource is Ygg::OrgUnit
) when {
    principal.active
};
`)...)

	eng, err := NewCedarEngine(docA, WithCoreSchema())
	if err != nil {
		t.Fatalf("NewCedarEngine failed: %v", err)
	}

	userUID := cedar.NewEntityUID("Ygg::User", "u-1")
	tenantUID := cedar.NewEntityUID("Ygg::Tenant", "t-1")
	entities := cedar.EntityMap{
		userUID: {
			UID:        userUID,
			Parents:    cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(cedar.RecordMap{"active": cedar.True, "tenant_id": cedar.String("t-1")}),
			Tags:       cedar.NewRecord(nil),
		},
		tenantUID: {
			UID:        tenantUID,
			Parents:    cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(cedar.RecordMap{"tenant_id": cedar.String("t-1"), "status": cedar.String("active")}),
			Tags:       cedar.NewRecord(nil),
		},
	}

	// Failed Reload must preserve active snapshot.
	if err := eng.Reload([]byte("invalid { cedar")); err == nil {
		t.Fatal("expected parse error on invalid reload")
	}
	if err := eng.Reload([]byte("   \t\n ")); !errors.Is(err, ErrEmptyPolicyDocument) {
		t.Fatalf("expected ErrEmptyPolicyDocument, got %v", err)
	}

	allowReq := cedar.Request{
		Principal: userUID,
		Action:    cedar.NewEntityUID("Ygg::Action", "shell.manifest.read"),
		Resource:  tenantUID,
	}
	denyReq := cedar.Request{
		Principal: cedar.NewEntityUID("Ygg::ServiceAccount", "sa-1"),
		Action:    cedar.NewEntityUID("Ygg::Action", "iam.switch_tenant"),
		Resource:  tenantUID,
	}

	const readers = 16
	const iters = 300
	var wg sync.WaitGroup
	errCh := make(chan error, readers+1)

	for r := range readers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iters {
				if (id+i)%2 == 0 {
					dec, _, evalErr := eng.Evaluate(allowReq, entities)
					if evalErr != nil {
						errCh <- evalErr
						return
					}
					if dec != cedar.Allow {
						errCh <- errors.New("expected Allow for valid user manifest read")
						return
					}
				} else {
					dec, _, evalErr := eng.Evaluate(denyReq, entities)
					if evalErr != nil {
						errCh <- evalErr
						return
					}
					if dec != cedar.Deny {
						errCh <- errors.New("expected Deny for ServiceAccount switch_tenant")
						return
					}
				}
			}
		}(r)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := range 30 {
			if i%5 == 4 {
				if err := eng.Reload([]byte("broken {")); err == nil {
					errCh <- errors.New("expected error on invalid reload")
					return
				}
				continue
			}
			doc := docA
			if i%2 == 1 {
				doc = docB
			}
			if err := eng.Reload(doc); err != nil {
				errCh <- err
				return
			}
		}
	}()

	wg.Wait()
	close(errCh)
	for e := range errCh {
		t.Fatalf("concurrent evaluate/reload error: %v", e)
	}
}
