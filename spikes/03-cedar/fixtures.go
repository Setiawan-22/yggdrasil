package cedarspike

import (
	"fmt"
	"strings"

	"github.com/cedar-policy/cedar-go"
)

// MaxBranchApprovalAmount is the integer minor-unit threshold for branch-level approval.
const MaxBranchApprovalAmount int64 = 50_000_000

const corePoliciesText = `
// 1. User RBAC + ABAC branch approval
permit (
    principal is Ygg::User in Ygg::Role::"branch_approver",
    action == Ygg::Action::"approve",
    resource is Ygg::Ticket
) when {
    principal.active &&
    resource.tenant_id == principal.tenant_id &&
    resource.branch_id == principal.branch_id &&
    resource.amount < 50000000
};

// 2. User operator CRUD within same tenant and branch on unlocked tickets
permit (
    principal is Ygg::User in Ygg::Role::"operator",
    action in [Ygg::Action::"view", Ygg::Action::"create", Ygg::Action::"update"],
    resource is Ygg::Ticket
) when {
    principal.active &&
    resource.tenant_id == principal.tenant_id &&
    resource.branch_id == principal.branch_id &&
    !resource.locked
};

// 3. User director tiered approval across branches within same tenant
permit (
    principal is Ygg::User in Ygg::Role::"director",
    action == Ygg::Action::"approve",
    resource is Ygg::Ticket
) when {
    principal.active &&
    principal.mfa_verified &&
    resource.tenant_id == principal.tenant_id &&
    resource.amount <= principal.approval_limit
};

// 4. ServiceAccount scoped API / webhook ingestion
permit (
    principal is Ygg::ServiceAccount in Ygg::Role::"integration_sync",
    action in [Ygg::Action::"view", Ygg::Action::"create", Ygg::Action::"webhook_ingest"],
    resource is Ygg::Ticket
) when {
    principal.active &&
    principal.scopes.contains("tickets:write") &&
    resource.tenant_id == principal.tenant_id &&
    resource.branch_id == principal.branch_id &&
    resource.amount < 50000000
};

// 5. System kernel worker automation
permit (
    principal is Ygg::System in Ygg::Role::"workflow_engine",
    action in [Ygg::Action::"view", Ygg::Action::"system_sweep", Ygg::Action::"approve"],
    resource is Ygg::Ticket
) when {
    principal.trusted &&
    (principal.tenant_scope == "*" || principal.tenant_scope == resource.tenant_id)
};

// F1. Inactive User or ServiceAccount is always denied
forbid (
    principal,
    action,
    resource
) when {
    (principal is Ygg::User || principal is Ygg::ServiceAccount) &&
    !principal.active
};

// F2. Defense-in-depth cross-tenant denial for User and ServiceAccount
forbid (
    principal,
    action,
    resource is Ygg::Ticket
) when {
    (principal is Ygg::User || principal is Ygg::ServiceAccount) &&
    resource.tenant_id != principal.tenant_id
};

// F3. ServiceAccount cannot delete tickets or manage policies
forbid (
    principal is Ygg::ServiceAccount,
    action in [Ygg::Action::"delete", Ygg::Action::"manage_policy"],
    resource
);

// F4. Locked tickets cannot be updated by non-System principals
forbid (
    principal,
    action == Ygg::Action::"update",
    resource is Ygg::Ticket
) when {
    !(principal is Ygg::System) &&
    resource.locked
};

// F5. Legal hold overrides even System approval and deletion
forbid (
    principal,
    action in [Ygg::Action::"delete", Ygg::Action::"approve"],
    resource is Ygg::Ticket
) when {
    resource.tags.contains("legal_hold")
};

// F6. Quarantined tickets block ServiceAccount webhook ingestion even when scoped
forbid (
    principal is Ygg::ServiceAccount,
    action == Ygg::Action::"webhook_ingest",
    resource is Ygg::Ticket
) when {
    resource.tags.contains("quarantined")
};
`

const corePolicyCount = 11

// CorePolicies returns the baseline Cedar policy document covering User, ServiceAccount, and System.
func CorePolicies() []byte {
	return []byte(corePoliciesText)
}

// BuildBenchmarkPolicies builds a deterministic Cedar policy document containing exactly total policies
// (minimum corePolicyCount = 11), combining core rules with mixed RBAC+ABAC permit and forbid rules.
func BuildBenchmarkPolicies(total int) []byte {
	if total <= corePolicyCount {
		return CorePolicies()
	}

	var b strings.Builder
	b.Grow(total * 280)
	b.WriteString(corePoliciesText)

	userRoles := []string{"branch_approver", "operator", "director", "auditor", "support_lead", "finance_reviewer"}
	departments := []string{"finance", "support", "ops", "risk", "compliance"}
	branches := []string{
		"branch-a1", "branch-a2", "branch-a3", "branch-a4",
		"branch-b1", "branch-b2", "branch-b3", "branch-b4",
		"branch-c1", "branch-c2", "branch-c3", "branch-c4",
	}
	userActions := []string{"view", "create", "update", "approve", "export"}
	saActions := []string{"view", "create", "webhook_ingest"}
	sysActions := []string{"view", "system_sweep", "approve"}

	extra := total - corePolicyCount
	for i := range extra {
		branch := branches[i%len(branches)]
		amountCap := MaxBranchApprovalAmount - int64((i%5)*1_000_000)

		switch {
		case i%10 < 6:
			// User RBAC + ABAC rules (mix of permit and forbid)
			role := userRoles[i%len(userRoles)]
			dept := departments[i%len(departments)]
			act := userActions[i%len(userActions)]
			if i%4 == 3 {
				fmt.Fprintf(&b, `
forbid (
    principal is Ygg::User in Ygg::Role::%q,
    action == Ygg::Action::%q,
    resource is Ygg::Ticket
) when {
    principal.department == %q &&
    resource.branch_id == %q &&
    resource.amount >= %d &&
    resource.tags.contains("high_risk_%d")
};
`, role, act, dept, branch, amountCap, i%7)
			} else {
				fmt.Fprintf(&b, `
permit (
    principal is Ygg::User in Ygg::Role::%q,
    action == Ygg::Action::%q,
    resource is Ygg::Ticket
) when {
    principal.active &&
    principal.department == %q &&
    resource.tenant_id == principal.tenant_id &&
    resource.branch_id == principal.branch_id &&
    resource.branch_id == %q &&
    resource.amount < %d
};
`, role, act, dept, branch, amountCap)
			}

		case i%10 < 8:
			// ServiceAccount scoped rules (mix of permit and forbid)
			act := saActions[i%len(saActions)]
			scope := fmt.Sprintf("tickets:tier_%d", i%4)
			if i%10 == 7 {
				fmt.Fprintf(&b, `
forbid (
    principal is Ygg::ServiceAccount in Ygg::Role::"webhook_ingestor",
    action == Ygg::Action::%q,
    resource is Ygg::Ticket
) when {
    resource.branch_id == %q &&
    resource.tags.contains("blocked_sa_%d")
};
`, act, branch, i%5)
			} else {
				fmt.Fprintf(&b, `
permit (
    principal is Ygg::ServiceAccount in Ygg::Role::"integration_sync",
    action == Ygg::Action::%q,
    resource is Ygg::Ticket
) when {
    principal.active &&
    principal.scopes.contains(%q) &&
    resource.tenant_id == principal.tenant_id &&
    resource.branch_id == principal.branch_id &&
    resource.branch_id == %q &&
    resource.amount < %d
};
`, act, scope, branch, MaxBranchApprovalAmount)
			}

		default:
			// System worker rules (mix of permit and forbid)
			act := sysActions[i%len(sysActions)]
			component := fmt.Sprintf("worker_%d", i%5)
			if i%3 == 0 {
				fmt.Fprintf(&b, `
forbid (
    principal is Ygg::System in Ygg::Role::"retention_purger",
    action == Ygg::Action::%q,
    resource is Ygg::Ticket
) when {
    principal.component == %q &&
    resource.tags.contains("freeze_%d")
};
`, act, component, i%4)
			} else {
				fmt.Fprintf(&b, `
permit (
    principal is Ygg::System in Ygg::Role::"workflow_engine",
    action == Ygg::Action::%q,
    resource is Ygg::Ticket
) when {
    principal.trusted &&
    principal.component == %q &&
    (principal.tenant_scope == "*" || principal.tenant_scope == resource.tenant_id) &&
    resource.branch_id == %q
};
`, act, component, branch)
			}
		}
	}

	return []byte(b.String())
}

// BuildEntities returns a deterministic 145-entity Cedar EntityMap covering Tenants,
// Branches, Roles, Users, ServiceAccounts, Systems, and Tickets.
func BuildEntities() cedar.EntityMap {
	entities := make(cedar.EntityMap, 150)

	tenants := []string{"tenant-a", "tenant-b", "tenant-c"}
	for _, tid := range tenants {
		uid := cedar.NewEntityUID("Ygg::Tenant", cedar.String(tid))
		entities[uid] = cedar.Entity{
			UID:        uid,
			Parents:    cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(cedar.RecordMap{"status": cedar.String("active")}),
			Tags:       cedar.NewRecord(nil),
		}
	}

	branches := []struct {
		id     string
		tenant string
	}{
		{"branch-a1", "tenant-a"}, {"branch-a2", "tenant-a"}, {"branch-a3", "tenant-a"}, {"branch-a4", "tenant-a"},
		{"branch-b1", "tenant-b"}, {"branch-b2", "tenant-b"}, {"branch-b3", "tenant-b"}, {"branch-b4", "tenant-b"},
		{"branch-c1", "tenant-c"}, {"branch-c2", "tenant-c"}, {"branch-c3", "tenant-c"}, {"branch-c4", "tenant-c"},
	}
	for _, br := range branches {
		uid := cedar.NewEntityUID("Ygg::Branch", cedar.String(br.id))
		entities[uid] = cedar.Entity{
			UID:     uid,
			Parents: cedar.NewEntityUIDSet(cedar.NewEntityUID("Ygg::Tenant", cedar.String(br.tenant))),
			Attributes: cedar.NewRecord(cedar.RecordMap{
				"tenant_id": cedar.String(br.tenant),
			}),
			Tags: cedar.NewRecord(nil),
		}
	}

	roles := []string{
		"branch_approver", "operator", "director", "auditor", "support_lead",
		"finance_reviewer", "integration_sync", "webhook_ingestor", "workflow_engine", "retention_purger",
	}
	for _, r := range roles {
		uid := cedar.NewEntityUID("Ygg::Role", cedar.String(r))
		entities[uid] = cedar.Entity{
			UID:        uid,
			Parents:    cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(nil),
			Tags:       cedar.NewRecord(nil),
		}
	}

	// 40 Users (user-01..user-40)
	departments := []string{"finance", "support", "ops", "risk", "compliance"}
	for i := 1; i <= 40; i++ {
		br := branches[(i-1)%len(branches)]
		role := roles[(i-1)%6]
		active := i != 39 // user-39 is inactive for forbid testing
		mfa := i%2 == 1
		limit := MaxBranchApprovalAmount
		if role == "director" {
			limit = 200_000_000
		}

		// Deterministic known test principals for explicit unit/benchmark assertions.
		if i == 1 {
			br = branches[0] // tenant-a, branch-a1
			role = "branch_approver"
			active = true
		} else if i == 2 {
			br = branches[0] // tenant-a, branch-a1
			role = "operator"
			active = true
		} else if i == 3 {
			br = branches[0] // tenant-a, branch-a1
			role = "director"
			active = true
			mfa = true
			limit = 200_000_000
		}

		uid := cedar.NewEntityUID("Ygg::User", cedar.String(fmt.Sprintf("user-%02d", i)))
		entities[uid] = cedar.Entity{
			UID:     uid,
			Parents: cedar.NewEntityUIDSet(cedar.NewEntityUID("Ygg::Role", cedar.String(role))),
			Attributes: cedar.NewRecord(cedar.RecordMap{
				"tenant_id":      cedar.String(br.tenant),
				"branch_id":      cedar.String(br.id),
				"department":     cedar.String(departments[(i-1)%len(departments)]),
				"approval_limit": cedar.Long(limit),
				"active":         cedar.Boolean(active),
				"mfa_verified":   cedar.Boolean(mfa),
			}),
			Tags: cedar.NewRecord(nil),
		}
	}

	// 15 ServiceAccounts (sa-01..sa-15)
	for i := 1; i <= 15; i++ {
		br := branches[(i-1)%len(branches)]
		role := "integration_sync"
		if i%3 == 0 {
			role = "webhook_ingestor"
		}
		active := i != 15 // sa-15 is inactive
		if i == 1 {
			br = branches[0] // tenant-a, branch-a1
			role = "integration_sync"
			active = true
		}

		uid := cedar.NewEntityUID("Ygg::ServiceAccount", cedar.String(fmt.Sprintf("sa-%02d", i)))
		entities[uid] = cedar.Entity{
			UID:     uid,
			Parents: cedar.NewEntityUIDSet(cedar.NewEntityUID("Ygg::Role", cedar.String(role))),
			Attributes: cedar.NewRecord(cedar.RecordMap{
				"tenant_id": cedar.String(br.tenant),
				"branch_id": cedar.String(br.id),
				"scopes":    cedar.NewSet(cedar.String("tickets:read"), cedar.String("tickets:write")),
				"active":    cedar.Boolean(active),
			}),
			Tags: cedar.NewRecord(nil),
		}
	}

	// 5 System principals (sys-01..sys-05)
	systemConfigs := []struct {
		id          string
		role        string
		component   string
		tenantScope string
		trusted     bool
	}{
		{"sys-01", "workflow_engine", "escalation_worker", "*", true},
		{"sys-02", "workflow_engine", "sla_monitor", "tenant-a", true},
		{"sys-03", "retention_purger", "archiver", "*", true},
		{"sys-04", "workflow_engine", "untrusted_plugin", "tenant-a", false},
		{"sys-05", "workflow_engine", "billing_sync", "tenant-b", true},
	}
	for _, sc := range systemConfigs {
		uid := cedar.NewEntityUID("Ygg::System", cedar.String(sc.id))
		entities[uid] = cedar.Entity{
			UID:     uid,
			Parents: cedar.NewEntityUIDSet(cedar.NewEntityUID("Ygg::Role", cedar.String(sc.role))),
			Attributes: cedar.NewRecord(cedar.RecordMap{
				"component":    cedar.String(sc.component),
				"tenant_scope": cedar.String(sc.tenantScope),
				"trusted":      cedar.Boolean(sc.trusted),
			}),
			Tags: cedar.NewRecord(nil),
		}
	}

	// 60 Tickets (ticket-01..ticket-60)
	for i := 1; i <= 60; i++ {
		br := branches[(i-1)%len(branches)]
		amount := int64(10_000_000 + (i%4)*10_000_000)
		locked := false
		tags := cedar.NewSet(cedar.String("standard"))
		status := "pending"

		switch i {
		case 1:
			// Boundary allow: tenant-a, branch-a1, amount == 49_999_999
			br = branches[0]
			amount = MaxBranchApprovalAmount - 1
		case 2:
			// Boundary deny: tenant-a, branch-a1, amount == 50_000_000
			br = branches[0]
			amount = MaxBranchApprovalAmount
		case 3:
			// Branch mismatch in same tenant: tenant-a, branch-a2
			br = branches[1]
			amount = 10_000_000
		case 4:
			// Cross-tenant: tenant-b, branch-b1
			br = branches[4]
			amount = 10_000_000
		case 5:
			// Locked ticket in tenant-a, branch-a1
			br = branches[0]
			amount = 10_000_000
			locked = true
		case 6:
			// Legal hold ticket in tenant-a, branch-a1
			br = branches[0]
			amount = 10_000_000
			tags = cedar.NewSet(cedar.String("legal_hold"))
		case 7:
			// Quarantined ticket in tenant-a, branch-a1
			br = branches[0]
			amount = 10_000_000
			tags = cedar.NewSet(cedar.String("quarantined"))
		}

		uid := cedar.NewEntityUID("Ygg::Ticket", cedar.String(fmt.Sprintf("ticket-%02d", i)))
		entities[uid] = cedar.Entity{
			UID:     uid,
			Parents: cedar.NewEntityUIDSet(cedar.NewEntityUID("Ygg::Branch", cedar.String(br.id))),
			Attributes: cedar.NewRecord(cedar.RecordMap{
				"tenant_id": cedar.String(br.tenant),
				"branch_id": cedar.String(br.id),
				"amount":    cedar.Long(amount),
				"status":    cedar.String(status),
				"owner_id":  cedar.String(fmt.Sprintf("user-%02d", ((i-1)%40)+1)),
				"locked":    cedar.Boolean(locked),
				"tags":      tags,
			}),
			Tags: cedar.NewRecord(nil),
		}
	}

	return entities
}
