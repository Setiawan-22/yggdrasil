package errcontract

import (
	"fmt"
	"maps"
	"sync"

	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
)

// Error is Yggdrasil's structured domain/application error mapped by ToConnectError
// into a ConnectRPC error carrying ygg.err.v1.ErrorDetail without exposing raw internals.
type Error struct {
	Code        string
	ConnectCode connect.Code
	I18nKey     string
	Params      map[string]string
	FieldErrors []*errv1.FieldErrorInfo
	Retryable   bool
	Cause       error
}

// Error implements error for internal logging and debugging.
func (e *Error) Error() string {
	if e == nil {
		return ""
	}
	if e.Cause != nil {
		return fmt.Sprintf("%s (%s): %v", e.Code, e.I18nKey, e.Cause)
	}
	return fmt.Sprintf("%s (%s)", e.Code, e.I18nKey)
}

// Unwrap returns the underlying cause for errors.Is / errors.As traversal.
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

// WithParams attaches interpolation parameters for i18n formatting.
func (e *Error) WithParams(params map[string]string) *Error {
	if e == nil || len(params) == 0 {
		return e
	}
	e.Params = maps.Clone(params)
	return e
}

// WithCause attaches an internal cause error (logged server-side, never serialized to clients).
func (e *Error) WithCause(cause error) *Error {
	if e == nil {
		return nil
	}
	e.Cause = cause
	return e
}

// WithFieldErrors appends structured per-field errors.
func (e *Error) WithFieldErrors(errs ...*errv1.FieldErrorInfo) *Error {
	if e == nil {
		return nil
	}
	for _, fe := range errs {
		if fe != nil {
			e.FieldErrors = append(e.FieldErrors, fe)
		}
	}
	return e
}

func defaultString(val, fallback string) string {
	if val == "" {
		return fallback
	}
	return val
}

func newContractError(code string, connectCode connect.Code, i18nKey, defaultKey string, retryable bool) *Error {
	return &Error{
		Code:        code,
		ConnectCode: connectCode,
		I18nKey:     defaultString(i18nKey, defaultKey),
		Retryable:   retryable,
	}
}

// ValidationFailed constructs a VALIDATION_FAILED (InvalidArgument) error.
func ValidationFailed(i18nKey string, fieldErrors ...*errv1.FieldErrorInfo) *Error {
	e := newContractError("VALIDATION_FAILED", connect.CodeInvalidArgument, i18nKey, "err.validation.failed", false)
	return e.WithFieldErrors(fieldErrors...)
}

// Unauthenticated constructs an UNAUTHENTICATED error.
func Unauthenticated(i18nKey string) *Error {
	return newContractError("UNAUTHENTICATED", connect.CodeUnauthenticated, i18nKey, "err.iam.unauthenticated", false)
}

// PermissionDenied constructs a PERMISSION_DENIED error.
func PermissionDenied(i18nKey string) *Error {
	return newContractError("PERMISSION_DENIED", connect.CodePermissionDenied, i18nKey, "err.iam.permission_denied", false)
}

// NotFound constructs a NOT_FOUND error.
func NotFound(i18nKey string) *Error {
	return newContractError("NOT_FOUND", connect.CodeNotFound, i18nKey, "err.resource.not_found", false)
}

// AlreadyExists constructs an ALREADY_EXISTS error.
func AlreadyExists(i18nKey string) *Error {
	return newContractError("ALREADY_EXISTS", connect.CodeAlreadyExists, i18nKey, "err.resource.already_exists", false)
}

// VersionConflict constructs a VERSION_CONFLICT (FailedPrecondition) error.
func VersionConflict(i18nKey string) *Error {
	return newContractError("VERSION_CONFLICT", connect.CodeFailedPrecondition, i18nKey, "err.concurrency.version_conflict", false)
}

// ReferenceInUse constructs a REFERENCE_IN_USE (FailedPrecondition) error.
func ReferenceInUse(i18nKey string) *Error {
	return newContractError("REFERENCE_IN_USE", connect.CodeFailedPrecondition, i18nKey, "err.integrity.reference_in_use", false)
}

// InvalidStateTransition constructs an INVALID_STATE_TRANSITION (FailedPrecondition) error.
func InvalidStateTransition(i18nKey string) *Error {
	return newContractError("INVALID_STATE_TRANSITION", connect.CodeFailedPrecondition, i18nKey, "err.workflow.invalid_transition", false)
}

// RateLimited constructs a retryable RATE_LIMITED (ResourceExhausted) error.
func RateLimited(i18nKey string) *Error {
	return newContractError("RATE_LIMITED", connect.CodeResourceExhausted, i18nKey, "err.resiliency.rate_limited", true)
}

// QuotaExceeded constructs a QUOTA_EXCEEDED (ResourceExhausted) error.
func QuotaExceeded(i18nKey string) *Error {
	return newContractError("QUOTA_EXCEEDED", connect.CodeResourceExhausted, i18nKey, "err.quota.exceeded", false)
}

// TenantSuspended constructs a PERMISSION_DENIED error for suspended tenants.
func TenantSuspended(i18nKey string) *Error {
	return newContractError("PERMISSION_DENIED", connect.CodePermissionDenied, i18nKey, "err.tenant.suspended", false)
}

// ServiceUnavailable constructs a retryable SERVICE_UNAVAILABLE (Unavailable) error.
func ServiceUnavailable(i18nKey string) *Error {
	return newContractError("SERVICE_UNAVAILABLE", connect.CodeUnavailable, i18nKey, "err.resiliency.unavailable", true)
}

// Internal constructs an INTERNAL_ERROR wrapping cause for server-side logging only.
func Internal(cause error) *Error {
	return &Error{
		Code:        "INTERNAL_ERROR",
		ConnectCode: connect.CodeInternal,
		I18nKey:     "err.system.internal",
		Retryable:   false,
		Cause:       cause,
	}
}

// ConstraintMapping maps a PostgreSQL constraint name to a client-safe field error
// without exposing internal schema, table, or index names.
type ConstraintMapping struct {
	Field   string
	Code    string
	I18nKey string
}

var (
	constraintMu       sync.RWMutex
	constraintRegistry = map[string]ConstraintMapping{
		// Core unique indexes
		"uq_users_email_active":                         {Field: "email", Code: "ALREADY_EXISTS", I18nKey: "err.user.email_exists"},
		"uq_tenants_slug_active":                        {Field: "slug", Code: "ALREADY_EXISTS", I18nKey: "err.tenant.slug_exists"},
		"uq_org_units_tenant_code_active":               {Field: "code", Code: "ALREADY_EXISTS", I18nKey: "err.org_unit.code_exists"},
		"uq_groups_tenant_code_active":                  {Field: "code", Code: "ALREADY_EXISTS", I18nKey: "err.group.code_exists"},
		"uq_tenant_memberships_active":                  {Field: "user_id", Code: "ALREADY_EXISTS", I18nKey: "err.membership.already_exists"},
		"uq_roles_tenant_code_active":                   {Field: "code", Code: "ALREADY_EXISTS", I18nKey: "err.role.code_exists"},
		"uq_cedar_policies_tenant_policy_active":        {Field: "policy_id", Code: "ALREADY_EXISTS", I18nKey: "err.cedar_policy.policy_id_exists"},
		"uq_service_accounts_tenant_name_active":        {Field: "name", Code: "ALREADY_EXISTS", I18nKey: "err.service_account.name_exists"},
		"uq_outbox_tenant_idempotency":                  {Field: "idempotency_key", Code: "ALREADY_EXISTS", I18nKey: "err.outbox.duplicate_idempotency_key"},
		"uq_files_tenant_object_key_active":             {Field: "object_key", Code: "ALREADY_EXISTS", I18nKey: "err.file.object_key_exists"},
		"uq_dynamic_configs_scope_key_active":           {Field: "config_key", Code: "ALREADY_EXISTS", I18nKey: "err.config.key_exists"},
		"uq_vault_secrets_tenant_key_active":            {Field: "secret_key", Code: "ALREADY_EXISTS", I18nKey: "err.vault.secret_key_exists"},
		"uq_workflow_definitions_scope_ver":             {Field: "workflow_key", Code: "ALREADY_EXISTS", I18nKey: "err.workflow.definition_exists"},
		"uq_workflow_instances_tenant_entity_active":    {Field: "entity_id", Code: "ALREADY_EXISTS", I18nKey: "err.workflow.instance_exists"},
		"uq_notification_templates_scope_active":        {Field: "template_key", Code: "ALREADY_EXISTS", I18nKey: "err.notify.template_exists"},
		"uq_tenant_quotas_tenant_metric_active":         {Field: "metric_key", Code: "ALREADY_EXISTS", I18nKey: "err.quota.already_exists"},
		"uq_tenant_usage_metrics_tenant_metric_period":  {Field: "metric_key", Code: "ALREADY_EXISTS", I18nKey: "err.quota.metric_exists"},
		"uq_webhook_endpoints_tenant_name_active":       {Field: "name", Code: "ALREADY_EXISTS", I18nKey: "err.webhook.endpoint_name_exists"},
		"uq_webhook_deliveries_tenant_endpoint_idem":    {Field: "idempotency_key", Code: "ALREADY_EXISTS", I18nKey: "err.webhook.duplicate_delivery"},
		"uq_custom_field_defs_tenant_entity_key_active": {Field: "field_key", Code: "ALREADY_EXISTS", I18nKey: "err.customfield.key_exists"},
		"uq_entity_attachments_active":                  {Field: "file_id", Code: "ALREADY_EXISTS", I18nKey: "err.collab.attachment_exists"},
		"uq_report_definitions_scope_key_active":      {Field: "report_key", Code: "ALREADY_EXISTS", I18nKey: "err.report.key_exists"},

		// Core foreign key constraints
		"fk_org_units_parent":                 {Field: "parent_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_tenant_memberships_org_unit":      {Field: "default_org_unit_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_groups_org_unit":                  {Field: "org_unit_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_group_members_group":              {Field: "group_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_group_members_membership":         {Field: "membership_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_api_keys_service_account":         {Field: "service_account_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_sequences_org_unit":               {Field: "org_unit_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_dynamic_configs_org_unit":         {Field: "org_unit_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_approval_policies_org_unit":       {Field: "org_unit_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_workflow_instances_org_unit":      {Field: "org_unit_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_approval_tasks_instance":          {Field: "instance_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_approval_tasks_policy":            {Field: "policy_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_approval_tasks_assignee":          {Field: "assignee_membership_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_approval_tasks_decided_by":        {Field: "decided_by_membership_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_notifications_recipient":          {Field: "recipient_membership_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_webhook_endpoints_signing_secret": {Field: "signing_secret_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_webhook_deliveries_endpoint":      {Field: "endpoint_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_bulk_jobs_source_file":            {Field: "source_file_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_bulk_jobs_result_file":            {Field: "result_file_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_entity_comments_parent":           {Field: "parent_comment_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_entity_comments_author":           {Field: "author_membership_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_entity_attachments_file":          {Field: "file_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_entity_attachments_uploader":      {Field: "uploaded_by_membership_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_entity_activities_actor":          {Field: "actor_membership_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_report_runs_definition":           {Field: "report_definition_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
		"fk_report_runs_output_file":          {Field: "output_file_id", Code: "REFERENCE_IN_USE", I18nKey: "err.integrity.reference_in_use"},
	}
)

// RegisterConstraint registers or overrides a PostgreSQL constraint mapping.
func RegisterConstraint(constraintName string, mapping ConstraintMapping) {
	if constraintName == "" {
		return
	}
	constraintMu.Lock()
	constraintRegistry[constraintName] = mapping
	constraintMu.Unlock()
}

func lookupConstraint(constraintName string) (ConstraintMapping, bool) {
	if constraintName == "" {
		return ConstraintMapping{}, false
	}
	constraintMu.RLock()
	m, ok := constraintRegistry[constraintName]
	constraintMu.RUnlock()
	return m, ok
}
