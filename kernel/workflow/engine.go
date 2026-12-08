package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/ha"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/jobs"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/outbox"
	"github.com/Setiawan-22/yggdrasil/kernel/realtime"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/riverqueue/river"
)

const (
	// DefaultQueue is the River queue name for asynchronous workflow side-effect jobs.
	DefaultQueue = "workflow"

	defaultApprovalState = "pending_approval"
)

// WorkflowEventJobArgs is enqueued transactionally via River whenever a workflow
// instance transitions or changes approval status.
type WorkflowEventJobArgs struct {
	TenantID      uuid.UUID `json:"tenant_id"`
	InstanceID    uuid.UUID `json:"instance_id"`
	WorkflowKey   string    `json:"workflow_key"`
	EntityType    string    `json:"entity_type"`
	EntityID      uuid.UUID `json:"entity_id"`
	TransitionKey string    `json:"transition_key"`
	FromState     string    `json:"from_state"`
	ToState       string    `json:"to_state"`
	Status        string    `json:"status"`
	EventName     string    `json:"event_name"`
	TraceID       string    `json:"trace_id,omitempty"`
}

// Kind identifies this job in River's worker registry.
func (WorkflowEventJobArgs) Kind() string {
	return "ygg.workflow.event"
}

// InsertOpts configures default River queueing for workflow events.
func (WorkflowEventJobArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{
		Queue:       DefaultQueue,
		MaxAttempts: 5,
	}
}

// WorkflowJobHandler handles committed WorkflowEventJobArgs asynchronously via River.
type WorkflowJobHandler func(ctx context.Context, args WorkflowEventJobArgs) error

type workflowJobWorker struct {
	river.WorkerDefaults[WorkflowEventJobArgs]
	engine *Engine
}

func (w *workflowJobWorker) Work(ctx context.Context, job *river.Job[WorkflowEventJobArgs]) error {
	if w == nil || w.engine == nil || w.engine.jobHandler == nil {
		return nil
	}
	return w.engine.jobHandler(ctx, job.Args)
}

// TransitionRequest executes a named state transition on an entity.
type TransitionRequest struct {
	WorkflowKey     string
	DefVersion      int32
	EntityType      string
	EntityID        uuid.UUID
	OrgUnitID       uuid.NullUUID
	TransitionKey   string
	Payload         map[string]any
	ExpectedVersion int64
	OnMutation      TransitionHookFunc
}

// TransitionResult summarizes the committed or staged workflow transition.
type TransitionResult struct {
	Instance         db.CoreWorkflowInstance
	Tasks            []db.CoreApprovalTask
	ApprovalRequired bool
}

// DecideRequest submits an approve/reject decision against a pending approval task.
type DecideRequest struct {
	TaskID          uuid.UUID
	Approve         bool
	Comment         string
	ExpectedVersion int64
	Caller          iam.Principal
}

// DecideResult returns the updated instance, decided task, and full instance task list.
type DecideResult struct {
	Instance db.CoreWorkflowInstance
	Task     db.CoreApprovalTask
	AllTasks []db.CoreApprovalTask
}

// UpsertPolicyRequest creates or updates a live tenant/org_unit approval policy in DB.
type UpsertPolicyRequest struct {
	ID              uuid.UUID
	OrgUnitID       uuid.NullUUID
	WorkflowKey     string
	TransitionKey   string
	Name            string
	ConditionJSON   []byte
	Steps           []ApprovalStepSpec
	IsActive        bool
	ExpectedVersion int64
}

// EngineConfig configures the hybrid code-first workflow Engine.
type EngineConfig struct {
	TxManager         *txmanager.TxManager
	Registry          *Registry
	Jobs              *jobs.Service
	JobHandler        WorkflowJobHandler
	Hub               *realtime.Hub
	Bus               *ha.Bus
	PermissionChecker func(ctx context.Context, p iam.Principal, permission string, req TransitionRequest) error
	QueueName         string
	PolicyCacheTTL    time.Duration
	Now               func() time.Time
	Logger            *slog.Logger
}

// Engine orchestrates state transitions, live approval policy evaluation, multi-step
// approval progression, and single-transaction entity + outbox + River + SSE commits.
type Engine struct {
	txm         *txmanager.TxManager
	registry    *Registry
	jobs        *jobs.Service
	jobHandler  WorkflowJobHandler
	hub         *realtime.Hub
	bus         *ha.Bus
	permChecker func(ctx context.Context, p iam.Principal, permission string, req TransitionRequest) error
	queueName   string
	policies    *policyCache
	unsubPolicy func()
	logger      *slog.Logger
}

// NewEngine validates cfg, constructs a workflow Engine, subscribes to HA approval policy
// invalidation broadcasts, and registers the River workflow worker when cfg.Jobs is provided.
func NewEngine(cfg EngineConfig) (*Engine, error) {
	if cfg.TxManager == nil {
		return nil, errors.New("workflow: txmanager is required")
	}
	if cfg.Registry == nil {
		return nil, errors.New("workflow: registry is required")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	queueName := strings.TrimSpace(cfg.QueueName)
	if queueName == "" {
		queueName = DefaultQueue
	}

	pc, unsub := newPolicyCache(cfg.PolicyCacheTTL, cfg.Now, cfg.Bus)
	eng := &Engine{
		txm:         cfg.TxManager,
		registry:    cfg.Registry,
		jobs:        cfg.Jobs,
		jobHandler:  cfg.JobHandler,
		hub:         cfg.Hub,
		bus:         cfg.Bus,
		permChecker: cfg.PermissionChecker,
		queueName:   queueName,
		policies:    pc,
		unsubPolicy: unsub,
		logger:      logger,
	}

	if cfg.Jobs != nil {
		if err := jobs.RegisterWorker(cfg.Jobs, &workflowJobWorker{engine: eng}); err != nil {
			if unsub != nil {
				unsub()
			}
			return nil, fmt.Errorf("workflow: register river worker: %w", err)
		}
	}
	return eng, nil
}

// Close releases HA broadcast subscriptions held by the engine.
func (e *Engine) Close() {
	if e != nil && e.unsubPolicy != nil {
		e.unsubPolicy()
		e.unsubPolicy = nil
	}
}

// SyncDefinitions seeds all code-first registered workflow definitions into core.workflow_definitions.
func (e *Engine) SyncDefinitions(ctx context.Context, traceID string) error {
	if e == nil {
		return errors.New("workflow: engine is nil")
	}
	return e.registry.SyncDefinitions(ctx, e.txm, traceID)
}

// Transition executes req in one atomic TxManager transaction.
func (e *Engine) Transition(ctx context.Context, tc txmanager.TxContext, req TransitionRequest) (TransitionResult, error) {
	if e == nil || e.txm == nil {
		return TransitionResult{}, errors.New("workflow: engine is not initialized")
	}
	if ctx == nil {
		return TransitionResult{}, errors.New("workflow: nil context")
	}
	var out TransitionResult
	err := e.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var tErr error
		out, tErr = e.TransitionInTx(ctx, tx, tc, req)
		return tErr
	})
	return out, err
}

// TransitionInTx executes a state transition, optional multi-level approval creation,
// entity mutation callback, outbox event publish, River job enqueue, and SSE PublishTx
// within the caller's active PostgreSQL transaction tx.
func (e *Engine) TransitionInTx(
	ctx context.Context,
	tx pgx.Tx,
	tc txmanager.TxContext,
	req TransitionRequest,
) (TransitionResult, error) {
	if e == nil {
		return TransitionResult{}, errors.New("workflow: engine is not initialized")
	}
	if tx == nil {
		return TransitionResult{}, errors.New("workflow: tx is required")
	}
	if tc.TenantID == uuid.Nil {
		return TransitionResult{}, errcontract.PermissionDenied("err.iam.tenant_required")
	}

	def, tr, err := e.resolveDefAndTransition(req.WorkflowKey, req.DefVersion, req.TransitionKey)
	if err != nil {
		return TransitionResult{}, err
	}
	if req.EntityType != "" && req.EntityType != def.EntityType {
		return TransitionResult{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "entity_type",
			Code:    "MISMATCH",
			I18NKey: "err.workflow.entity_type_mismatch",
		})
	}
	if req.EntityID == uuid.Nil {
		return TransitionResult{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "entity_id",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	// Verify caller authorization if Principal is attached in ctx or AllowedRoles configured on transition.
	p := iam.PrincipalFromContext(ctx)
	if p.Authenticated {
		if len(tr.AllowedRoles) > 0 && p.PrincipalType != txmanager.PrincipalSystem {
			if !hasAnyRole(p.Roles, tr.AllowedRoles) {
				return TransitionResult{}, errcontract.PermissionDenied("err.iam.permission_denied")
			}
		}
		if tr.RequiredPermission != "" && e.permChecker != nil {
			if permErr := e.permChecker(ctx, p, tr.RequiredPermission, req); permErr != nil {
				return TransitionResult{}, permErr
			}
		}
	}

	q := db.New(tx)
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	traceID := obs.ResolveTraceID(tc.TraceID, "")

	inst, getErr := q.GetWorkflowInstanceByEntityForUpdate(ctx, db.GetWorkflowInstanceByEntityForUpdateParams{
		EntityType: def.EntityType,
		EntityID:   req.EntityID,
	})
	if getErr != nil {
		if !errors.Is(getErr, pgx.ErrNoRows) {
			return TransitionResult{}, fmt.Errorf("workflow: load instance: %w", getErr)
		}
		if tr.FromState != def.InitialState() {
			return TransitionResult{}, errcontract.InvalidStateTransition("err.workflow.invalid_transition")
		}
		instID, idErr := uuid.NewV7()
		if idErr != nil {
			return TransitionResult{}, idErr
		}
		inst, err = q.CreateWorkflowInstance(ctx, db.CreateWorkflowInstanceParams{
			ID:               instID,
			TenantID:         tc.TenantID,
			OrgUnitID:        req.OrgUnitID,
			WorkflowKey:      def.WorkflowKey,
			DefVersion:       def.DefVersion,
			EntityType:       def.EntityType,
			EntityID:         req.EntityID,
			CurrentState:     def.InitialState(),
			Status:           "active",
			CurrentStepOrder: 0,
			CreatedBy:        actor,
			UpdatedBy:        actor,
		})
		if err != nil {
			return TransitionResult{}, fmt.Errorf("workflow: initialize instance: %w", err)
		}
	} else {
		if req.ExpectedVersion > 0 && inst.Version != req.ExpectedVersion {
			return TransitionResult{}, errcontract.VersionConflict("err.concurrency.version_conflict")
		}
		if inst.Status != "active" || inst.CurrentState != tr.FromState {
			return TransitionResult{}, errcontract.InvalidStateTransition("err.workflow.invalid_transition")
		}
		if req.OrgUnitID.Valid && !inst.OrgUnitID.Valid {
			inst.OrgUnitID = req.OrgUnitID
		}
	}

	if tr.Guard != nil {
		if gErr := tr.Guard(ctx, tc, inst, req.Payload); gErr != nil {
			return TransitionResult{}, gErr
		}
	}

	winningPolicy, steps, needsApproval, err := e.matchApprovalPolicy(ctx, tx, tc.TenantID, inst.OrgUnitID, def.WorkflowKey, tr.Key, req.Payload)
	if err != nil {
		return TransitionResult{}, err
	}

	fromState := inst.CurrentState
	if needsApproval {
		approvalState := tr.ApprovalState
		if approvalState == "" {
			if _, ok := def.FindState(defaultApprovalState); ok {
				approvalState = defaultApprovalState
			} else {
				approvalState = tr.FromState
			}
		}
		updatedInst, uErr := q.UpdateWorkflowInstanceState(ctx, db.UpdateWorkflowInstanceStateParams{
			ID:               inst.ID,
			Version:          inst.Version,
			CurrentState:     approvalState,
			Status:           "pending_approval",
			CurrentStepOrder: 1,
			UpdatedBy:        actor,
		})
		if uErr != nil {
			if errors.Is(uErr, pgx.ErrNoRows) {
				return TransitionResult{}, errcontract.VersionConflict("err.concurrency.version_conflict")
			}
			return TransitionResult{}, fmt.Errorf("workflow: update instance pending_approval: %w", uErr)
		}

		createdTasks := make([]db.CoreApprovalTask, 0, len(steps))
		for _, step := range steps {
			taskID, idErr := uuid.NewV7()
			if idErr != nil {
				return TransitionResult{}, idErr
			}
			var assignee uuid.NullUUID
			if step.AssigneeMembershipID != nil && *step.AssigneeMembershipID != uuid.Nil {
				assignee = uuid.NullUUID{UUID: *step.AssigneeMembershipID, Valid: true}
			}
			taskRow, cErr := q.CreateApprovalTask(ctx, db.CreateApprovalTaskParams{
				ID:                   taskID,
				TenantID:             tc.TenantID,
				InstanceID:           updatedInst.ID,
				PolicyID:             winningPolicy.ID,
				StepOrder:            step.StepOrder,
				RequiredRole:         step.RequiredRole,
				AssigneeMembershipID: assignee,
			})
			if cErr != nil {
				return TransitionResult{}, fmt.Errorf("workflow: create approval task step %d: %w", step.StepOrder, cErr)
			}
			createdTasks = append(createdTasks, taskRow)
		}

		hookEv := HookEvent{
			Instance:      updatedInst,
			WorkflowKey:   def.WorkflowKey,
			EntityType:    def.EntityType,
			EntityID:      req.EntityID,
			TransitionKey: tr.Key,
			FromState:     fromState,
			ToState:       approvalState,
			Status:        updatedInst.Status,
			Decision:      "pending",
			Payload:       req.Payload,
		}
		if err := runHooks(ctx, tx, tc, hookEv, req.OnMutation, tr.OnEnterPendingApproval); err != nil {
			return TransitionResult{}, err
		}
		if err := e.emitSideEffectsTx(ctx, tx, tc, updatedInst, tr.Key, fromState, approvalState, "workflow.approval.requested", traceID); err != nil {
			return TransitionResult{}, err
		}
		return TransitionResult{
			Instance:         updatedInst,
			Tasks:            createdTasks,
			ApprovalRequired: true,
		}, nil
	}

	targetStatus := "active"
	if targetStateDef, ok := def.FindState(tr.ToState); ok && targetStateDef.IsTerminal {
		targetStatus = "completed"
	}

	updatedInst, uErr := q.UpdateWorkflowInstanceState(ctx, db.UpdateWorkflowInstanceStateParams{
		ID:               inst.ID,
		Version:          inst.Version,
		CurrentState:     tr.ToState,
		Status:           targetStatus,
		CurrentStepOrder: 0,
		UpdatedBy:        actor,
	})
	if uErr != nil {
		if errors.Is(uErr, pgx.ErrNoRows) {
			return TransitionResult{}, errcontract.VersionConflict("err.concurrency.version_conflict")
		}
		return TransitionResult{}, fmt.Errorf("workflow: update instance state: %w", uErr)
	}

	hookEv := HookEvent{
		Instance:      updatedInst,
		WorkflowKey:   def.WorkflowKey,
		EntityType:    def.EntityType,
		EntityID:      req.EntityID,
		TransitionKey: tr.Key,
		FromState:     fromState,
		ToState:       tr.ToState,
		Status:        updatedInst.Status,
		Payload:       req.Payload,
	}
	if err := runHooks(ctx, tx, tc, hookEv, req.OnMutation, tr.OnTransition); err != nil {
		return TransitionResult{}, err
	}
	if err := e.emitSideEffectsTx(ctx, tx, tc, updatedInst, tr.Key, fromState, tr.ToState, "workflow.transitioned", traceID); err != nil {
		return TransitionResult{}, err
	}
	return TransitionResult{
		Instance:         updatedInst,
		ApprovalRequired: false,
	}, nil
}

// DecideApproval records an approve/reject decision inside one atomic TxManager transaction.
func (e *Engine) DecideApproval(ctx context.Context, tc txmanager.TxContext, req DecideRequest) (DecideResult, error) {
	if e == nil || e.txm == nil {
		return DecideResult{}, errors.New("workflow: engine is not initialized")
	}
	if ctx == nil {
		return DecideResult{}, errors.New("workflow: nil context")
	}
	var out DecideResult
	err := e.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var dErr error
		out, dErr = e.DecideApprovalInTx(ctx, tx, tc, req)
		return dErr
	})
	return out, err
}

// DecideApprovalInTx enforces server-side approver authorization (non-bypassable),
// prevents out-of-order approvals, advances Level 1 -> Level 2 or finalizes transition,
// and executes entity hooks + outbox + River + SSE inside tx.
func (e *Engine) DecideApprovalInTx(
	ctx context.Context,
	tx pgx.Tx,
	tc txmanager.TxContext,
	req DecideRequest,
) (DecideResult, error) {
	if e == nil {
		return DecideResult{}, errors.New("workflow: engine is not initialized")
	}
	if tx == nil {
		return DecideResult{}, errors.New("workflow: tx is required")
	}
	if req.TaskID == uuid.Nil {
		return DecideResult{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "task_id",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	caller := req.Caller
	if !caller.Authenticated {
		caller = iam.PrincipalFromContext(ctx)
	}
	if !caller.Authenticated {
		return DecideResult{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}

	q := db.New(tx)
	task, err := q.GetApprovalTaskByIDForUpdate(ctx, req.TaskID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DecideResult{}, errcontract.NotFound("err.workflow.task_not_found")
		}
		return DecideResult{}, fmt.Errorf("workflow: load approval task: %w", err)
	}
	if req.ExpectedVersion > 0 && task.Version != req.ExpectedVersion {
		return DecideResult{}, errcontract.VersionConflict("err.concurrency.version_conflict")
	}
	if task.Decision != "pending" {
		return DecideResult{}, errcontract.InvalidStateTransition("err.workflow.task_already_decided")
	}

	inst, err := q.GetWorkflowInstanceByIDForUpdate(ctx, task.InstanceID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DecideResult{}, errcontract.NotFound("err.workflow.instance_not_found")
		}
		return DecideResult{}, fmt.Errorf("workflow: load workflow instance: %w", err)
	}
	if inst.Status != "pending_approval" || task.StepOrder != inst.CurrentStepOrder {
		return DecideResult{}, errcontract.InvalidStateTransition("err.workflow.step_not_active")
	}

	if err := authorizeApprover(caller, inst, task); err != nil {
		return DecideResult{}, err
	}

	policy, err := q.GetApprovalPolicyByID(ctx, task.PolicyID)
	if err != nil {
		return DecideResult{}, fmt.Errorf("workflow: load policy %s: %w", task.PolicyID, err)
	}

	def, tr, err := e.resolveDefAndTransition(inst.WorkflowKey, inst.DefVersion, policy.TransitionKey)
	if err != nil {
		return DecideResult{}, err
	}

	decidedBy := uuid.NullUUID{UUID: caller.MembershipID, Valid: caller.MembershipID != uuid.Nil}
	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	traceID := obs.ResolveTraceID(tc.TraceID, "")
	comment := strings.TrimSpace(req.Comment)
	commentNull := pgtype.Text{String: comment, Valid: comment != ""}

	decisionVal := "rejected"
	if req.Approve {
		decisionVal = "approved"
	}
	decidedTask, err := q.UpdateApprovalTaskDecision(ctx, db.UpdateApprovalTaskDecisionParams{
		ID:                    task.ID,
		Version:               task.Version,
		Decision:              decisionVal,
		DecidedByMembershipID: decidedBy,
		Comment:               commentNull,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DecideResult{}, errcontract.VersionConflict("err.concurrency.version_conflict")
		}
		return DecideResult{}, fmt.Errorf("workflow: update task decision: %w", err)
	}

	fromState := inst.CurrentState
	var updatedInst db.CoreWorkflowInstance
	var allTasks []db.CoreApprovalTask

	if !req.Approve {
		if _, err := q.SkipRemainingApprovalTasks(ctx, db.SkipRemainingApprovalTasksParams{
			InstanceID:            inst.ID,
			StepOrder:             task.StepOrder,
			DecidedByMembershipID: decidedBy,
			Comment:               commentNull,
		}); err != nil {
			return DecideResult{}, fmt.Errorf("workflow: skip remaining tasks: %w", err)
		}

		rejectTarget := tr.RejectState
		if rejectTarget == "" {
			rejectTarget = tr.FromState
		}
		updatedInst, err = q.UpdateWorkflowInstanceState(ctx, db.UpdateWorkflowInstanceStateParams{
			ID:               inst.ID,
			Version:          inst.Version,
			CurrentState:     rejectTarget,
			Status:           "active",
			CurrentStepOrder: 0,
			UpdatedBy:        actor,
		})
		if err != nil {
			return DecideResult{}, fmt.Errorf("workflow: update instance on reject: %w", err)
		}
		allTasks, err = q.ListApprovalTasksByInstance(ctx, inst.ID)
		if err != nil {
			return DecideResult{}, err
		}

		hookEv := HookEvent{
			Instance:      updatedInst,
			WorkflowKey:   def.WorkflowKey,
			EntityType:    def.EntityType,
			EntityID:      inst.EntityID,
			TransitionKey: tr.Key,
			FromState:     fromState,
			ToState:       rejectTarget,
			Status:        updatedInst.Status,
			Decision:      "rejected",
			Comment:       comment,
		}
		if err := runHooks(ctx, tx, tc, hookEv, tr.OnReject); err != nil {
			return DecideResult{}, err
		}
		if err := e.emitSideEffectsTx(ctx, tx, tc, updatedInst, tr.Key, fromState, rejectTarget, "workflow.approval.rejected", traceID); err != nil {
			return DecideResult{}, err
		}
		return DecideResult{Instance: updatedInst, Task: decidedTask, AllTasks: allTasks}, nil
	}

	// Approved step: check if another higher step remains pending.
	allTasks, err = q.ListApprovalTasksByInstance(ctx, inst.ID)
	if err != nil {
		return DecideResult{}, err
	}
	var nextStep int32
	for _, t := range allTasks {
		if t.Decision == "pending" && t.StepOrder > task.StepOrder {
			if nextStep == 0 || t.StepOrder < nextStep {
				nextStep = t.StepOrder
			}
		}
	}

	if nextStep > 0 {
		updatedInst, err = q.UpdateWorkflowInstanceState(ctx, db.UpdateWorkflowInstanceStateParams{
			ID:               inst.ID,
			Version:          inst.Version,
			CurrentState:     inst.CurrentState,
			Status:           "pending_approval",
			CurrentStepOrder: nextStep,
			UpdatedBy:        actor,
		})
		if err != nil {
			return DecideResult{}, fmt.Errorf("workflow: advance approval step: %w", err)
		}
		if err := e.emitSideEffectsTx(ctx, tx, tc, updatedInst, tr.Key, fromState, updatedInst.CurrentState, "workflow.approval.step_approved", traceID); err != nil {
			return DecideResult{}, err
		}
		return DecideResult{Instance: updatedInst, Task: decidedTask, AllTasks: allTasks}, nil
	}

	// Final approval step completed -> move entity to tr.ToState!
	finalStatus := "active"
	if targetState, ok := def.FindState(tr.ToState); ok && targetState.IsTerminal {
		finalStatus = "completed"
	}
	updatedInst, err = q.UpdateWorkflowInstanceState(ctx, db.UpdateWorkflowInstanceStateParams{
		ID:               inst.ID,
		Version:          inst.Version,
		CurrentState:     tr.ToState,
		Status:           finalStatus,
		CurrentStepOrder: 0,
		UpdatedBy:        actor,
	})
	if err != nil {
		return DecideResult{}, fmt.Errorf("workflow: finalize instance on approval: %w", err)
	}

	hookEv := HookEvent{
		Instance:      updatedInst,
		WorkflowKey:   def.WorkflowKey,
		EntityType:    def.EntityType,
		EntityID:      inst.EntityID,
		TransitionKey: tr.Key,
		FromState:     fromState,
		ToState:       tr.ToState,
		Status:        updatedInst.Status,
		Decision:      "approved",
		Comment:       comment,
	}
	if err := runHooks(ctx, tx, tc, hookEv, tr.OnTransition); err != nil {
		return DecideResult{}, err
	}
	if err := e.emitSideEffectsTx(ctx, tx, tc, updatedInst, tr.Key, fromState, tr.ToState, "workflow.approval.approved", traceID); err != nil {
		return DecideResult{}, err
	}

	return DecideResult{Instance: updatedInst, Task: decidedTask, AllTasks: allTasks}, nil
}

// UpsertApprovalPolicy creates or updates a live tenant/org_unit approval policy
// and broadcasts HA invalidation atomically inside the same TxManager transaction.
func (e *Engine) UpsertApprovalPolicy(ctx context.Context, tc txmanager.TxContext, req UpsertPolicyRequest) (db.CoreApprovalPolicy, error) {
	if e == nil || e.txm == nil {
		return db.CoreApprovalPolicy{}, errors.New("workflow: engine is not initialized")
	}
	if tc.TenantID == uuid.Nil {
		return db.CoreApprovalPolicy{}, errcontract.PermissionDenied("err.iam.tenant_required")
	}

	wfKey := strings.TrimSpace(req.WorkflowKey)
	trKey := strings.TrimSpace(req.TransitionKey)
	name := strings.TrimSpace(req.Name)
	if _, _, err := e.resolveDefAndTransition(wfKey, 0, trKey); err != nil {
		return db.CoreApprovalPolicy{}, err
	}
	if name == "" {
		return db.CoreApprovalPolicy{}, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "name",
			Code:    "REQUIRED",
			I18NKey: "err.validation.required",
		})
	}

	condJSON := req.ConditionJSON
	if len(condJSON) == 0 {
		condJSON = []byte("{}")
	}
	if _, err := EvaluateCondition(condJSON, nil); err != nil {
		return db.CoreApprovalPolicy{}, err
	}

	validatedSteps, err := ValidateApprovalSteps(req.Steps)
	if err != nil {
		return db.CoreApprovalPolicy{}, err
	}
	stepsJSON, err := json.Marshal(validatedSteps)
	if err != nil {
		return db.CoreApprovalPolicy{}, fmt.Errorf("workflow: marshal steps_json: %w", err)
	}

	actor := uuid.NullUUID{UUID: tc.UserID, Valid: tc.UserID != uuid.Nil}
	traceID := obs.ResolveTraceID(tc.TraceID, "")

	var saved db.CoreApprovalPolicy
	err = e.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		var qErr error
		if req.ID == uuid.Nil {
			newID, idErr := uuid.NewV7()
			if idErr != nil {
				return idErr
			}
			saved, qErr = q.CreateApprovalPolicy(ctx, db.CreateApprovalPolicyParams{
				ID:            newID,
				TenantID:      tc.TenantID,
				OrgUnitID:     req.OrgUnitID,
				WorkflowKey:   wfKey,
				TransitionKey: trKey,
				Name:          name,
				ConditionJson: condJSON,
				StepsJson:     stepsJSON,
				IsActive:      req.IsActive,
				CreatedBy:     actor,
				UpdatedBy:     actor,
			})
		} else {
			ver := req.ExpectedVersion
			if ver <= 0 {
				existing, gErr := q.GetApprovalPolicyByID(ctx, req.ID)
				if gErr != nil {
					if errors.Is(gErr, pgx.ErrNoRows) {
						return errcontract.NotFound("err.workflow.policy_not_found")
					}
					return gErr
				}
				ver = existing.Version
			}
			saved, qErr = q.UpdateApprovalPolicy(ctx, db.UpdateApprovalPolicyParams{
				ID:            req.ID,
				Version:       ver,
				OrgUnitID:     req.OrgUnitID,
				WorkflowKey:   wfKey,
				TransitionKey: trKey,
				Name:          name,
				ConditionJson: condJSON,
				StepsJson:     stepsJSON,
				IsActive:      req.IsActive,
				UpdatedBy:     actor,
			})
			if errors.Is(qErr, pgx.ErrNoRows) {
				return errcontract.VersionConflict("err.concurrency.version_conflict")
			}
		}
		if qErr != nil {
			return qErr
		}

		if e.bus != nil {
			return e.bus.PublishTx(ctx, tx, ha.Message{
				Topic:    ha.TopicApprovalPolicyInvalidate,
				TenantID: tc.TenantID.String(),
				Key:      wfKey + "." + trKey,
				TraceID:  traceID,
			})
		}
		return nil
	})
	if err != nil {
		return db.CoreApprovalPolicy{}, err
	}

	e.policies.InvalidateTenant(tc.TenantID.String())
	return saved, nil
}

func (e *Engine) resolveDefAndTransition(workflowKey string, defVersion int32, transitionKey string) (Definition, TransitionDef, error) {
	def, ok := e.registry.Get(workflowKey, defVersion)
	if !ok {
		return Definition{}, TransitionDef{}, errcontract.NotFound("err.workflow.definition_not_found")
	}
	tr, ok := def.FindTransition(strings.TrimSpace(transitionKey))
	if !ok {
		return Definition{}, TransitionDef{}, errcontract.InvalidStateTransition("err.workflow.invalid_transition")
	}
	return def, tr, nil
}

// MatchesApprovalPolicyTx reports whether payload matches an active approval policy
// for (workflowKey, transitionKey) within tenantID/orgUnitID inside tx.
func (e *Engine) MatchesApprovalPolicyTx(
	ctx context.Context,
	tx pgx.Tx,
	tenantID uuid.UUID,
	orgUnitID uuid.NullUUID,
	workflowKey string,
	transitionKey string,
	payload map[string]any,
) (bool, error) {
	if e == nil || e.policies == nil {
		return false, nil
	}
	if tx == nil || tenantID == uuid.Nil {
		return false, errors.New("workflow: tx and tenant_id are required")
	}
	_, _, matched, err := e.matchApprovalPolicy(ctx, tx, tenantID, orgUnitID, strings.TrimSpace(workflowKey), strings.TrimSpace(transitionKey), payload)
	return matched, err
}

func (e *Engine) matchApprovalPolicy(
	ctx context.Context,
	tx pgx.Tx,
	tenantID uuid.UUID,
	orgUnitID uuid.NullUUID,
	workflowKey string,
	transitionKey string,
	payload map[string]any,
) (db.CoreApprovalPolicy, []ApprovalStepSpec, bool, error) {
	policies, err := e.policies.loadMatching(ctx, tx, tenantID, orgUnitID, workflowKey, transitionKey)
	if err != nil {
		return db.CoreApprovalPolicy{}, nil, false, fmt.Errorf("workflow: load approval policies: %w", err)
	}
	for _, pol := range policies {
		matched, cErr := EvaluateCondition(pol.ConditionJson, payload)
		if cErr != nil {
			return db.CoreApprovalPolicy{}, nil, false, cErr
		}
		if !matched {
			continue
		}
		steps, sErr := ParseApprovalSteps(pol.StepsJson)
		if sErr != nil {
			return db.CoreApprovalPolicy{}, nil, false, sErr
		}
		return pol, steps, true, nil
	}
	return db.CoreApprovalPolicy{}, nil, false, nil
}

func (e *Engine) emitSideEffectsTx(
	ctx context.Context,
	tx pgx.Tx,
	tc txmanager.TxContext,
	inst db.CoreWorkflowInstance,
	transitionKey string,
	fromState string,
	toState string,
	eventName string,
	traceID string,
) error {
	payloadBytes, err := json.Marshal(struct {
		InstanceID    string `json:"instance_id"`
		WorkflowKey   string `json:"workflow_key"`
		EntityType    string `json:"entity_type"`
		EntityID      string `json:"entity_id"`
		TransitionKey string `json:"transition_key"`
		FromState     string `json:"from_state"`
		ToState       string `json:"to_state"`
		Status        string `json:"status"`
		StepOrder     int32  `json:"current_step_order"`
	}{
		InstanceID:    inst.ID.String(),
		WorkflowKey:   inst.WorkflowKey,
		EntityType:    inst.EntityType,
		EntityID:      inst.EntityID.String(),
		TransitionKey: transitionKey,
		FromState:     fromState,
		ToState:       toState,
		Status:        inst.Status,
		StepOrder:     inst.CurrentStepOrder,
	})
	if err != nil {
		return fmt.Errorf("workflow: marshal event payload: %w", err)
	}

	if _, err := outbox.PublishTx(ctx, tx, outbox.Event{
		TenantID:       tc.TenantID,
		Topic:          eventName,
		IdempotencyKey: fmt.Sprintf("%s:%s:v%d:%s", eventName, inst.ID.String(), inst.Version, transitionKey),
		Payload:        payloadBytes,
		TraceID:        traceID,
	}); err != nil {
		return err
	}

	if e.jobs != nil {
		if _, err := e.jobs.EnqueueTx(ctx, tx, WorkflowEventJobArgs{
			TenantID:      tc.TenantID,
			InstanceID:    inst.ID,
			WorkflowKey:   inst.WorkflowKey,
			EntityType:    inst.EntityType,
			EntityID:      inst.EntityID,
			TransitionKey: transitionKey,
			FromState:     fromState,
			ToState:       toState,
			Status:        inst.Status,
			EventName:     eventName,
			TraceID:       traceID,
		}, &river.InsertOpts{Queue: e.queueName}); err != nil {
			return err
		}
	}

	if e.hub != nil {
		if err := e.hub.PublishTx(ctx, tx, realtime.Event{
			Type:      eventName,
			TenantID:  tc.TenantID,
			OrgUnitID: inst.OrgUnitID,
			Payload:   payloadBytes,
			TraceID:   traceID,
		}); err != nil {
			return err
		}
	}
	return nil
}

func runHooks(ctx context.Context, tx pgx.Tx, tc txmanager.TxContext, ev HookEvent, hooks ...TransitionHookFunc) error {
	for _, fn := range hooks {
		if fn != nil {
			if err := fn(ctx, tx, tc, ev); err != nil {
				return err
			}
		}
	}
	return nil
}

func authorizeApprover(p iam.Principal, inst db.CoreWorkflowInstance, task db.CoreApprovalTask) error {
	if p.PrincipalType == txmanager.PrincipalSystem {
		return nil
	}
	if p.TenantID == uuid.Nil || p.TenantID != inst.TenantID {
		return errcontract.PermissionDenied("err.workflow.not_authorized_approver")
	}
	if p.MembershipID == uuid.Nil {
		return errcontract.PermissionDenied("err.workflow.not_authorized_approver")
	}

	if task.AssigneeMembershipID.Valid {
		if p.MembershipID != task.AssigneeMembershipID.UUID {
			return errcontract.PermissionDenied("err.workflow.not_authorized_approver")
		}
		return nil
	}

	if !slices.Contains(p.Roles, task.RequiredRole) {
		return errcontract.PermissionDenied("err.workflow.not_authorized_approver")
	}

	// Non-admin branch users must belong to the entity's org_unit when set.
	if inst.OrgUnitID.Valid && p.OrgUnitID != uuid.Nil && p.OrgUnitID != inst.OrgUnitID.UUID {
		if !slices.Contains(p.Roles, "admin") && !slices.Contains(p.Roles, "tenant_admin") {
			return errcontract.PermissionDenied("err.workflow.not_authorized_approver")
		}
	}
	return nil
}

func hasAnyRole(callerRoles, allowed []string) bool {
	for _, r := range allowed {
		if slices.Contains(callerRoles, r) {
			return true
		}
	}
	return false
}
