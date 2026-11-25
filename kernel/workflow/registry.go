// Package workflow implements Yggdrasil Engine's Hybrid Code-First state machine
// engine (#7) with versioned Go definitions seeded to core.workflow_definitions,
// live-overridable multi-level DB approval policies (core.approval_policies),
// single-transaction entity+outbox+River+SSE commits, and read-only graph inspection.
package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync"

	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// StateDef declares a workflow node in code.
type StateDef struct {
	Key        string `json:"key"`
	Label      string `json:"label"`
	I18NKey    string `json:"i18n_key,omitempty"`
	IsInitial  bool   `json:"is_initial,omitempty"`
	IsTerminal bool   `json:"is_terminal,omitempty"`
	Category   string `json:"category,omitempty"`
}

// HookEvent passes committed-to-be transaction context and entity identifiers
// into declarative transition/approval callbacks executed inside the workflow DB tx.
type HookEvent struct {
	Instance      db.CoreWorkflowInstance
	WorkflowKey   string
	EntityType    string
	EntityID      uuid.UUID
	TransitionKey string
	FromState     string
	ToState       string
	Status        string
	Decision      string
	Comment       string
	Payload       map[string]any
}

// TransitionHookFunc executes application-specific entity mutations inside the SAME
// PostgreSQL transaction as core.workflow_instances, core.approval_tasks, outbox_events,
// and river_jobs. Returning an error rolls back the entire unit of work atomically.
type TransitionHookFunc func(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, ev HookEvent) error

// TransitionGuardFunc validates domain preconditions before a transition executes.
type TransitionGuardFunc func(ctx context.Context, tc txmanager.TxContext, instance db.CoreWorkflowInstance, payload map[string]any) error

// TransitionDef declares an allowed edge between two states in a Definition.
type TransitionDef struct {
	Key                    string              `json:"key"`
	Label                  string              `json:"label"`
	I18NKey                string              `json:"i18n_key,omitempty"`
	FromState              string              `json:"from_state"`
	ToState                string              `json:"to_state"`
	ApprovalState          string              `json:"approval_state,omitempty"`
	RejectState            string              `json:"reject_state,omitempty"`
	RequiredPermission     string              `json:"required_permission,omitempty"`
	AllowedRoles           []string            `json:"allowed_roles,omitempty"`
	Guard                  TransitionGuardFunc `json:"-"`
	OnEnterPendingApproval TransitionHookFunc  `json:"-"`
	OnTransition           TransitionHookFunc  `json:"-"`
	OnReject               TransitionHookFunc  `json:"-"`
}

// Definition declares a complete versioned code-first workflow state machine.
type Definition struct {
	WorkflowKey string          `json:"workflow_key"`
	EntityType  string          `json:"entity_type"`
	DefVersion  int32           `json:"def_version"`
	States      []StateDef      `json:"states"`
	Transitions []TransitionDef `json:"transitions"`
}

// InitialState returns the key of the unique initial state.
func (d Definition) InitialState() string {
	for _, s := range d.States {
		if s.IsInitial {
			return s.Key
		}
	}
	return ""
}

// FindState looks up a state by key.
func (d Definition) FindState(key string) (StateDef, bool) {
	for _, s := range d.States {
		if s.Key == key {
			return s, true
		}
	}
	return StateDef{}, false
}

// FindTransition looks up a transition by key.
func (d Definition) FindTransition(key string) (TransitionDef, bool) {
	for _, tr := range d.Transitions {
		if tr.Key == key {
			return tr, true
		}
	}
	return TransitionDef{}, false
}

type graphDocument struct {
	WorkflowKey string          `json:"workflow_key"`
	EntityType  string          `json:"entity_type"`
	DefVersion  int32           `json:"def_version"`
	States      []StateDef      `json:"states"`
	Transitions []TransitionDef `json:"transitions"`
}

// GraphJSONAndChecksum returns the deterministic JSON representation (for core.workflow_definitions.graph_json)
// and its lowercase SHA-256 hex digest.
func GraphJSONAndChecksum(def Definition) ([]byte, string, error) {
	doc := graphDocument{
		WorkflowKey: def.WorkflowKey,
		EntityType:  def.EntityType,
		DefVersion:  def.DefVersion,
		States:      def.States,
		Transitions: def.Transitions,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return nil, "", fmt.Errorf("workflow: marshal definition graph: %w", err)
	}
	sum := sha256.Sum256(raw)
	return raw, hex.EncodeToString(sum[:]), nil
}

// Registry stores validated code-first Workflow definitions and idempotently
// seeds them into core.workflow_definitions at application startup.
type Registry struct {
	mu   sync.RWMutex
	defs map[string]map[int32]Definition
}

// NewRegistry creates an empty workflow definition Registry.
func NewRegistry() *Registry {
	return &Registry{
		defs: make(map[string]map[int32]Definition),
	}
}

// Register validates and registers def into the in-memory code registry.
func (r *Registry) Register(def Definition) error {
	if r == nil {
		return errors.New("workflow: registry is nil")
	}
	def.WorkflowKey = strings.TrimSpace(def.WorkflowKey)
	def.EntityType = strings.TrimSpace(def.EntityType)
	if def.WorkflowKey == "" {
		return errors.New("workflow: workflow_key is required")
	}
	if def.EntityType == "" {
		return errors.New("workflow: entity_type is required")
	}
	if def.DefVersion < 1 {
		return fmt.Errorf("workflow: %s def_version must be >= 1", def.WorkflowKey)
	}
	if len(def.States) == 0 {
		return fmt.Errorf("workflow: %s must define at least one state", def.WorkflowKey)
	}

	stateSet := make(map[string]StateDef, len(def.States))
	initialCount := 0
	for i := range def.States {
		s := def.States[i]
		s.Key = strings.TrimSpace(s.Key)
		if s.Key == "" {
			return fmt.Errorf("workflow: %s state[%d] key is empty", def.WorkflowKey, i)
		}
		if _, dup := stateSet[s.Key]; dup {
			return fmt.Errorf("workflow: %s duplicate state %q", def.WorkflowKey, s.Key)
		}
		if strings.TrimSpace(s.Label) == "" {
			s.Label = s.Key
		}
		if s.IsInitial {
			initialCount++
		}
		def.States[i] = s
		stateSet[s.Key] = s
	}
	if initialCount != 1 {
		return fmt.Errorf("workflow: %s must have exactly 1 initial state (got %d)", def.WorkflowKey, initialCount)
	}

	trSet := make(map[string]struct{}, len(def.Transitions))
	for i := range def.Transitions {
		tr := def.Transitions[i]
		tr.Key = strings.TrimSpace(tr.Key)
		tr.FromState = strings.TrimSpace(tr.FromState)
		tr.ToState = strings.TrimSpace(tr.ToState)
		tr.ApprovalState = strings.TrimSpace(tr.ApprovalState)
		tr.RejectState = strings.TrimSpace(tr.RejectState)

		if tr.Key == "" {
			return fmt.Errorf("workflow: %s transition[%d] key is empty", def.WorkflowKey, i)
		}
		if _, dup := trSet[tr.Key]; dup {
			return fmt.Errorf("workflow: %s duplicate transition %q", def.WorkflowKey, tr.Key)
		}
		if _, ok := stateSet[tr.FromState]; !ok {
			return fmt.Errorf("workflow: %s transition %q references unknown from_state %q", def.WorkflowKey, tr.Key, tr.FromState)
		}
		if _, ok := stateSet[tr.ToState]; !ok {
			return fmt.Errorf("workflow: %s transition %q references unknown to_state %q", def.WorkflowKey, tr.Key, tr.ToState)
		}
		if tr.ApprovalState != "" {
			if _, ok := stateSet[tr.ApprovalState]; !ok {
				return fmt.Errorf("workflow: %s transition %q references unknown approval_state %q", def.WorkflowKey, tr.Key, tr.ApprovalState)
			}
		}
		if tr.RejectState != "" {
			if _, ok := stateSet[tr.RejectState]; !ok {
				return fmt.Errorf("workflow: %s transition %q references unknown reject_state %q", def.WorkflowKey, tr.Key, tr.RejectState)
			}
		}
		if strings.TrimSpace(tr.Label) == "" {
			tr.Label = tr.Key
		}
		tr.AllowedRoles = slices.Clone(tr.AllowedRoles)
		def.Transitions[i] = tr
		trSet[tr.Key] = struct{}{}
	}

	r.mu.Lock()
	defer r.mu.Unlock()
	byVer := r.defs[def.WorkflowKey]
	if byVer == nil {
		byVer = make(map[int32]Definition)
		r.defs[def.WorkflowKey] = byVer
	}
	if _, exists := byVer[def.DefVersion]; exists {
		return fmt.Errorf("workflow: definition %s v%d already registered", def.WorkflowKey, def.DefVersion)
	}
	defCopy := def
	defCopy.States = slices.Clone(def.States)
	defCopy.Transitions = slices.Clone(def.Transitions)
	byVer[def.DefVersion] = defCopy
	return nil
}

// Get retrieves a registered definition for workflowKey. If defVersion <= 0, the highest
// registered version is returned.
func (r *Registry) Get(workflowKey string, defVersion int32) (Definition, bool) {
	if r == nil {
		return Definition{}, false
	}
	normKey := strings.TrimSpace(workflowKey)

	r.mu.RLock()
	defer r.mu.RUnlock()

	byVer := r.defs[normKey]
	if len(byVer) == 0 {
		return Definition{}, false
	}
	if defVersion > 0 {
		d, ok := byVer[defVersion]
		return cloneDefinition(d), ok
	}
	var maxVer int32
	for v := range byVer {
		if v > maxVer {
			maxVer = v
		}
	}
	return cloneDefinition(byVer[maxVer]), maxVer > 0
}

// List returns all registered definitions deterministically ordered by workflow_key and version.
func (r *Registry) List() []Definition {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	keys := slices.Sorted(maps.Keys(r.defs))
	var out []Definition
	for _, k := range keys {
		vers := make([]int32, 0, len(r.defs[k]))
		for v := range r.defs[k] {
			vers = append(vers, v)
		}
		sort.Slice(vers, func(i, j int) bool { return vers[i] < vers[j] })
		for _, v := range vers {
			out = append(out, cloneDefinition(r.defs[k][v]))
		}
	}
	r.mu.RUnlock()
	return out
}

func cloneDefinition(d Definition) Definition {
	d.States = slices.Clone(d.States)
	d.Transitions = slices.Clone(d.Transitions)
	for i := range d.Transitions {
		d.Transitions[i].AllowedRoles = slices.Clone(d.Transitions[i].AllowedRoles)
	}
	return d
}

// SyncDefinitions idempotently upserts all registered code-first workflow definitions into
// core.workflow_definitions (global scope tenant_id = NULL) via WithinSystemTx.
func (r *Registry) SyncDefinitions(ctx context.Context, txm *txmanager.TxManager, traceID string) error {
	if r == nil {
		return errors.New("workflow: registry is nil")
	}
	if txm == nil {
		return errors.New("workflow: txmanager is required")
	}
	if ctx == nil {
		ctx = context.Background()
	}

	defs := r.List()
	if len(defs) == 0 {
		return nil
	}
	safeTrace := obs.ResolveTraceID(traceID, "")

	return txm.WithinSystemTx(ctx, safeTrace, uuid.Nil, func(tx pgx.Tx) error {
		q := db.New(tx)
		for _, def := range defs {
			rawGraph, checksum, err := GraphJSONAndChecksum(def)
			if err != nil {
				return err
			}

			existing, lookupErr := q.GetActiveWorkflowDefinition(ctx, db.GetActiveWorkflowDefinitionParams{
				WorkflowKey: def.WorkflowKey,
				DefVersion:  def.DefVersion,
			})
			if lookupErr == nil && !existing.TenantID.Valid && existing.Checksum == checksum && existing.IsActive {
				continue
			}
			if lookupErr != nil && !errors.Is(lookupErr, pgx.ErrNoRows) {
				return fmt.Errorf("workflow: lookup definition %s v%d: %w", def.WorkflowKey, def.DefVersion, lookupErr)
			}

			id, idErr := uuid.NewV7()
			if idErr != nil {
				return idErr
			}
			if _, err := q.UpsertWorkflowDefinition(ctx, db.UpsertWorkflowDefinitionParams{
				ID:          id,
				TenantID:    uuid.NullUUID{},
				WorkflowKey: def.WorkflowKey,
				EntityType:  def.EntityType,
				DefVersion:  def.DefVersion,
				GraphJson:   rawGraph,
				Checksum:    checksum,
				IsActive:    true,
			}); err != nil {
				return fmt.Errorf("workflow: sync definition %s v%d: %w", def.WorkflowKey, def.DefVersion, err)
			}
		}
		return nil
	})
}
