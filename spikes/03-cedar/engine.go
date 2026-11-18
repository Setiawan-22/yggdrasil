package cedarspike

import (
	"bytes"
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/cedar-policy/cedar-go"
)

var (
	// ErrPolicySetNotLoaded indicates Evaluate was called before a PolicySet was published.
	ErrPolicySetNotLoaded = errors.New("cedar policy set is not loaded")
	// ErrEmptyPolicyDocument indicates Reload received an empty policy document.
	ErrEmptyPolicyDocument = errors.New("cedar policy document is empty")
)

// Engine evaluates Cedar authorization requests against an atomically swapped PolicySet snapshot.
type Engine struct {
	policies atomic.Pointer[cedar.PolicySet]
}

// NewEngine parses policyDoc and publishes the initial PolicySet snapshot.
func NewEngine(policyDoc []byte) (*Engine, error) {
	e := &Engine{}
	if err := e.Reload(policyDoc); err != nil {
		return nil, err
	}
	return e, nil
}

// Reload parses and compiles policyDoc into a new PolicySet before swapping the active pointer.
// Any parse failure leaves the previously published PolicySet untouched.
func (e *Engine) Reload(policyDoc []byte) error {
	if len(bytes.TrimSpace(policyDoc)) == 0 {
		return fmt.Errorf("reload cedar policies: %w", ErrEmptyPolicyDocument)
	}

	// Build a fresh PolicySet off the read path; published PolicySets must remain immutable
	// because cedar-go PolicySet has no internal mutex.
	next, err := cedar.NewPolicySetFromBytes("yggdrasil.cedar", policyDoc)
	if err != nil {
		return fmt.Errorf("parse cedar policy set: %w", err)
	}

	e.policies.Store(next)
	return nil
}

// Evaluate runs Cedar authorization against the current PolicySet snapshot and read-only entities.
func (e *Engine) Evaluate(req cedar.Request, entities cedar.EntityGetter) (cedar.Decision, cedar.Diagnostic, error) {
	ps := e.policies.Load()
	if ps == nil {
		return cedar.Deny, cedar.Diagnostic{}, ErrPolicySetNotLoaded
	}

	decision, diag := cedar.Authorize(ps, entities, req)
	return decision, diag, nil
}

// PolicyCount returns the number of policies in the active PolicySet snapshot.
func (e *Engine) PolicyCount() int {
	ps := e.policies.Load()
	if ps == nil {
		return 0
	}

	count := 0
	for range ps.All() {
		count++
	}
	return count
}
