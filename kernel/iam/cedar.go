package iam

import (
	"bytes"
	"context"
	_ "embed"
	"errors"
	"fmt"
	"iter"
	"slices"
	"strings"
	"sync/atomic"

	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/cedar-policy/cedar-go"
	xast "github.com/cedar-policy/cedar-go/x/exp/ast"
	"github.com/cedar-policy/cedar-go/x/exp/schema"
	"github.com/cedar-policy/cedar-go/x/exp/schema/resolved"
	"github.com/cedar-policy/cedar-go/x/exp/schema/validate"
	"github.com/google/uuid"
)

//go:embed core.cedarschema
var embeddedCoreSchema []byte

const corePoliciesText = `
// 1. Active users can inspect their own session profile, log out, manage own sessions,
//    change their own password (unless impersonating), or stop impersonation.
permit (
    principal is Ygg::User,
    action in [
        Ygg::Action::"iam.me",
        Ygg::Action::"iam.logout",
        Ygg::Action::"iam.sessions.self",
        Ygg::Action::"iam.password.change",
        Ygg::Action::"iam.impersonate.stop"
    ],
    resource is Ygg::User
) when {
    principal.active &&
    principal == resource
};

// 2. Active users can attempt tenant/branch switch (target membership enforced in DB tx).
permit (
    principal is Ygg::User,
    action == Ygg::Action::"iam.switch_tenant",
    resource is Ygg::Tenant
) when {
    principal.active
};

permit (
    principal is Ygg::User,
    action == Ygg::Action::"iam.switch_tenant",
    resource is Ygg::OrgUnit
) when {
    principal.active
};

// 3. Active users can read shell manifest and core navigation within their active tenant.
permit (
    principal is Ygg::User,
    action in [Ygg::Action::"shell.manifest.read", Ygg::Action::"shell.nav.view"],
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id &&
    (if resource has status then resource.status == "active" else true)
};

// 4. Active service accounts can inspect Me and tenant manifest within their tenant.
permit (
    principal is Ygg::ServiceAccount,
    action == Ygg::Action::"iam.me",
    resource is Ygg::ServiceAccount
) when {
    principal.active &&
    principal == resource
};

permit (
    principal is Ygg::ServiceAccount,
    action in [Ygg::Action::"shell.manifest.read", Ygg::Action::"shell.nav.view"],
    resource is Ygg::Tenant
) when {
    principal.active &&
    resource.tenant_id == principal.tenant_id &&
    (if resource has status then resource.status == "active" else true)
};

// 5. Trusted System principals can operate within their declared tenant_scope.
permit (
    principal is Ygg::System,
    action in [Ygg::Action::"iam.me", Ygg::Action::"iam.logout"],
    resource is Ygg::System
) when {
    principal.trusted &&
    principal == resource
};

permit (
    principal is Ygg::System,
    action in [Ygg::Action::"iam.me", Ygg::Action::"iam.logout", Ygg::Action::"shell.manifest.read", Ygg::Action::"shell.nav.view"],
    resource is Ygg::Tenant
) when {
    principal.trusted &&
    (principal.tenant_scope == "*" || principal.tenant_scope == resource.tenant_id)
};

// 6. Active tenant administrators can manage Admin Console, quotas, API keys, and webhooks.
permit (
    principal is Ygg::User,
    action in [
        Ygg::Action::"core.iam.impersonate",
        Ygg::Action::"core.privacy.read",
        Ygg::Action::"core.privacy.manage",
        Ygg::Action::"core.admin.backup.manage",
        Ygg::Action::"core.admin.module.manage",
        Ygg::Action::"core.iam.sessions.manage",
        Ygg::Action::"core.iam.api_keys.read",
        Ygg::Action::"core.iam.api_keys.manage",
        Ygg::Action::"core.tenant.quota.read",
        Ygg::Action::"core.tenant.quota.manage",
        Ygg::Action::"core.webhook.read",
        Ygg::Action::"core.webhook.manage",
        Ygg::Action::"core.customfield.read",
        Ygg::Action::"core.customfield.manage",
        Ygg::Action::"core.bulkio.read",
        Ygg::Action::"core.bulkio.manage",
        Ygg::Action::"core.collab.read",
        Ygg::Action::"core.collab.write",
        Ygg::Action::"core.collab.delete",
        Ygg::Action::"core.report.read",
        Ygg::Action::"core.report.manage",
        Ygg::Action::"core.report.run",
        Ygg::Action::"core.barcode.render",
        Ygg::Action::"core.admin.users.read",
        Ygg::Action::"core.admin.users.manage",
        Ygg::Action::"core.admin.roles.read",
        Ygg::Action::"core.admin.roles.manage",
        Ygg::Action::"core.admin.workflows.manage",
        Ygg::Action::"core.admin.config.manage",
        Ygg::Action::"core.admin.audit.read",
        Ygg::Action::"core.privacy.read",
        Ygg::Action::"core.privacy.manage",
        Ygg::Action::"core.admin.jobs.manage"
    ],
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id &&
    principal has roles &&
    (principal.roles.contains("admin") || principal.roles.contains("tenant_admin") || principal.roles.contains("super_admin"))
};

permit (
    principal is Ygg::User,
    action in [
        Ygg::Action::"core.customfield.read",
        Ygg::Action::"core.bulkio.read",
        Ygg::Action::"core.collab.read",
        Ygg::Action::"core.collab.write",
        Ygg::Action::"core.report.read",
        Ygg::Action::"core.report.run",
        Ygg::Action::"core.barcode.render"
    ],
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id
};

// 6b. Platform super_admin Users and active ServiceAccounts can invoke authorized tenant/API actions.
permit (
    principal is Ygg::User,
    action in [
        Ygg::Action::"core.tenant.provision",
        Ygg::Action::"core.tenant.manage",
        Ygg::Action::"core.admin.backup.manage",
        Ygg::Action::"core.admin.module.manage"
    ],
    resource is Ygg::Tenant
) when {
    principal.active &&
    principal has roles &&
    principal.roles.contains("super_admin")
};

permit (
    principal is Ygg::ServiceAccount,
    action in [
        Ygg::Action::"core.iam.api_keys.read",
        Ygg::Action::"core.tenant.quota.read",
        Ygg::Action::"core.webhook.read",
        Ygg::Action::"core.webhook.manage",
        Ygg::Action::"core.customfield.read",
        Ygg::Action::"core.customfield.manage",
        Ygg::Action::"core.bulkio.read",
        Ygg::Action::"core.bulkio.manage",
        Ygg::Action::"core.collab.read",
        Ygg::Action::"core.collab.write",
        Ygg::Action::"core.report.read",
        Ygg::Action::"core.report.manage",
        Ygg::Action::"core.report.run",
        Ygg::Action::"core.barcode.render",
        Ygg::Action::"core.privacy.read",
        Ygg::Action::"core.admin.users.read",
        Ygg::Action::"core.admin.audit.read"
    ],
    resource is Ygg::Tenant
) when {
    principal.active &&
    resource.tenant_id == principal.tenant_id &&
    (if resource has status then resource.status == "active" else true)
};

permit (
    principal is Ygg::User,
    action in [
        Ygg::Action::"core.iam.impersonate",
        Ygg::Action::"core.privacy.read",
        Ygg::Action::"core.privacy.manage",
        Ygg::Action::"core.admin.backup.manage",
        Ygg::Action::"core.admin.module.manage",
        Ygg::Action::"core.iam.sessions.manage",
        Ygg::Action::"core.admin.users.read",
        Ygg::Action::"core.admin.users.manage",
        Ygg::Action::"core.admin.roles.read",
        Ygg::Action::"core.admin.roles.manage",
        Ygg::Action::"core.admin.workflows.manage",
        Ygg::Action::"core.admin.config.manage",
        Ygg::Action::"core.admin.audit.read",
        Ygg::Action::"core.privacy.read",
        Ygg::Action::"core.privacy.manage",
        Ygg::Action::"core.admin.jobs.manage"
    ],
    resource is Ygg::OrgUnit
) when {
    principal.active &&
    principal has tenant_id &&
    resource.tenant_id == principal.tenant_id &&
    principal has roles &&
    (principal.roles.contains("admin") || principal.roles.contains("tenant_admin") || principal.roles.contains("super_admin"))
};

permit (
    principal is Ygg::System,
    action in [
        Ygg::Action::"core.tenant.provision",
        Ygg::Action::"core.tenant.manage",
        Ygg::Action::"core.admin.backup.manage",
        Ygg::Action::"core.admin.module.manage",
        Ygg::Action::"core.tenant.quota.read",
        Ygg::Action::"core.tenant.quota.manage",
        Ygg::Action::"core.iam.api_keys.read",
        Ygg::Action::"core.iam.api_keys.manage",
        Ygg::Action::"core.webhook.read",
        Ygg::Action::"core.webhook.manage",
        Ygg::Action::"core.customfield.read",
        Ygg::Action::"core.customfield.manage",
        Ygg::Action::"core.bulkio.read",
        Ygg::Action::"core.bulkio.manage",
        Ygg::Action::"core.collab.read",
        Ygg::Action::"core.collab.write",
        Ygg::Action::"core.collab.delete",
        Ygg::Action::"core.report.read",
        Ygg::Action::"core.report.manage",
        Ygg::Action::"core.report.run",
        Ygg::Action::"core.barcode.render",
        Ygg::Action::"core.privacy.read",
        Ygg::Action::"core.privacy.manage",
        Ygg::Action::"core.admin.backup.manage",
        Ygg::Action::"core.admin.module.manage",
        Ygg::Action::"core.iam.sessions.manage",
        Ygg::Action::"core.admin.users.read",
        Ygg::Action::"core.admin.users.manage",
        Ygg::Action::"core.admin.roles.read",
        Ygg::Action::"core.admin.roles.manage",
        Ygg::Action::"core.admin.workflows.manage",
        Ygg::Action::"core.admin.config.manage",
        Ygg::Action::"core.admin.audit.read",
        Ygg::Action::"core.privacy.read",
        Ygg::Action::"core.privacy.manage",
        Ygg::Action::"core.admin.jobs.manage"
    ],
    resource is Ygg::Tenant
) when {
    principal.trusted &&
    (principal.tenant_scope == "*" || principal.tenant_scope == resource.tenant_id)
};

// F1. Inactive User or ServiceAccount is always denied.
forbid (
    principal,
    action,
    resource
) when {
    (principal is Ygg::User || principal is Ygg::ServiceAccount) &&
    !principal.active
};

// F2. ServiceAccounts cannot switch tenants/branches.
forbid (
    principal is Ygg::ServiceAccount,
    action == Ygg::Action::"iam.switch_tenant",
    resource
);

// F4. Impersonating sessions cannot chain impersonation, change passwords, manage API keys/tenants, or mutate roles.
forbid (
    principal is Ygg::User,
    action in [
        Ygg::Action::"core.iam.impersonate",
        Ygg::Action::"core.privacy.read",
        Ygg::Action::"core.privacy.manage",
        Ygg::Action::"core.admin.backup.manage",
        Ygg::Action::"core.admin.module.manage",
        Ygg::Action::"core.iam.sessions.manage",
        Ygg::Action::"core.iam.api_keys.manage",
        Ygg::Action::"core.tenant.provision",
        Ygg::Action::"core.tenant.manage",
        Ygg::Action::"core.admin.backup.manage",
        Ygg::Action::"core.admin.module.manage",
        Ygg::Action::"iam.password.change",
        Ygg::Action::"core.admin.users.manage",
        Ygg::Action::"core.admin.roles.manage"
    ],
    resource
) when {
    principal has impersonated &&
    principal.impersonated
};

// F3. Cross-tenant shell manifest access is forbidden for Users and ServiceAccounts.
forbid (
    principal is Ygg::User,
    action in [Ygg::Action::"shell.manifest.read", Ygg::Action::"shell.nav.view"],
    resource is Ygg::Tenant
) when {
    if principal has tenant_id then resource.tenant_id != principal.tenant_id else true
};

forbid (
    principal is Ygg::ServiceAccount,
    action in [Ygg::Action::"shell.manifest.read", Ygg::Action::"shell.nav.view"],
    resource is Ygg::Tenant
) when {
    resource.tenant_id != principal.tenant_id
};
`

var (
	// ErrPolicySetNotLoaded indicates Evaluate was called before a policy snapshot was loaded.
	ErrPolicySetNotLoaded = errors.New("iam: cedar policy set is not loaded")
	// ErrEmptyPolicyDocument indicates Reload received an empty policy document.
	ErrEmptyPolicyDocument = errors.New("iam: cedar policy document is empty")
)

// CoreCedarSchema returns a copy of the embedded core Cedar schema document.
func CoreCedarSchema() []byte {
	return bytes.Clone(embeddedCoreSchema)
}

// DefaultCorePolicies returns the baseline Cedar policies for core IAM and Shell endpoints.
func DefaultCorePolicies() []byte {
	return []byte(corePoliciesText)
}

// ValidateSchema parses and resolves a .cedarschema document via cedar-go/x/exp/schema.
func ValidateSchema(schemaDoc []byte) (*resolved.Schema, error) {
	if len(bytes.TrimSpace(schemaDoc)) == 0 {
		return nil, errors.New("iam: cedar schema document is empty")
	}
	var s schema.Schema
	s.SetFilename("yggdrasil.cedarschema")
	if err := s.UnmarshalCedar(schemaDoc); err != nil {
		return nil, fmt.Errorf("iam: parse cedar schema: %w", err)
	}
	res, err := s.Resolve()
	if err != nil {
		return nil, fmt.Errorf("iam: resolve cedar schema: %w", err)
	}
	return res, nil
}

// CedarOption configures a CedarEngine.
type CedarOption func(*cedarOptions)

type cedarOptions struct {
	schemaDoc []byte
	useCore   bool
}

// WithSchema enforces strict schema validation on all policies loaded into CedarEngine.
func WithSchema(schemaDoc []byte) CedarOption {
	return func(o *cedarOptions) {
		o.schemaDoc = bytes.Clone(schemaDoc)
		o.useCore = false
	}
}

// WithCoreSchema enforces strict validation against the embedded core.cedarschema.
func WithCoreSchema() CedarOption {
	return func(o *cedarOptions) {
		o.useCore = true
		o.schemaDoc = nil
	}
}

type policyIndexKey struct {
	principalType cedar.EntityType
	action        cedar.EntityUID
}

type policyEntry struct {
	id     cedar.PolicyID
	policy *cedar.Policy
}

type policySnapshot struct {
	total   int
	buckets map[policyIndexKey][]policyEntry
}

// indexedBucketIter implements cedar.PolicyIterator without heap-allocating per request.
type indexedBucketIter struct {
	buckets [4][]policyEntry
}

func (it indexedBucketIter) All() iter.Seq2[cedar.PolicyID, *cedar.Policy] {
	return func(yield func(cedar.PolicyID, *cedar.Policy) bool) {
		for i := range it.buckets {
			for _, entry := range it.buckets[i] {
				if !yield(entry.id, entry.policy) {
					return
				}
			}
		}
	}
}

func (s *policySnapshot) lookup(req cedar.Request) indexedBucketIter {
	var it indexedBucketIter
	pt := req.Principal.Type
	act := req.Action
	var zeroAction cedar.EntityUID

	it.buckets[0] = s.buckets[policyIndexKey{principalType: pt, action: act}]
	if act != zeroAction {
		it.buckets[1] = s.buckets[policyIndexKey{principalType: pt, action: zeroAction}]
	}
	if pt != "" {
		it.buckets[2] = s.buckets[policyIndexKey{principalType: "", action: act}]
		if act != zeroAction {
			it.buckets[3] = s.buckets[policyIndexKey{principalType: "", action: zeroAction}]
		}
	}
	return it
}

// CedarEngine evaluates Cedar authorization requests against an atomically swapped,
// (PrincipalType, Action)-indexed policy snapshot.
type CedarEngine struct {
	snapshot  atomic.Pointer[policySnapshot]
	schema    *resolved.Schema
	validator *validate.Validator
}

// NewCedarEngine constructs a CedarEngine and loads initial policyDoc.
// The embedded core.cedarschema is always validated at startup; pass WithCoreSchema
// or WithSchema to enforce strict policy typechecking during Reload.
func NewCedarEngine(policyDoc []byte, opts ...CedarOption) (*CedarEngine, error) {
	if _, err := ValidateSchema(embeddedCoreSchema); err != nil {
		return nil, fmt.Errorf("iam: validate embedded core schema: %w", err)
	}

	var cfg cedarOptions
	for _, opt := range opts {
		if opt != nil {
			opt(&cfg)
		}
	}

	eng := &CedarEngine{}
	var schemaBytes []byte
	if cfg.useCore {
		schemaBytes = embeddedCoreSchema
	} else if len(cfg.schemaDoc) > 0 {
		schemaBytes = cfg.schemaDoc
	}

	if len(schemaBytes) > 0 {
		res, err := ValidateSchema(schemaBytes)
		if err != nil {
			return nil, err
		}
		eng.schema = res
		eng.validator = validate.New(res, validate.WithStrict())
	}

	if err := eng.Reload(policyDoc); err != nil {
		return nil, err
	}
	return eng, nil
}

// Reload parses, optionally schema-validates, indexes, and atomically swaps policyDoc.
// Any parse or validation error preserves the previously active snapshot untouched.
func (e *CedarEngine) Reload(policyDoc []byte) error {
	if e == nil {
		return ErrPolicySetNotLoaded
	}
	if len(bytes.TrimSpace(policyDoc)) == 0 {
		return ErrEmptyPolicyDocument
	}

	policies, err := cedar.NewPolicyListFromBytes("yggdrasil.cedar", policyDoc)
	if err != nil {
		return fmt.Errorf("iam: parse cedar policies: %w", err)
	}

	snap := &policySnapshot{
		total:   len(policies),
		buckets: make(map[policyIndexKey][]policyEntry),
	}

	usedIDs := make(map[cedar.PolicyID]struct{}, len(policies))
	for i, p := range policies {
		pid := resolvePolicyID(p, i, usedIDs)
		if e.validator != nil {
			if err := e.validator.Policy(string(pid), (*xast.Policy)(p.AST())); err != nil {
				return fmt.Errorf("iam: validate cedar policy %s against schema: %w", pid, err)
			}
		}
		indexPolicy(snap, pid, p, e.schema)
	}

	e.snapshot.Store(snap)
	return nil
}

func resolvePolicyID(p *cedar.Policy, idx int, used map[cedar.PolicyID]struct{}) cedar.PolicyID {
	if ann := p.Annotations(); ann != nil {
		if rawID, ok := ann["id"]; ok && rawID != "" {
			candidate := cedar.PolicyID(rawID)
			if _, exists := used[candidate]; !exists {
				used[candidate] = struct{}{}
				return candidate
			}
		}
	}
	pid := cedar.PolicyID(fmt.Sprintf("policy%d", idx))
	for _, exists := used[pid]; exists; _, exists = used[pid] {
		idx++
		pid = cedar.PolicyID(fmt.Sprintf("policy%d", idx))
	}
	used[pid] = struct{}{}
	return pid
}

func indexPolicy(snap *policySnapshot, pid cedar.PolicyID, p *cedar.Policy, res *resolved.Schema) {
	policyAST := (*xast.Policy)(p.AST())
	pt := extractPrincipalType(policyAST.Principal)
	actions, wildcardAction := extractActionTargets(policyAST.Action, res)

	entry := policyEntry{id: pid, policy: p}
	if wildcardAction {
		key := policyIndexKey{principalType: pt}
		snap.buckets[key] = append(snap.buckets[key], entry)
		return
	}

	seen := make(map[cedar.EntityUID]struct{}, len(actions))
	for _, act := range actions {
		if _, dup := seen[act]; dup {
			continue
		}
		seen[act] = struct{}{}
		key := policyIndexKey{principalType: pt, action: act}
		snap.buckets[key] = append(snap.buckets[key], entry)
	}
}

func extractPrincipalType(scope xast.IsPrincipalScopeNode) cedar.EntityType {
	switch sc := scope.(type) {
	case xast.ScopeTypeEq:
		return sc.Entity.Type
	case xast.ScopeTypeIs:
		return sc.Type
	case xast.ScopeTypeIsIn:
		return sc.Type
	default:
		// ScopeTypeAll and untyped ScopeTypeIn (e.g. principal in Role) can match any principal type.
		return ""
	}
}

func extractActionTargets(scope xast.IsActionScopeNode, res *resolved.Schema) ([]cedar.EntityUID, bool) {
	switch sc := scope.(type) {
	case xast.ScopeTypeAll:
		return nil, true
	case xast.ScopeTypeEq:
		return []cedar.EntityUID{sc.Entity}, false
	case xast.ScopeTypeIn:
		if res == nil {
			return nil, true
		}
		return expandActionDescendants(res, []cedar.EntityUID{sc.Entity}), false
	case xast.ScopeTypeInSet:
		if len(sc.Entities) == 0 {
			return nil, false
		}
		if res == nil {
			return sc.Entities, false
		}
		return expandActionDescendants(res, sc.Entities), false
	default:
		return nil, true
	}
}

func expandActionDescendants(res *resolved.Schema, roots []cedar.EntityUID) []cedar.EntityUID {
	out := make([]cedar.EntityUID, 0, len(roots))
	out = append(out, roots...)
	for _, root := range roots {
		for candidateUID := range res.Actions {
			if candidateUID != root && isResolvedActionDescendant(res, candidateUID, root) {
				out = append(out, candidateUID)
			}
		}
	}
	return out
}

func isResolvedActionDescendant(res *resolved.Schema, actionUID, ancestorUID cedar.EntityUID) bool {
	visited := map[cedar.EntityUID]struct{}{actionUID: {}}
	stack := []cedar.EntityUID{actionUID}
	for len(stack) > 0 {
		curr := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		act, ok := res.Actions[curr]
		if !ok {
			continue
		}
		for parent := range act.Entity.Parents.All() {
			if parent == ancestorUID {
				return true
			}
			if _, seen := visited[parent]; !seen {
				visited[parent] = struct{}{}
				stack = append(stack, parent)
			}
		}
	}
	return false
}

// ValidateEntities validates an EntityMap against the engine's schema (or the core schema if none was pinned).
func (e *CedarEngine) ValidateEntities(entities cedar.EntityMap) error {
	v := e.validator
	if v == nil {
		res, err := ValidateSchema(embeddedCoreSchema)
		if err != nil {
			return err
		}
		v = validate.New(res, validate.WithStrict())
	}
	return v.Entities(entities)
}

// Evaluate runs Cedar authorization against the active indexed PolicySet snapshot.
func (e *CedarEngine) Evaluate(req cedar.Request, entities cedar.EntityGetter) (cedar.Decision, cedar.Diagnostic, error) {
	if e == nil {
		return cedar.Deny, cedar.Diagnostic{}, ErrPolicySetNotLoaded
	}
	snap := e.snapshot.Load()
	if snap == nil {
		return cedar.Deny, cedar.Diagnostic{}, ErrPolicySetNotLoaded
	}

	decision, diag := cedar.Authorize(snap.lookup(req), entities, req)
	return decision, diag, nil
}

// PolicyCount returns the total number of policies in the active snapshot.
func (e *CedarEngine) PolicyCount() int {
	if e == nil {
		return 0
	}
	snap := e.snapshot.Load()
	if snap == nil {
		return 0
	}
	return snap.total
}

// CandidatePolicyCount returns the number of policies scanned for the given (PrincipalType, Action) request.
func (e *CedarEngine) CandidatePolicyCount(principalType cedar.EntityType, action cedar.EntityUID) int {
	if e == nil {
		return 0
	}
	snap := e.snapshot.Load()
	if snap == nil {
		return 0
	}
	it := snap.lookup(cedar.Request{
		Principal: cedar.NewEntityUID(principalType, "probe"),
		Action:    action,
	})
	count := 0
	for range it.All() {
		count++
	}
	return count
}

// Authorize checks whether the Principal in ctx is permitted to perform action on resource.
// For ServiceAccount callers, action scopes[] are also strictly enforced outside basic identity/shell probes.
// Unauthenticated callers receive errcontract.Unauthenticated; Cedar deny or evaluation errors
// fail closed with errcontract.PermissionDenied("err.iam.permission_denied").
func Authorize(ctx context.Context, eng *CedarEngine, action string, resource cedar.EntityUID, entities cedar.EntityGetter) error {
	p := PrincipalFromContext(ctx)
	if !p.Authenticated {
		return errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if eng == nil || action == "" {
		return errcontract.PermissionDenied("err.iam.permission_denied")
	}
	if p.PrincipalType == txmanager.PrincipalServiceAccount && !isBaseServiceAccountAction(action) {
		if !HasScope(p, action) {
			return errcontract.PermissionDenied("err.iam.permission_denied")
		}
	}
	principalUID, ok := p.EntityUID()
	if !ok {
		return errcontract.PermissionDenied("err.iam.permission_denied")
	}

	req := cedar.Request{
		Principal: principalUID,
		Action:    cedar.NewEntityUID("Ygg::Action", cedar.String(action)),
		Resource:  resource,
		Context:   cedar.NewRecord(nil),
	}

	getter := newPrincipalEntityOverlay(p, principalUID, entities)
	decision, _, err := eng.Evaluate(req, getter)
	if err != nil || decision != cedar.Allow {
		return errcontract.PermissionDenied("err.iam.permission_denied")
	}
	return nil
}

func isBaseServiceAccountAction(action string) bool {
	return action == "iam.me" || action == "shell.manifest.read" || action == "shell.nav.view"
}

// HasScope reports whether p holds a matching scope for action (exact, "*", or "<prefix>*").
func HasScope(p Principal, action string) bool {
	if !p.Authenticated || action == "" {
		return false
	}
	if p.PrincipalType != txmanager.PrincipalServiceAccount {
		return true
	}
	for _, raw := range p.Scopes {
		s := strings.TrimSpace(raw)
		if s == "" {
			continue
		}
		if s == "*" || s == action {
			return true
		}
		if strings.HasSuffix(s, "*") && strings.HasPrefix(action, strings.TrimSuffix(s, "*")) {
			return true
		}
	}
	return false
}

// RequireScope verifies that an authenticated ServiceAccount holds the required scope for action.
func RequireScope(ctx context.Context, action string) error {
	p := PrincipalFromContext(ctx)
	if !p.Authenticated {
		return errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if !HasScope(p, action) {
		return errcontract.PermissionDenied("err.iam.permission_denied")
	}
	return nil
}

type principalEntityOverlay struct {
	base         cedar.EntityGetter
	principalUID cedar.EntityUID
	principal    cedar.Entity
	roles        map[cedar.EntityUID]cedar.Entity
}

func newPrincipalEntityOverlay(p Principal, uid cedar.EntityUID, base cedar.EntityGetter) cedar.EntityGetter {
	roleUIDs := make([]cedar.EntityUID, 0, len(p.Roles))
	roleValues := make([]cedar.Value, 0, len(p.Roles))
	roleMap := make(map[cedar.EntityUID]cedar.Entity, len(p.Roles))
	for _, r := range p.Roles {
		if r == "" {
			continue
		}
		rUID := cedar.NewEntityUID("Ygg::Role", cedar.String(r))
		roleUIDs = append(roleUIDs, rUID)
		roleValues = append(roleValues, cedar.String(r))
		roleMap[rUID] = cedar.Entity{
			UID:        rUID,
			Parents:    cedar.NewEntityUIDSet(),
			Attributes: cedar.NewRecord(nil),
			Tags:       cedar.NewRecord(nil),
		}
	}

	attrs := make(cedar.RecordMap, 6)
	switch p.PrincipalType {
	case txmanager.PrincipalUser:
		attrs["active"] = cedar.Boolean(true)
		attrs["roles"] = cedar.NewSet(roleValues...)
		attrs["impersonated"] = cedar.Boolean(p.IsImpersonating())
		if p.TenantID != uuid.Nil {
			attrs["tenant_id"] = cedar.String(p.TenantID.String())
		}
		if p.OrgUnitID != uuid.Nil {
			attrs["org_unit_id"] = cedar.String(p.OrgUnitID.String())
		}
	case txmanager.PrincipalServiceAccount:
		attrs["active"] = cedar.Boolean(true)
		attrs["roles"] = cedar.NewSet(roleValues...)
		scopeValues := make([]cedar.Value, 0, len(p.Scopes))
		for _, s := range p.Scopes {
			if s != "" {
				scopeValues = append(scopeValues, cedar.String(s))
			}
		}
		attrs["scopes"] = cedar.NewSet(scopeValues...)
		if p.TenantID != uuid.Nil {
			attrs["tenant_id"] = cedar.String(p.TenantID.String())
		}
		if p.OrgUnitID != uuid.Nil {
			attrs["org_unit_id"] = cedar.String(p.OrgUnitID.String())
		}
	case txmanager.PrincipalSystem:
		attrs["trusted"] = cedar.Boolean(true)
		tenantScope := "*"
		if p.TenantID != uuid.Nil {
			tenantScope = p.TenantID.String()
		}
		attrs["tenant_scope"] = cedar.String(tenantScope)
	}

	return &principalEntityOverlay{
		base:         base,
		principalUID: uid,
		principal: cedar.Entity{
			UID:        uid,
			Parents:    cedar.NewEntityUIDSet(roleUIDs...),
			Attributes: cedar.NewRecord(attrs),
			Tags:       cedar.NewRecord(nil),
		},
		roles: roleMap,
	}
}

func (o *principalEntityOverlay) Get(uid cedar.EntityUID) (cedar.Entity, bool) {
	if o.base != nil {
		if ent, ok := o.base.Get(uid); ok {
			return ent, true
		}
	}
	if uid == o.principalUID {
		return o.principal, true
	}
	if rEnt, ok := o.roles[uid]; ok {
		return rEnt, true
	}
	return cedar.Entity{}, false
}

// NewTenantEntity constructs a Cedar Ygg::Tenant entity for authorization checks.
func NewTenantEntity(tenantID uuid.UUID, status string) cedar.Entity {
	attrs := cedar.RecordMap{
		"tenant_id": cedar.String(tenantID.String()),
	}
	if status != "" {
		attrs["status"] = cedar.String(status)
	}
	return cedar.Entity{
		UID:        cedar.NewEntityUID("Ygg::Tenant", cedar.String(tenantID.String())),
		Parents:    cedar.NewEntityUIDSet(),
		Attributes: cedar.NewRecord(attrs),
		Tags:       cedar.NewRecord(nil),
	}
}

// NewOrgUnitEntity constructs a Cedar Ygg::OrgUnit entity parented by Ygg::Tenant.
func NewOrgUnitEntity(tenantID, orgUnitID uuid.UUID, kind string) cedar.Entity {
	attrs := cedar.RecordMap{
		"tenant_id":   cedar.String(tenantID.String()),
		"org_unit_id": cedar.String(orgUnitID.String()),
	}
	if kind != "" {
		attrs["kind"] = cedar.String(kind)
	}
	return cedar.Entity{
		UID:        cedar.NewEntityUID("Ygg::OrgUnit", cedar.String(orgUnitID.String())),
		Parents:    cedar.NewEntityUIDSet(cedar.NewEntityUID("Ygg::Tenant", cedar.String(tenantID.String()))),
		Attributes: cedar.NewRecord(attrs),
		Tags:       cedar.NewRecord(nil),
	}
}

// SliceRolesSet helper converts string roles into a sorted slice without duplicates.
func normalizeUniqueStrings(items []string) []string {
	if len(items) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(items))
	out := make([]string, 0, len(items))
	for _, item := range items {
		if item == "" {
			continue
		}
		if _, ok := seen[item]; ok {
			continue
		}
		seen[item] = struct{}{}
		out = append(out, item)
	}
	slices.Sort(out)
	return out
}
