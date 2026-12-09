package customfield

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	customfieldv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/customfield/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/customfield/v1/customfieldv1connect"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
)

var _ customfieldv1connect.CustomFieldServiceHandler = (*RPCHandler)(nil)

// RPCHandlerConfig configures the CustomFieldService ConnectRPC module.
type RPCHandlerConfig struct {
	Service   *Service
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler implements customfieldv1connect.CustomFieldServiceHandler and
// satisfies app.Module structurally without importing kernel/app.
type RPCHandler struct {
	svc       *Service
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler constructs a CustomFieldService RPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Service == nil {
		return nil, errors.New("customfield: service is required")
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, fmt.Errorf("customfield: initialize protovalidate: %w", err)
		}
	}
	logger := cfg.Logger
	if logger == nil {
		logger = obs.NewLogger(nil, slog.LevelInfo)
	}
	return &RPCHandler{
		svc:       cfg.Service,
		validator: validator,
		logger:    logger,
	}, nil
}

// Name implements app.Module.
func (h *RPCHandler) Name() string {
	return "kernel.customfield"
}

// RegisterRoutes mounts CustomFieldService onto ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("customfield: connect server is required")
	}
	customfieldv1connect.RegisterCustomFieldServiceHandler(rpc, h)
	return nil
}

// Start implements app.Module.
func (h *RPCHandler) Start(context.Context) error {
	return nil
}

// Stop implements app.Module.
func (h *RPCHandler) Stop(context.Context) error {
	return nil
}

// ListFieldDefinitions lists tenant custom field definitions.
func (h *RPCHandler) ListFieldDefinitions(ctx context.Context, req *customfieldv1.ListFieldDefinitionsRequest) (*customfieldv1.ListFieldDefinitionsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.customfield.read", false)
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListDefinitions(ctx, p.ToTxContext(traceID), req.GetEntityType())
	if err != nil {
		return nil, err
	}

	items := make([]*customfieldv1.CustomFieldDefinition, 0, len(rows))
	for _, r := range rows {
		items = append(items, definitionToProto(r))
	}
	return &customfieldv1.ListFieldDefinitionsResponse{Items: items}, nil
}

// UpsertFieldDefinition creates or updates a custom field definition.
func (h *RPCHandler) UpsertFieldDefinition(ctx context.Context, req *customfieldv1.UpsertFieldDefinitionRequest) (*customfieldv1.UpsertFieldDefinitionResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.customfield.manage", true)
	if err != nil {
		return nil, err
	}

	var id uuid.UUID
	if raw := req.GetId(); raw != "" {
		parsed, pErr := parseUUIDField("id", raw)
		if pErr != nil {
			return nil, pErr
		}
		id = parsed
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	saved, err := h.svc.UpsertDefinition(ctx, p.ToTxContext(traceID), UpsertInput{
		ID:              id,
		EntityType:      req.GetEntityType(),
		FieldKey:        req.GetFieldKey(),
		Label:           req.GetLabel(),
		I18nKey:         req.GetI18NKey(),
		FieldType:       req.GetFieldType(),
		OptionsJSON:     req.GetOptionsJson(),
		IsRequired:      req.GetIsRequired(),
		DisplayOrder:    req.GetDisplayOrder(),
		IsActive:        req.GetIsActive(),
		ExpectedVersion: req.GetExpectedVersion(),
	})
	if err != nil {
		return nil, err
	}
	return &customfieldv1.UpsertFieldDefinitionResponse{
		Definition: definitionToProto(saved),
	}, nil
}

// DeleteFieldDefinition soft-deletes a custom field definition.
func (h *RPCHandler) DeleteFieldDefinition(ctx context.Context, req *customfieldv1.DeleteFieldDefinitionRequest) (*customfieldv1.DeleteFieldDefinitionResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.customfield.manage", true)
	if err != nil {
		return nil, err
	}

	id, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}
	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	if err := h.svc.DeleteDefinition(ctx, p.ToTxContext(traceID), id); err != nil {
		return nil, err
	}
	return &customfieldv1.DeleteFieldDefinitionResponse{}, nil
}

// ValidateCustomFields evaluates a JSON custom_fields payload against active rules.
func (h *RPCHandler) ValidateCustomFields(ctx context.Context, req *customfieldv1.ValidateCustomFieldsRequest) (*customfieldv1.ValidateCustomFieldsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.customfield.read", false)
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	fieldErrs, valErr := h.svc.ValidatePayloadJSON(ctx, p.ToTxContext(traceID), req.GetEntityType(), req.GetPayloadJson())
	if valErr != nil && len(fieldErrs) == 0 {
		return nil, valErr
	}
	return &customfieldv1.ValidateCustomFieldsResponse{
		Valid:       len(fieldErrs) == 0,
		FieldErrors: fieldErrs,
	}, nil
}

// GetEntityFieldSchemas returns active custom field schemas mapped to ygg.ui.v1.FieldSchema.
func (h *RPCHandler) GetEntityFieldSchemas(ctx context.Context, req *customfieldv1.GetEntityFieldSchemasRequest) (*customfieldv1.GetEntityFieldSchemasResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}
	p, err := h.authorizeTenant(ctx, "core.customfield.read", false)
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	fields, err := h.svc.GetEntityFieldSchemas(ctx, p.ToTxContext(traceID), req.GetEntityType())
	if err != nil {
		return nil, err
	}
	return &customfieldv1.GetEntityFieldSchemasResponse{
		EntityType: req.GetEntityType(),
		Fields:     fields,
	}, nil
}

func (h *RPCHandler) authorizeTenant(ctx context.Context, action string, forbidImpersonation bool) (iam.Principal, error) {
	p := iam.PrincipalFromContext(ctx)
	if !p.Authenticated || p.TenantID == uuid.Nil {
		return iam.Principal{}, errcontract.Unauthenticated("err.iam.unauthenticated")
	}
	if forbidImpersonation && p.IsImpersonating() {
		return iam.Principal{}, errcontract.PermissionDenied("err.iam.impersonation_forbidden")
	}

	tenantEnt := iam.NewTenantEntity(p.TenantID, "")
	if err := iam.Authorize(ctx, h.svc.cedar, action, tenantEnt.UID, cedar.EntityMap{tenantEnt.UID: tenantEnt}); err != nil {
		return iam.Principal{}, err
	}
	return p, nil
}

func parseUUIDField(field, raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return uuid.Nil, errcontract.ValidationFailed("err.validation.failed", &errv1.FieldErrorInfo{
			Field: field, Code: "INVALID_UUID", I18NKey: "err.validation.failed",
		})
	}
	return id, nil
}
