package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const defaultPolicyCacheTTL = 5 * time.Minute

// ApprovalStepSpec describes one approval stage in core.approval_policies.steps_json.
type ApprovalStepSpec struct {
	StepOrder            int32      `json:"step_order"`
	RequiredRole         string     `json:"required_role"`
	AssigneeMembershipID *uuid.UUID `json:"assignee_membership_id,omitempty"`
	Label                string     `json:"label,omitempty"`
}

// ValidateApprovalSteps ensures sequential step_order starting at 1 and non-empty roles.
func ValidateApprovalSteps(steps []ApprovalStepSpec) ([]ApprovalStepSpec, error) {
	if len(steps) == 0 {
		return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "steps",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}
	sorted := slices.Clone(steps)
	slices.SortFunc(sorted, func(a, b ApprovalStepSpec) int {
		return int(a.StepOrder) - int(b.StepOrder)
	})
	for i := range sorted {
		expectedOrder := int32(i + 1)
		if sorted[i].StepOrder != expectedOrder {
			return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "steps",
				Code:    "INVALID_STEP_ORDER",
				I18NKey: "err.workflow.invalid_step_order",
			})
		}
		sorted[i].RequiredRole = strings.TrimSpace(sorted[i].RequiredRole)
		if sorted[i].RequiredRole == "" {
			return nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "steps.required_role",
				Code:    "REQUIRED",
				I18NKey: "err.validation.required",
			})
		}
		if sorted[i].AssigneeMembershipID != nil && *sorted[i].AssigneeMembershipID == uuid.Nil {
			sorted[i].AssigneeMembershipID = nil
		}
	}
	return sorted, nil
}

// ParseApprovalSteps parses and validates steps_json from core.approval_policies.
func ParseApprovalSteps(raw []byte) ([]ApprovalStepSpec, error) {
	if len(raw) == 0 {
		return nil, errors.New("workflow: empty steps_json")
	}
	var steps []ApprovalStepSpec
	if err := json.Unmarshal(raw, &steps); err != nil {
		return nil, fmt.Errorf("workflow: parse steps_json: %w", err)
	}
	return ValidateApprovalSteps(steps)
}

// EvaluateCondition evaluates condition_json deterministically against payload without code eval.
// Supported forms:
//   - empty / {} -> always true
//   - {"all": [cond, ...]} -> logical AND
//   - {"any": [cond, ...]} -> logical OR
//   - {"field": "estimated_cost_minor", "op": "gte", "value": 100000} -> predicate (eq, neq, in, gt, gte, lt, lte, exists)
//   - {"priority": "URGENT", "channel": "web"} -> implicit AND equality map
func EvaluateCondition(conditionJSON []byte, payload map[string]any) (bool, error) {
	trimmed := strings.TrimSpace(string(conditionJSON))
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return true, nil
	}
	var root map[string]any
	if err := json.Unmarshal([]byte(trimmed), &root); err != nil {
		return false, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "condition_json",
			Code:    "INVALID_JSON",
			I18NKey: "err.validation.invalid_json",
		}).WithCause(err)
	}
	if len(root) == 0 {
		return true, nil
	}
	return evalConditionNode(root, payload)
}

func evalConditionNode(node map[string]any, payload map[string]any) (bool, error) {
	if len(node) == 0 {
		return true, nil
	}
	if rawAll, ok := node["all"]; ok {
		items, ok := rawAll.([]any)
		if !ok {
			return false, errors.New("workflow: condition 'all' must be an array")
		}
		for _, item := range items {
			sub, ok := item.(map[string]any)
			if !ok {
				return false, errors.New("workflow: condition item must be an object")
			}
			matched, err := evalConditionNode(sub, payload)
			if err != nil || !matched {
				return matched, err
			}
		}
		return true, nil
	}
	if rawAny, ok := node["any"]; ok {
		items, ok := rawAny.([]any)
		if !ok {
			return false, errors.New("workflow: condition 'any' must be an array")
		}
		for _, item := range items {
			sub, ok := item.(map[string]any)
			if !ok {
				return false, errors.New("workflow: condition item must be an object")
			}
			matched, err := evalConditionNode(sub, payload)
			if err != nil {
				return false, err
			}
			if matched {
				return true, nil
			}
		}
		return false, nil
	}
	if fieldRaw, hasField := node["field"]; hasField {
		field, _ := fieldRaw.(string)
		op, _ := node["op"].(string)
		if op == "" {
			op = "eq"
		}
		actual, present := lookupPayloadField(payload, field)
		return evalPredicate(strings.ToLower(strings.TrimSpace(op)), present, actual, node["value"])
	}

	// Shorthand equality object: {"priority": "URGENT", ...}
	for k, expected := range node {
		actual, present := lookupPayloadField(payload, k)
		if !present {
			return false, nil
		}
		if !valuesEqual(actual, expected) {
			return false, nil
		}
	}
	return true, nil
}

func lookupPayloadField(payload map[string]any, path string) (any, bool) {
	if len(payload) == 0 || path == "" {
		return nil, false
	}
	parts := strings.Split(path, ".")
	var cur any = payload
	for _, part := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		v, exists := m[part]
		if !exists {
			return nil, false
		}
		cur = v
	}
	return cur, true
}

func evalPredicate(op string, present bool, actual, expected any) (bool, error) {
	switch op {
	case "exists":
		want := true
		if b, ok := expected.(bool); ok {
			want = b
		}
		return present == want, nil
	case "eq":
		return present && valuesEqual(actual, expected), nil
	case "neq":
		return !present || !valuesEqual(actual, expected), nil
	case "in":
		if !present {
			return false, nil
		}
		arr, ok := expected.([]any)
		if !ok {
			return false, errors.New("workflow: 'in' condition value must be an array")
		}
		for _, item := range arr {
			if valuesEqual(actual, item) {
				return true, nil
			}
		}
		return false, nil
	case "gt", "gte", "lt", "lte":
		if !present {
			return false, nil
		}
		lhs, okL := toFloat64(actual)
		rhs, okR := toFloat64(expected)
		if !okL || !okR {
			return false, nil
		}
		switch op {
		case "gt":
			return lhs > rhs, nil
		case "gte":
			return lhs >= rhs, nil
		case "lt":
			return lhs < rhs, nil
		case "lte":
			return lhs <= rhs, nil
		}
	}
	return false, fmt.Errorf("workflow: unsupported condition operator %q", op)
}

func valuesEqual(a, b any) bool {
	if fa, okA := toFloat64(a); okA {
		if fb, okB := toFloat64(b); okB {
			return fa == fb
		}
	}
	if ba, okA := a.(bool); okA {
		if bb, okB := b.(bool); okB {
			return ba == bb
		}
	}
	return strings.EqualFold(fmt.Sprint(a), fmt.Sprint(b))
}

func toFloat64(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int32:
		return float64(x), true
	case int64:
		return float64(x), true
	case uint64:
		return float64(x), true
	case json.Number:
		f, err := x.Float64()
		return f, err == nil
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(x), 64)
		return f, err == nil
	default:
		return 0, false
	}
}

type cachedPolicyList struct {
	policies  []db.CoreApprovalPolicy
	expiresAt time.Time
}

// policyCache caches active tenant+workflow+transition policies in memory and
// invalidates automatically when kernel/ha broadcasts TopicApprovalPolicyInvalidate.
type policyCache struct {
	ttl   time.Duration
	nowFn func() time.Time

	mu      sync.RWMutex
	entries map[string]cachedPolicyList
}

func newPolicyCache(ttl time.Duration, nowFn func() time.Time, bus *ha.Bus) (*policyCache, func()) {
	if ttl <= 0 {
		ttl = defaultPolicyCacheTTL
	}
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	pc := &policyCache{
		ttl:     ttl,
		nowFn:   nowFn,
		entries: make(map[string]cachedPolicyList),
	}
	var unsub func()
	if bus != nil {
		unsub = bus.Subscribe(ha.TopicApprovalPolicyInvalidate, func(_ context.Context, msg ha.Message) {
			if msg.TenantID == "" {
				pc.InvalidateAll()
				return
			}
			pc.InvalidateTenant(msg.TenantID)
		})
	}
	return pc, unsub
}

func policyCacheKey(tenantID uuid.UUID, orgUnitID uuid.NullUUID, workflowKey, transitionKey string) string {
	ou := "_"
	if orgUnitID.Valid {
		ou = orgUnitID.UUID.String()
	}
	return tenantID.String() + "|" + ou + "|" + workflowKey + "|" + transitionKey
}

func (c *policyCache) InvalidateTenant(tenantID string) {
	if c == nil {
		return
	}
	prefix := tenantID + "|"
	c.mu.Lock()
	for k := range c.entries {
		if strings.HasPrefix(k, prefix) {
			delete(c.entries, k)
		}
	}
	c.mu.Unlock()
}

func (c *policyCache) InvalidateAll() {
	if c == nil {
		return
	}
	c.mu.Lock()
	clear(c.entries)
	c.mu.Unlock()
}

func (c *policyCache) loadMatching(
	ctx context.Context,
	tx pgx.Tx,
	tenantID uuid.UUID,
	orgUnitID uuid.NullUUID,
	workflowKey string,
	transitionKey string,
) ([]db.CoreApprovalPolicy, error) {
	key := policyCacheKey(tenantID, orgUnitID, workflowKey, transitionKey)
	now := c.nowFn()

	c.mu.RLock()
	cached, ok := c.entries[key]
	c.mu.RUnlock()
	if ok && !now.After(cached.expiresAt) {
		return slices.Clone(cached.policies), nil
	}

	rows, err := db.New(tx).ListMatchingApprovalPolicies(ctx, db.ListMatchingApprovalPoliciesParams{
		WorkflowKey:   workflowKey,
		TransitionKey: transitionKey,
		OrgUnitID:     orgUnitID,
	})
	if err != nil {
		return nil, err
	}

	c.mu.Lock()
	c.entries[key] = cachedPolicyList{
		policies:  slices.Clone(rows),
		expiresAt: c.nowFn().Add(c.ttl),
	}
	c.mu.Unlock()

	return rows, nil
}
