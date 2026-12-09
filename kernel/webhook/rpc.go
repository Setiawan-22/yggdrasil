package webhook

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	webhookv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/webhook/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/webhook/v1/webhookv1connect"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/iam"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/cedar-policy/cedar-go"
	"github.com/google/uuid"
)

var _ webhookv1connect.WebhookServiceHandler = (*RPCHandler)(nil)

// RPCHandlerConfig configures the WebhookService ConnectRPC handler.
type RPCHandlerConfig struct {
	Service   *Service
	Validator protovalidate.Validator
	Logger    *slog.Logger
}

// RPCHandler implements webhookv1connect.WebhookServiceHandler and satisfies
// app.Module structurally without importing kernel/app.
type RPCHandler struct {
	svc       *Service
	validator protovalidate.Validator
	logger    *slog.Logger
}

// NewRPCHandler constructs a WebhookService RPC handler.
func NewRPCHandler(cfg RPCHandlerConfig) (*RPCHandler, error) {
	if cfg.Service == nil {
		return nil, errors.New("webhook: service is required")
	}
	validator := cfg.Validator
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, fmt.Errorf("webhook: initialize protovalidate: %w", err)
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
	return "kernel.webhook"
}

// RegisterRoutes mounts WebhookService onto ConnectRPC.
func (h *RPCHandler) RegisterRoutes(_ *http.ServeMux, rpc *connect.Server) error {
	if rpc == nil {
		return errors.New("webhook: connect server is required")
	}
	webhookv1connect.RegisterWebhookServiceHandler(rpc, h)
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

// ListWebhookEndpoints lists configured outbound webhook endpoints for the caller's tenant.
func (h *RPCHandler) ListWebhookEndpoints(ctx context.Context, req *webhookv1.ListWebhookEndpointsRequest) (*webhookv1.ListWebhookEndpointsResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p, err := h.authorizeTenant(ctx, "core.webhook.read", false)
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListEndpoints(ctx, p.ToTxContext(traceID))
	if err != nil {
		return nil, err
	}

	items := make([]*webhookv1.WebhookEndpoint, 0, len(rows))
	for _, r := range rows {
		items = append(items, endpointToProto(r))
	}
	return &webhookv1.ListWebhookEndpointsResponse{Items: items}, nil
}

// UpsertWebhookEndpoint creates or updates an outbound webhook endpoint.
func (h *RPCHandler) UpsertWebhookEndpoint(ctx context.Context, req *webhookv1.UpsertWebhookEndpointRequest) (*webhookv1.UpsertWebhookEndpointResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p, err := h.authorizeTenant(ctx, "core.webhook.manage", true)
	if err != nil {
		return nil, err
	}

	var epID uuid.UUID
	if raw := req.GetId(); raw != "" {
		parsed, err := parseUUIDField("id", raw)
		if err != nil {
			return nil, err
		}
		epID = parsed
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	saved, plainSecret, err := h.svc.UpsertEndpoint(ctx, p.ToTxContext(traceID), UpsertEndpointInput{
		ID:              epID,
		Name:            req.GetName(),
		TargetURL:       req.GetTargetUrl(),
		EventTopics:     req.GetEventTopics(),
		IsActive:        req.GetIsActive(),
		TimeoutMs:       req.GetTimeoutMs(),
		MaxRetries:      req.GetMaxRetries(),
		ExpectedVersion: req.GetExpectedVersion(),
		RotateSecret:    req.GetRotateSecret(),
	})
	if err != nil {
		return nil, err
	}

	return &webhookv1.UpsertWebhookEndpointResponse{
		Endpoint:      endpointToProto(saved),
		SigningSecret: plainSecret,
	}, nil
}

// DeleteWebhookEndpoint soft-deletes a webhook endpoint inside the caller's tenant.
func (h *RPCHandler) DeleteWebhookEndpoint(ctx context.Context, req *webhookv1.DeleteWebhookEndpointRequest) (*webhookv1.DeleteWebhookEndpointResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p, err := h.authorizeTenant(ctx, "core.webhook.manage", true)
	if err != nil {
		return nil, err
	}

	epID, err := parseUUIDField("id", req.GetId())
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	if err := h.svc.DeleteEndpoint(ctx, p.ToTxContext(traceID), epID); err != nil {
		return nil, err
	}
	return &webhookv1.DeleteWebhookEndpointResponse{}, nil
}

// ListWebhookDeliveries lists recent webhook delivery attempts and dead-letter entries.
func (h *RPCHandler) ListWebhookDeliveries(ctx context.Context, req *webhookv1.ListWebhookDeliveriesRequest) (*webhookv1.ListWebhookDeliveriesResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p, err := h.authorizeTenant(ctx, "core.webhook.read", false)
	if err != nil {
		return nil, err
	}

	var epID uuid.UUID
	if raw := req.GetEndpointId(); raw != "" {
		parsed, err := parseUUIDField("endpoint_id", raw)
		if err != nil {
			return nil, err
		}
		epID = parsed
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	rows, err := h.svc.ListDeliveries(ctx, p.ToTxContext(traceID), epID, req.GetStatus(), req.GetLimit())
	if err != nil {
		return nil, err
	}

	items := make([]*webhookv1.WebhookDelivery, 0, len(rows))
	for _, r := range rows {
		items = append(items, deliveryToProto(r))
	}
	return &webhookv1.ListWebhookDeliveriesResponse{Items: items}, nil
}

// ReplayWebhookDelivery re-queues a failed or dead-lettered webhook delivery.
func (h *RPCHandler) ReplayWebhookDelivery(ctx context.Context, req *webhookv1.ReplayWebhookDeliveryRequest) (*webhookv1.ReplayWebhookDeliveryResponse, error) {
	if req == nil {
		return nil, errcontract.ValidationFailed("err.validation.failed")
	}
	if err := h.validator.Validate(req); err != nil {
		return nil, err
	}

	p, err := h.authorizeTenant(ctx, "core.webhook.manage", true)
	if err != nil {
		return nil, err
	}

	deliveryID, err := parseUUIDField("delivery_id", req.GetDeliveryId())
	if err != nil {
		return nil, err
	}

	traceID := obs.ResolveTraceID(obs.TraceIDFromContext(ctx), "")
	updated, err := h.svc.ReplayDelivery(ctx, p.ToTxContext(traceID), deliveryID)
	if err != nil {
		return nil, err
	}
	return &webhookv1.ReplayWebhookDeliveryResponse{Delivery: deliveryToProto(updated)}, nil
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
