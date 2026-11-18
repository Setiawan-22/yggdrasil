package ticket_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	demov1 "github.com/yggdrasil/spikes/04-proto-ui/gen/go/demo/v1"
	"github.com/yggdrasil/spikes/04-proto-ui/gen/go/demo/v1/demov1connect"
	errv1 "github.com/yggdrasil/spikes/04-proto-ui/gen/go/ygg/err/v1"
	"github.com/yggdrasil/spikes/04-proto-ui/internal/ticket"
	"google.golang.org/protobuf/types/known/timestamppb"
)

func newTestServer(t *testing.T) (demov1connect.TicketServiceClient, *bytes.Buffer) {
	t.Helper()
	var logBuf bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&logBuf, nil))
	svc, err := ticket.NewService(nil, logger)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	srv := connect.NewServer()
	demov1connect.RegisterTicketServiceHandler(srv, svc)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, srv)

	ts := httptest.NewServer(mux)
	t.Cleanup(ts.Close)

	client := demov1connect.NewTicketServiceClient(connect.NewClient(connecthttp.NewTransport(ts.Client(), ts.URL)))
	return client, &logBuf
}

func TestTicketService_GetTicketSchema(t *testing.T) {
	client, logBuf := newTestServer(t)
	ctx := ticket.WithRequestMeta(context.Background(), ticket.RequestMeta{
		TraceID:  "trc-schema-1",
		TenantID: "t-acme",
		UserID:   "u-alice",
	})

	resp, err := client.GetTicketSchema(ctx, &demov1.GetTicketSchemaRequest{})
	if err != nil {
		t.Fatalf("GetTicketSchema: %v", err)
	}
	if len(resp.GetSchema().GetFields()) != 8 {
		t.Fatalf("expected 8 schema fields, got %d", len(resp.GetSchema().GetFields()))
	}
	if !strings.Contains(logBuf.String(), `"trace_id"`) {
		t.Errorf("expected structured JSON log to include trace_id, got %s", logBuf.String())
	}
}

func TestTicketService_CreateTicket_Valid(t *testing.T) {
	client, logBuf := newTestServer(t)

	resp, err := client.CreateTicket(context.Background(), &demov1.CreateTicketRequest{
		Ticket: &demov1.Ticket{
			Title:          "Printer offline on Floor 3",
			Description:    "Network printer is unreachable since 09:00 UTC.",
			Priority:       demov1.TicketPriority_TICKET_PRIORITY_HIGH,
			IsEscalated:    true,
			EstimatedHours: 4,
			EstimatedCost:  "125.50",
			DueAt:          timestamppb.New(time.Now().Add(24 * time.Hour)),
		},
	})
	if err != nil {
		t.Fatalf("CreateTicket valid: %v", err)
	}
	if resp.GetTicket().GetId() == "" {
		t.Error("expected server-assigned ticket id")
	}
	if resp.GetTraceId() == "" {
		t.Error("expected trace_id in response")
	}
	if strings.Contains(logBuf.String(), "Printer offline on Floor 3") {
		t.Error("structured log must not contain ticket title/PII content")
	}
}

func TestTicketService_CreateTicket_InvalidReturnsErrorDetail(t *testing.T) {
	client, _ := newTestServer(t)

	_, err := client.CreateTicket(context.Background(), &demov1.CreateTicketRequest{
		Ticket: &demov1.Ticket{
			Title:          "x",
			EstimatedHours: 0,
			EstimatedCost:  "invalid",
		},
	})
	if err == nil {
		t.Fatal("expected error for invalid ticket, got nil")
	}

	var cErr *connect.Error
	if !errors.As(err, &cErr) {
		t.Fatalf("expected *connect.Error, got %T", err)
	}
	if cErr.Code() != connect.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument, got %v", cErr.Code())
	}

	details := cErr.Details()
	if len(details) != 1 {
		t.Fatalf("expected 1 ErrorDetail over the wire, got %d", len(details))
	}
	msg, decErr := connectproto.UnmarshalErrorDetail(details[0])
	if decErr != nil {
		t.Fatalf("decode error detail: %v", decErr)
	}
	detail, ok := msg.(*errv1.ErrorDetail)
	if !ok {
		t.Fatalf("expected *errv1.ErrorDetail, got %T", msg)
	}
	if detail.GetCode() != "VALIDATION_FAILED" || detail.GetTraceId() == "" {
		t.Errorf("unexpected detail: %+v", detail)
	}
	if len(detail.GetFieldErrors()) < 4 {
		t.Errorf("expected multiple field_errors, got %v", detail.GetFieldErrors())
	}
}

func TestTicketService_CreateTicket_NilRequest(t *testing.T) {
	svc, err := ticket.NewService(nil, nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	_, err = svc.CreateTicket(context.Background(), nil)
	if err == nil {
		t.Fatal("expected error for nil CreateTicketRequest, got nil")
	}

	var cErr *connect.Error
	if !errors.As(err, &cErr) {
		t.Fatalf("expected *connect.Error, got %T", err)
	}
	if cErr.Code() != connect.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument for nil request, got %v", cErr.Code())
	}
}

func TestTicketService_GetTicketSchema_ReturnsClone(t *testing.T) {
	svc, err := ticket.NewService(nil, nil)
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}

	first, err := svc.GetTicketSchema(context.Background(), &demov1.GetTicketSchemaRequest{})
	if err != nil {
		t.Fatalf("first GetTicketSchema: %v", err)
	}
	first.GetSchema().Name = "mutated.name"

	second, err := svc.GetTicketSchema(context.Background(), &demov1.GetTicketSchemaRequest{})
	if err != nil {
		t.Fatalf("second GetTicketSchema: %v", err)
	}
	if second.GetSchema().GetName() != "demo.v1.Ticket" {
		t.Fatalf("expected unmutated cached schema name demo.v1.Ticket, got %q", second.GetSchema().GetName())
	}
}
