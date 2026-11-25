package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	workflowv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/workflow/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/workflow/v1/workflowv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/app"
	"github.com/Setiawan-22/yggdrasil/kernel/db"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/Setiawan-22/yggdrasil/kernel/txmanager"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var (
	_ workflowv1connect.WorkflowServiceHandler = (*RPCHandler)(nil)
	_ app.Module                               = (*RPCHandler)(nil)
)

// RPCHandlerConfig configures WorkflowService ConnectRPC handling.
type RPCHandlerConfig struct {
	Engine    *Engine
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler implements workflowv1connect.WorkflowServiceHandler and app.Module
// (idempotently seeding code-first definitions on Start).
type RPCHandler struct {
	engine    *Engine
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler constructs a WorkflowService ConnectRPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Engine == nil {
		return nil, errors.New("workflow: engine is required")
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, err
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &RPCHandler{
		engine:    cfg.Engine,
		validator: validator,
		logger:    logger,
	}, nil
}

// Name implements app.Module.
func (h *RPCHandler) Name() string {
	return "kernel.workflow"
}

// RegisterRoutes mounts WorkflowService onto ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("workflow: connect server is required")
	}
	workflowv1connect.RegisterWorkflowServiceHandler(rpc, h)
	return nil
}

// Start idempotently seeds registered code-first workflow definitions into core.workflow_definitions.
func (h *RPCHandler) Start(ctx context.Context) error {
	if h == nil || h.engine == nil {
		return errors.New("workflow: rpc handler is not initialized")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	return h.engine.SyncDefinitions(ctx, obs.ResolveTraceID(obs.TraceIDFromContext(ctx), ""))
}

// Stop releases engine HA subscriptions.
func (h *RPCHandler) Stop(context.Context) error {
	if h != nil && h.engine != nil {
		h.engine.Close()
	}
	return nil
}

// GetDefinitionGraph returns the read-only workflow nodes, edges, and active tenant approval policies.
func (h *RPCHandler) GetDefinitionGraph(ctx context.Context, req *workflowv1.GetDefinitionGraphRequest) (*workflowv1.GetDefinitionGraphResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	_, tc, err := callerTxContext(ctx, false)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	graph, err := h.loadGraphProto(ctx, tc, req.GetWorkflowKey(), req.GetDefVersion())
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	return &workflowv1.GetDefinitionGraphResponse{Graph: graph}, nil
}

// GetInstanceProgress returns the workflow instance state, visual graph, and approval task timeline.
func (h *RPCHandler) GetInstanceProgress(ctx context.Context, req *workflowv1.GetInstanceProgressRequest) (*workflowv1.GetInstanceProgressResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	_, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	entityID, err := uuid.Parse(strings.TrimSpace(req.GetEntityId()))
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "entity_id",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.validation.uuid",
		}), h.logger)
	}

	var inst db.CoreWorkflowInstance
	var tasks []db.CoreApprovalTask
	if err := h.engine.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		q := db.New(tx)
		var qErr error
		inst, qErr = q.GetWorkflowInstanceByEntity(ctx, db.GetWorkflowInstanceByEntityParams{
			EntityType: strings.TrimSpace(req.GetEntityType()),
			EntityID:   entityID,
		})
		if qErr != nil {
			return qErr
		}
		tasks, qErr = q.ListApprovalTasksByInstance(ctx, inst.ID)
		return qErr
	}); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errcontract.ToConnectError(ctx, errcontract.NotFound("err.workflow.instance_not_found"), h.logger)
		}
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	graph, err := h.loadGraphProto(ctx, tc, inst.WorkflowKey, inst.DefVersion)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	taskProtos := make([]*workflowv1.ApprovalTask, len(tasks))
	for i, t := range tasks {
		taskProtos[i] = taskToProto(t, inst.WorkflowKey, inst.EntityType, inst.EntityID.String(), inst.CurrentState)
	}

	return &workflowv1.GetInstanceProgressResponse{
		Instance: instanceToProto(inst),
		Graph:    graph,
		Tasks:    taskProtos,
	}, nil
}

// TransitionEntity executes a code-first transition (with live DB approval policy evaluation).
func (h *RPCHandler) TransitionEntity(ctx context.Context, req *workflowv1.TransitionEntityRequest) (*workflowv1.TransitionEntityResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	_, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	entityID, err := uuid.Parse(strings.TrimSpace(req.GetEntityId()))
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "entity_id",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.validation.uuid",
		}), h.logger)
	}

	var orgUnit uuid.NullUUID
	if rawOU := strings.TrimSpace(req.GetOrgUnitId()); rawOU != "" {
		ouID, parseErr := uuid.Parse(rawOU)
		if parseErr != nil {
			return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "org_unit_id",
				Code:    "INVALID_FORMAT",
				I18NKey: "err.validation.uuid",
			}), h.logger)
		}
		orgUnit = uuid.NullUUID{UUID: ouID, Valid: true}
	}

	payloadMap := make(map[string]any)
	if rawPayload := strings.TrimSpace(req.GetPayloadJson()); rawPayload != "" {
		if err := json.Unmarshal([]byte(rawPayload), &payloadMap); err != nil {
			return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "payload_json",
				Code:    "INVALID_JSON",
				I18NKey: "err.validation.invalid_json",
			}).WithCause(err), h.logger)
		}
	}

	res, err := h.engine.Transition(ctx, tc, TransitionRequest{
		WorkflowKey:     req.GetWorkflowKey(),
		EntityType:      req.GetEntityType(),
		EntityID:        entityID,
		OrgUnitID:       orgUnit,
		TransitionKey:   req.GetTransitionKey(),
		Payload:         payloadMap,
		ExpectedVersion: req.GetExpectedVersion(),
	})
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	taskProtos := make([]*workflowv1.ApprovalTask, len(res.Tasks))
	for i, t := range res.Tasks {
		taskProtos[i] = taskToProto(t, res.Instance.WorkflowKey, res.Instance.EntityType, res.Instance.EntityID.String(), res.Instance.CurrentState)
	}
	return &workflowv1.TransitionEntityResponse{
		Instance:         instanceToProto(res.Instance),
		Tasks:            taskProtos,
		ApprovalRequired: res.ApprovalRequired,
	}, nil
}

// ListApprovalPolicies lists approval policies scoped to the caller's tenant.
func (h *RPCHandler) ListApprovalPolicies(ctx context.Context, req *workflowv1.ListApprovalPoliciesRequest) (*workflowv1.ListApprovalPoliciesResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	_, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	var wfNull pgtype.Text
	if trimmed := strings.TrimSpace(req.GetWorkflowKey()); trimmed != "" {
		wfNull = pgtype.Text{String: trimmed, Valid: true}
	}

	var rows []db.CoreApprovalPolicy
	if err := h.engine.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListApprovalPolicies(ctx, wfNull)
		return qErr
	}); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	items := make([]*workflowv1.ApprovalPolicy, len(rows))
	for i, r := range rows {
		items[i] = policyToProto(r)
	}
	return &workflowv1.ListApprovalPoliciesResponse{Items: items}, nil
}

// UpsertApprovalPolicy creates or updates a live tenant/org_unit approval policy (admin required).
func (h *RPCHandler) UpsertApprovalPolicy(ctx context.Context, req *workflowv1.UpsertApprovalPolicyRequest) (*workflowv1.UpsertApprovalPolicyResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	if !isTenantAdmin(p) {
		return nil, errcontract.ToConnectError(ctx, errcontract.PermissionDenied("err.iam.permission_denied"), h.logger)
	}

	var id uuid.UUID
	if rawID := strings.TrimSpace(req.GetId()); rawID != "" {
		id, err = uuid.Parse(rawID)
		if err != nil {
			return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "id",
				Code:    "INVALID_FORMAT",
				I18NKey: "err.validation.uuid",
			}), h.logger)
		}
	}
	var orgUnit uuid.NullUUID
	if rawOU := strings.TrimSpace(req.GetOrgUnitId()); rawOU != "" {
		ouID, parseErr := uuid.Parse(rawOU)
		if parseErr != nil {
			return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
				Field:   "org_unit_id",
				Code:    "INVALID_FORMAT",
				I18NKey: "err.validation.uuid",
			}), h.logger)
		}
		orgUnit = uuid.NullUUID{UUID: ouID, Valid: true}
	}

	steps := make([]ApprovalStepSpec, len(req.GetSteps()))
	for i, st := range req.GetSteps() {
		var assignee *uuid.UUID
		if rawAss := strings.TrimSpace(st.GetAssigneeMembershipId()); rawAss != "" {
			aid, parseErr := uuid.Parse(rawAss)
			if parseErr != nil {
				return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
					Field:   "steps.assignee_membership_id",
					Code:    "INVALID_FORMAT",
					I18NKey: "err.validation.uuid",
				}), h.logger)
			}
			assignee = &aid
		}
		steps[i] = ApprovalStepSpec{
			StepOrder:            st.GetStepOrder(),
			RequiredRole:         st.GetRequiredRole(),
			AssigneeMembershipID: assignee,
			Label:                st.GetLabel(),
		}
	}

	saved, err := h.engine.UpsertApprovalPolicy(ctx, tc, UpsertPolicyRequest{
		ID:              id,
		OrgUnitID:       orgUnit,
		WorkflowKey:     req.GetWorkflowKey(),
		TransitionKey:   req.GetTransitionKey(),
		Name:            req.GetName(),
		ConditionJSON:   []byte(req.GetConditionJson()),
		Steps:           steps,
		IsActive:        req.GetIsActive(),
		ExpectedVersion: req.GetExpectedVersion(),
	})
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	return &workflowv1.UpsertApprovalPolicyResponse{Item: policyToProto(saved)}, nil
}

// ListPendingApprovals returns currently active pending approval tasks actionable by the verified caller.
func (h *RPCHandler) ListPendingApprovals(ctx context.Context, req *workflowv1.ListPendingApprovalsRequest) (*workflowv1.ListPendingApprovalsResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	var wfNull pgtype.Text
	if trimmed := strings.TrimSpace(req.GetWorkflowKey()); trimmed != "" {
		wfNull = pgtype.Text{String: trimmed, Valid: true}
	}
	roles := slices.Clone(p.Roles)
	if roles == nil {
		roles = []string{}
	}

	var rows []db.ListPendingApprovalTasksForCallerRow
	if err := h.engine.txm.WithinTx(ctx, tc, func(tx pgx.Tx) error {
		var qErr error
		rows, qErr = db.New(tx).ListPendingApprovalTasksForCaller(ctx, db.ListPendingApprovalTasksForCallerParams{
			WorkflowKey:  wfNull,
			IsSystem:     p.PrincipalType == txmanager.PrincipalSystem,
			MembershipID: uuid.NullUUID{UUID: p.MembershipID, Valid: p.MembershipID != uuid.Nil},
			Roles:        roles,
		})
		return qErr
	}); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	items := make([]*workflowv1.ApprovalTask, 0, len(rows))
	for _, r := range rows {
		if r.OrgUnitID.Valid && p.OrgUnitID != uuid.Nil && r.OrgUnitID.UUID != p.OrgUnitID && !isTenantAdmin(p) {
			continue
		}
		var assignee, decidedBy string
		if r.AssigneeMembershipID.Valid {
			assignee = r.AssigneeMembershipID.UUID.String()
		}
		if r.DecidedByMembershipID.Valid {
			decidedBy = r.DecidedByMembershipID.UUID.String()
		}
		t := &workflowv1.ApprovalTask{
			Id:                    r.ID.String(),
			TenantId:              r.TenantID.String(),
			InstanceId:            r.InstanceID.String(),
			PolicyId:              r.PolicyID.String(),
			StepOrder:             r.StepOrder,
			RequiredRole:          r.RequiredRole,
			AssigneeMembershipId:  assignee,
			Decision:              r.Decision,
			DecidedByMembershipId: decidedBy,
			Comment:               r.Comment.String,
			Version:               r.Version,
			CreatedAt:             timestamppb.New(r.CreatedAt.Time),
			WorkflowKey:           r.WorkflowKey,
			EntityType:            r.EntityType,
			EntityId:              r.EntityID.String(),
			CurrentState:          r.CurrentState,
		}
		if r.DecidedAt.Valid {
			t.DecidedAt = timestamppb.New(r.DecidedAt.Time)
		}
		items = append(items, t)
	}
	return &workflowv1.ListPendingApprovalsResponse{Items: items}, nil
}

// DecideApproval approves or rejects a pending approval task on behalf of the verified caller.
func (h *RPCHandler) DecideApproval(ctx context.Context, req *workflowv1.DecideApprovalRequest) (*workflowv1.DecideApprovalResponse, error) {
	if err := h.validator.Validate(req); err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}
	p, tc, err := callerTxContext(ctx, true)
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	taskID, err := uuid.Parse(strings.TrimSpace(req.GetTaskId()))
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field:   "task_id",
			Code:    "INVALID_FORMAT",
			I18NKey: "err.validation.uuid",
		}), h.logger)
	}

	res, err := h.engine.DecideApproval(ctx, tc, DecideRequest{
		TaskID:          taskID,
		Approve:         req.GetApprove(),
		Comment:         req.GetComment(),
		ExpectedVersion: req.GetExpectedVersion(),
		Caller:          p,
	})
	if err != nil {
		return nil, errcontract.ToConnectError(ctx, err, h.logger)
	}

	allProtos := make([]*workflowv1.ApprovalTask, len(res.AllTasks))
	for i, t := range res.AllTasks {
		allProtos[i] = taskToProto(t, res.Instance.WorkflowKey, res.Instance.EntityType, res.Instance.EntityID.String(), res.Instance.CurrentState)
	}
	return &workflowv1.DecideApprovalResponse{
		Instance: instanceToProto(res.Instance),
		Task:     taskToProto(res.Task, res.Instance.WorkflowKey, res.Instance.EntityType, res.Instance.EntityID.String(), res.Instance.CurrentState),
		AllTasks: allProtos,
	}, nil
}

func (h *RPCHandler) loadGraphProto(ctx context.Context, tc txmanager.TxContext, workflowKey string, defVersion int32) (*workflowv1.WorkflowDefinitionGraph, error) {
	var dbDef db.CoreWorkflowDefinition
	var policies []db.CoreApprovalPolicy
	loadInTx := func(tx pgx.Tx) error {
		q := db.New(tx)
		var qErr error
		dbDef, qErr = q.GetActiveWorkflowDefinition(ctx, db.GetActiveWorkflowDefinitionParams{
			WorkflowKey: strings.TrimSpace(workflowKey),
			TenantID:    uuid.NullUUID{UUID: tc.TenantID, Valid: tc.TenantID != uuid.Nil},
			DefVersion:  defVersion,
		})
		if qErr != nil {
			return qErr
		}
		if tc.TenantID != uuid.Nil {
			policies, qErr = q.ListApprovalPolicies(ctx, pgtype.Text{String: dbDef.WorkflowKey, Valid: true})
			return qErr
		}
		return nil
	}

	var err error
	if tc.TenantID != uuid.Nil {
		err = h.engine.txm.WithinTx(ctx, tc, loadInTx)
	} else {
		err = h.engine.txm.WithinSystemTx(ctx, tc.TraceID, tc.UserID, loadInTx)
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}

	var def Definition
	checksum := dbDef.Checksum
	if err == nil && len(dbDef.GraphJson) > 0 {
		var doc graphDocument
		if uErr := json.Unmarshal(dbDef.GraphJson, &doc); uErr != nil {
			return nil, uErr
		}
		def = Definition{
			WorkflowKey: doc.WorkflowKey,
			EntityType:  doc.EntityType,
			DefVersion:  doc.DefVersion,
			States:      doc.States,
			Transitions: doc.Transitions,
		}
	} else {
		var ok bool
		def, ok = h.engine.registry.Get(workflowKey, defVersion)
		if !ok {
			return nil, errcontract.NotFound("err.workflow.definition_not_found")
		}
		_, checksum, _ = GraphJSONAndChecksum(def)
	}

	activePolicyMap := make(map[string]bool)
	activeProtos := make([]*workflowv1.ApprovalPolicy, 0, len(policies))
	for _, pol := range policies {
		if pol.IsActive {
			activePolicyMap[pol.TransitionKey] = true
			activeProtos = append(activeProtos, policyToProto(pol))
		}
	}

	stateNodes := make([]*workflowv1.WorkflowStateNode, len(def.States))
	for i, s := range def.States {
		stateNodes[i] = &workflowv1.WorkflowStateNode{
			Key:        s.Key,
			Label:      s.Label,
			I18NKey:    s.I18NKey,
			IsInitial:  s.IsInitial,
			IsTerminal: s.IsTerminal,
			Category:   s.Category,
		}
	}
	edges := make([]*workflowv1.WorkflowTransitionEdge, len(def.Transitions))
	for i, tr := range def.Transitions {
		edges[i] = &workflowv1.WorkflowTransitionEdge{
			Key:                     tr.Key,
			Label:                   tr.Label,
			I18NKey:                 tr.I18NKey,
			FromState:               tr.FromState,
			ToState:                 tr.ToState,
			ApprovalState:           tr.ApprovalState,
			RejectState:             tr.RejectState,
			RequiredPermission:      tr.RequiredPermission,
			HasActiveApprovalPolicy: activePolicyMap[tr.Key],
		}
	}

	return &workflowv1.WorkflowDefinitionGraph{
		WorkflowKey:    def.WorkflowKey,
		EntityType:     def.EntityType,
		DefVersion:     def.DefVersion,
		Checksum:       checksum,
		States:         stateNodes,
		Transitions:    edges,
		ActivePolicies: activeProtos,
	}, nil
}

func callerTxContext(ctx context.Context, requireTenant bool) (iam.Principal, txmanager.TxContext, error) {
	p := iam.PrincipalFromContext(ctx)
	if !p.Authenticated {
		return iam.Principal{}, txmanager.TxContext{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if requireTenant && p.TenantID == uuid.Nil {
		return iam.Principal{}, txmanager.TxContext{}, errcontract.PermissionDenied("err.iam.tenant_required")
	}
	return p, txmanager.TxContext{
		TenantID:      p.TenantID,
		UserID:        p.UserID,
		TraceID:       obs.ResolveTraceID(obs.TraceIDFromContext(ctx), ""),
		PrincipalType: p.PrincipalType,
	}, nil
}

func isTenantAdmin(p iam.Principal) bool {
	if p.PrincipalType == txmanager.PrincipalSystem {
		return true
	}
	return slices.Contains(p.Roles, "admin") ||
		slices.Contains(p.Roles, "tenant_admin") ||
		slices.Contains(p.Roles, "super_admin")
}

func policyToProto(p db.CoreApprovalPolicy) *workflowv1.ApprovalPolicy {
	var ou string
	if p.OrgUnitID.Valid {
		ou = p.OrgUnitID.UUID.String()
	}
	var steps []ApprovalStepSpec
	_ = json.Unmarshal(p.StepsJson, &steps)
	stepProtos := make([]*workflowv1.ApprovalStep, len(steps))
	for i, s := range steps {
		var assignee string
		if s.AssigneeMembershipID != nil && *s.AssigneeMembershipID != uuid.Nil {
			assignee = s.AssigneeMembershipID.String()
		}
		stepProtos[i] = &workflowv1.ApprovalStep{
			StepOrder:            s.StepOrder,
			RequiredRole:         s.RequiredRole,
			AssigneeMembershipId: assignee,
			Label:                s.Label,
		}
	}
	return &workflowv1.ApprovalPolicy{
		Id:            p.ID.String(),
		TenantId:      p.TenantID.String(),
		OrgUnitId:     ou,
		WorkflowKey:   p.WorkflowKey,
		TransitionKey: p.TransitionKey,
		Name:          p.Name,
		ConditionJson: string(p.ConditionJson),
		Steps:         stepProtos,
		IsActive:      p.IsActive,
		Version:       p.Version,
		UpdatedAt:     timestamppb.New(p.UpdatedAt.Time),
	}
}

func instanceToProto(inst db.CoreWorkflowInstance) *workflowv1.WorkflowInstance {
	var ou string
	if inst.OrgUnitID.Valid {
		ou = inst.OrgUnitID.UUID.String()
	}
	return &workflowv1.WorkflowInstance{
		Id:               inst.ID.String(),
		TenantId:         inst.TenantID.String(),
		OrgUnitId:        ou,
		WorkflowKey:      inst.WorkflowKey,
		DefVersion:       inst.DefVersion,
		EntityType:       inst.EntityType,
		EntityId:         inst.EntityID.String(),
		CurrentState:     inst.CurrentState,
		Status:           inst.Status,
		CurrentStepOrder: inst.CurrentStepOrder,
		Version:          inst.Version,
		CreatedAt:        timestamppb.New(inst.CreatedAt.Time),
		UpdatedAt:        timestamppb.New(inst.UpdatedAt.Time),
	}
}

func taskToProto(t db.CoreApprovalTask, wfKey, entityType, entityID, currentState string) *workflowv1.ApprovalTask {
	var assignee, decidedBy string
	if t.AssigneeMembershipID.Valid {
		assignee = t.AssigneeMembershipID.UUID.String()
	}
	if t.DecidedByMembershipID.Valid {
		decidedBy = t.DecidedByMembershipID.UUID.String()
	}
	item := &workflowv1.ApprovalTask{
		Id:                    t.ID.String(),
		TenantId:              t.TenantID.String(),
		InstanceId:            t.InstanceID.String(),
		PolicyId:              t.PolicyID.String(),
		StepOrder:             t.StepOrder,
		RequiredRole:          t.RequiredRole,
		AssigneeMembershipId:  assignee,
		Decision:              t.Decision,
		DecidedByMembershipId: decidedBy,
		Comment:               t.Comment.String,
		Version:               t.Version,
		CreatedAt:             timestamppb.New(t.CreatedAt.Time),
		WorkflowKey:           wfKey,
		EntityType:            entityType,
		EntityId:              entityID,
		CurrentState:          currentState,
	}
	if t.DecidedAt.Valid {
		item.DecidedAt = timestamppb.New(t.DecidedAt.Time)
	}
	return item
}
