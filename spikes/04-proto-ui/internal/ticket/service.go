package ticket

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"

	"buf.build/go/protovalidate"
	demov1 "github.com/yggdrasil/spikes/04-proto-ui/gen/go/demo/v1"
	uiv1 "github.com/yggdrasil/spikes/04-proto-ui/gen/go/ygg/ui/v1"
	"github.com/yggdrasil/spikes/04-proto-ui/internal/errcontract"
	"github.com/yggdrasil/spikes/04-proto-ui/internal/uischema"
	"google.golang.org/protobuf/proto"
)

type ctxKey string

const (
	traceIDKey  ctxKey = "trace_id"
	tenantIDKey ctxKey = "tenant_id"
	userIDKey   ctxKey = "user_id"
)

// RequestMeta carries non-sensitive correlation metadata for structured logging.
type RequestMeta struct {
	TraceID  string
	TenantID string
	UserID   string
}

// WithRequestMeta attaches trace, tenant, and user correlation IDs to ctx.
func WithRequestMeta(ctx context.Context, meta RequestMeta) context.Context {
	if meta.TraceID != "" {
		ctx = context.WithValue(ctx, traceIDKey, meta.TraceID)
	}
	if meta.TenantID != "" {
		ctx = context.WithValue(ctx, tenantIDKey, meta.TenantID)
	}
	if meta.UserID != "" {
		ctx = context.WithValue(ctx, userIDKey, meta.UserID)
	}
	return ctx
}

func metaFromContext(ctx context.Context) RequestMeta {
	traceID, _ := ctx.Value(traceIDKey).(string)
	if traceID == "" {
		traceID = newHexID("trc_")
	}
	tenantID, _ := ctx.Value(tenantIDKey).(string)
	if tenantID == "" {
		tenantID = "demo-tenant"
	}
	userID, _ := ctx.Value(userIDKey).(string)
	if userID == "" {
		userID = "demo-user"
	}
	return RequestMeta{
		TraceID:  traceID,
		TenantID: tenantID,
		UserID:   userID,
	}
}

// Service implements demov1connect.TicketServiceHandler.
type Service struct {
	validator protovalidate.Validator
	logger    *slog.Logger
	schema    *uiv1.FormSchema
}

// NewService constructs a TicketService handler with compiled descriptor schema and validator.
func NewService(validator protovalidate.Validator, logger *slog.Logger) (*Service, error) {
	if validator == nil {
		var err error
		validator, err = protovalidate.New()
		if err != nil {
			return nil, fmt.Errorf("init protovalidate: %w", err)
		}
	}
	if logger == nil {
		logger = slog.Default()
	}

	schema, err := uischema.BuildFormSchema((&demov1.Ticket{}).ProtoReflect().Descriptor())
	if err != nil {
		return nil, fmt.Errorf("build ticket form schema: %w", err)
	}

	return &Service{
		validator: validator,
		logger:    logger,
		schema:    schema,
	}, nil
}

// GetTicketSchema returns the Protobuf-derived FormSchema for demo.v1.Ticket.
func (s *Service) GetTicketSchema(ctx context.Context, _ *demov1.GetTicketSchemaRequest) (*demov1.GetTicketSchemaResponse, error) {
	meta := metaFromContext(ctx)
	s.logger.InfoContext(ctx, "ticket schema requested",
		slog.String("trace_id", meta.TraceID),
		slog.String("tenant_id", meta.TenantID),
		slog.String("user_id", meta.UserID),
		slog.Int("field_count", len(s.schema.GetFields())),
	)
	return &demov1.GetTicketSchemaResponse{
		Schema: proto.CloneOf(s.schema),
	}, nil
}

// CreateTicket validates the incoming Ticket via protovalidate and returns a standardized ConnectRPC error on failure.
func (s *Service) CreateTicket(ctx context.Context, req *demov1.CreateTicketRequest) (*demov1.CreateTicketResponse, error) {
	meta := metaFromContext(ctx)

	if err := s.validator.Validate(req); err != nil {
		s.logger.WarnContext(ctx, "ticket validation failed",
			slog.String("trace_id", meta.TraceID),
			slog.String("tenant_id", meta.TenantID),
			slog.String("user_id", meta.UserID),
		)
		return nil, errcontract.MapError(err, meta.TraceID)
	}
	if req == nil || req.GetTicket() == nil {
		return nil, errcontract.MapError(errors.New("create ticket request or ticket is nil"), meta.TraceID)
	}

	// Clone the validated message so added .proto fields are preserved automatically
	// without hardcoding field-by-field copies in Go.
	created := proto.CloneOf(req.GetTicket())
	if created.GetId() == "" {
		created.Id = newHexID("tkt_")
	}

	s.logger.InfoContext(ctx, "ticket created",
		slog.String("trace_id", meta.TraceID),
		slog.String("tenant_id", meta.TenantID),
		slog.String("user_id", meta.UserID),
		slog.String("ticket_id", created.GetId()),
		slog.String("priority", created.GetPriority().String()),
	)

	return &demov1.CreateTicketResponse{
		Ticket:  created,
		TraceId: meta.TraceID,
	}, nil
}

func newHexID(prefix string) string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return prefix + "fallback"
	}
	return prefix + hex.EncodeToString(b[:])
}
