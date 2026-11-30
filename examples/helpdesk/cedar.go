package helpdesk

import (
	"bytes"
	_ "embed"
	"errors"

	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
)

//go:embed helpdesk.cedarschema
var embeddedHelpdeskSchemaFragment []byte

const helpdeskPoliciesText = `
// Helpdesk F1. Reject inactive Users and ServiceAccounts on Tickets explicitly.
forbid (
    principal,
    action,
    resource is Ygg::Ticket
) when {
    (principal is Ygg::User || principal is Ygg::ServiceAccount) &&
    !principal.active
};

// Helpdesk F2. Strictly forbid cross-tenant access to Tickets for Users and ServiceAccounts.
forbid (
    principal is Ygg::User,
    action,
    resource is Ygg::Ticket
) when {
    if principal has tenant_id then resource.tenant_id != principal.tenant_id else true
};

forbid (
    principal is Ygg::ServiceAccount,
    action,
    resource is Ygg::Ticket
) when {
    resource.tenant_id != principal.tenant_id
};

// Helpdesk F3. Strictly forbid cross-tenant helpdesk actions on Tenants and OrgUnits.
forbid (
    principal is Ygg::User,
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Tenant
) when {
    if principal has tenant_id then resource.tenant_id != principal.tenant_id else true
};

forbid (
    principal is Ygg::User,
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::OrgUnit
) when {
    if principal has tenant_id then resource.tenant_id != principal.tenant_id else true
};

// Helpdesk P1. Supervisors and Admins have full tenant-wide helpdesk permissions.
permit (
    principal is Ygg::User in Ygg::Role::"supervisor",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id &&
    (if resource has status then resource.status == "active" else true)
};

permit (
    principal is Ygg::User in Ygg::Role::"supervisor",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::OrgUnit
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id
};

permit (
    principal is Ygg::User in Ygg::Role::"supervisor",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Ticket
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id
};

permit (
    principal is Ygg::User in Ygg::Role::"admin",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id &&
    (if resource has status then resource.status == "active" else true)
};

permit (
    principal is Ygg::User in Ygg::Role::"admin",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::OrgUnit
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id
};

permit (
    principal is Ygg::User in Ygg::Role::"admin",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Ticket
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id
};

// Helpdesk P1b. Tenant Admins share full Helpdesk ticket and summary access within their tenant.
permit (
    principal is Ygg::User in Ygg::Role::"tenant_admin",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id &&
    (if resource has status then resource.status == "active" else true)
};

permit (
    principal is Ygg::User in Ygg::Role::"tenant_admin",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::OrgUnit
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id
};

permit (
    principal is Ygg::User in Ygg::Role::"tenant_admin",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Ticket
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id
};

// Helpdesk P2. Branch Agents can list/summarize on their tenant and operate only on tickets in their active org_unit_id.
// Agents cannot delete tickets or list across all branches.
permit (
    principal is Ygg::User in Ygg::Role::"agent",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id &&
    (if resource has status then resource.status == "active" else true)
};

permit (
    principal is Ygg::User in Ygg::Role::"agent",
    action in [
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach"
    ],
    resource is Ygg::Ticket
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id &&
    principal has org_unit_id &&
    resource.org_unit_id == principal.org_unit_id
};

// Helpdesk P3. ServiceAccounts follow the same role boundaries within their bound tenant.
permit (
    principal is Ygg::ServiceAccount in Ygg::Role::"supervisor",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Tenant
) when {
    principal.active &&
    resource.tenant_id == principal.tenant_id &&
    (if resource has status then resource.status == "active" else true)
};

permit (
    principal is Ygg::ServiceAccount in Ygg::Role::"supervisor",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Ticket
) when {
    principal.active &&
    resource.tenant_id == principal.tenant_id
};

permit (
    principal is Ygg::ServiceAccount in Ygg::Role::"agent",
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Tenant
) when {
    principal.active &&
    resource.tenant_id == principal.tenant_id &&
    (if resource has status then resource.status == "active" else true)
};

permit (
    principal is Ygg::ServiceAccount in Ygg::Role::"agent",
    action in [
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach"
    ],
    resource is Ygg::Ticket
) when {
    principal.active &&
    resource.tenant_id == principal.tenant_id &&
    principal has org_unit_id &&
    resource.org_unit_id == principal.org_unit_id
};

// Helpdesk P4. Trusted System principals within their declared tenant_scope.
permit (
    principal is Ygg::System,
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Tenant
) when {
    principal.trusted &&
    (principal.tenant_scope == "*" || principal.tenant_scope == resource.tenant_id)
};

permit (
    principal is Ygg::System,
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::OrgUnit
) when {
    principal.trusted &&
    (principal.tenant_scope == "*" || principal.tenant_scope == resource.tenant_id)
};

permit (
    principal is Ygg::System,
    action in [
        Ygg::Action::"helpdesk.ticket.list",
        Ygg::Action::"helpdesk.ticket.list_all_branches",
        Ygg::Action::"helpdesk.ticket.read",
        Ygg::Action::"helpdesk.ticket.create",
        Ygg::Action::"helpdesk.ticket.update",
        Ygg::Action::"helpdesk.ticket.delete",
        Ygg::Action::"helpdesk.ticket.comment",
        Ygg::Action::"helpdesk.ticket.attach",
        Ygg::Action::"helpdesk.summary.read"
    ],
    resource is Ygg::Ticket
) when {
    principal.trusted &&
    (principal.tenant_scope == "*" || principal.tenant_scope == resource.tenant_id)
};
`

// CombinedCedarSchema merges the kernel core Cedar schema with the Helpdesk
// entity and action declarations inside namespace Ygg.
func CombinedCedarSchema() ([]byte, error) {
	core := iam.CoreCedarSchema()
	closeBrace := bytes.LastIndexByte(core, '}')
	if closeBrace < 0 {
		return nil, errors.New("helpdesk: malformed core cedar schema missing closing brace")
	}

	var buf bytes.Buffer
	buf.Grow(len(core) + len(embeddedHelpdeskSchemaFragment) + 8)
	buf.Write(core[:closeBrace])
	buf.WriteByte('\n')
	buf.Write(bytes.TrimSpace(embeddedHelpdeskSchemaFragment))
	buf.WriteString("\n}\n")
	return buf.Bytes(), nil
}

// DefaultHelpdeskPolicies returns the baseline core policies extended with Helpdesk policies.
func DefaultHelpdeskPolicies() []byte {
	core := iam.DefaultCorePolicies()
	out := make([]byte, 0, len(core)+len(helpdeskPoliciesText)+2)
	out = append(out, core...)
	out = append(out, '\n')
	out = append(out, helpdeskPoliciesText...)
	return out
}

// NewCedarEngine builds a schema-validated CedarEngine for Helpdesk + Core IAM.
func NewCedarEngine() (*iam.CedarEngine, error) {
	schemaDoc, err := CombinedCedarSchema()
	if err != nil {
		return nil, err
	}
	return iam.NewCedarEngine(DefaultHelpdeskPolicies(), iam.WithSchema(schemaDoc))
}

func buildTicketEntity(
	tenantID, orgUnitID, ticketID uuid.UUID,
	status string,
	requesterID uuid.UUID,
	assigneeID uuid.NullUUID,
) (cedar.EntityUID, cedar.EntityGetter) {
	tenantUID := cedar.NewEntityUID("Ygg::Tenant", cedar.String(tenantID.String()))
	orgUnitUID := cedar.NewEntityUID("Ygg::OrgUnit", cedar.String(orgUnitID.String()))
	ticketUID := cedar.NewEntityUID("Ygg::Ticket", cedar.String(ticketID.String()))

	attrs := cedar.RecordMap{
		"tenant_id":   cedar.String(tenantID.String()),
		"org_unit_id": cedar.String(orgUnitID.String()),
	}
	if status != "" {
		attrs["status"] = cedar.String(status)
	}
	if requesterID != uuid.Nil {
		attrs["requester_membership_id"] = cedar.String(requesterID.String())
	}
	if assigneeID.Valid && assigneeID.UUID != uuid.Nil {
		attrs["assignee_membership_id"] = cedar.String(assigneeID.UUID.String())
	}

	return ticketUID, cedar.EntityMap{
		tenantUID: iam.NewTenantEntity(tenantID, "active"),
		orgUnitUID: cedar.Entity{
			UID:     orgUnitUID,
			Parents: cedar.NewEntityUIDSet(tenantUID),
			Attributes: cedar.NewRecord(cedar.RecordMap{
				"tenant_id": cedar.String(tenantID.String()),
			}),
			Tags: cedar.NewRecord(nil),
		},
		ticketUID: cedar.Entity{
			UID:        ticketUID,
			Parents:    cedar.NewEntityUIDSet(tenantUID, orgUnitUID),
			Attributes: cedar.NewRecord(attrs),
			Tags:       cedar.NewRecord(nil),
		},
	}
}
