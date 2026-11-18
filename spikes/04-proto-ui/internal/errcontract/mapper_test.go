package errcontract_test

import (
	"errors"
	"strings"
	"testing"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	demov1 "github.com/yggdrasil/spikes/04-proto-ui/gen/go/demo/v1"
	errv1 "github.com/yggdrasil/spikes/04-proto-ui/gen/go/ygg/err/v1"
	"github.com/yggdrasil/spikes/04-proto-ui/internal/errcontract"
)

func TestMapError_ValidationError(t *testing.T) {
	v, err := protovalidate.New()
	if err != nil {
		t.Fatalf("protovalidate.New: %v", err)
	}

	req := &demov1.CreateTicketRequest{
		Ticket: &demov1.Ticket{
			Title:          "ab",
			EstimatedHours: 0,
			EstimatedCost:  "not-a-decimal",
		},
	}

	valErr := v.Validate(req)
	if valErr == nil {
		t.Fatal("expected validation error, got nil")
	}

	cErr := errcontract.MapError(valErr, "trace-123")
	if cErr.Code() != connect.CodeInvalidArgument {
		t.Fatalf("expected CodeInvalidArgument, got %v", cErr.Code())
	}

	details := cErr.Details()
	if len(details) != 1 {
		t.Fatalf("expected 1 error detail, got %d", len(details))
	}

	msg, err := connectproto.UnmarshalErrorDetail(details[0])
	if err != nil {
		t.Fatalf("UnmarshalErrorDetail: %v", err)
	}
	detail, ok := msg.(*errv1.ErrorDetail)
	if !ok {
		t.Fatalf("expected *errv1.ErrorDetail, got %T", msg)
	}

	if detail.GetCode() != "VALIDATION_FAILED" || detail.GetTraceId() != "trace-123" {
		t.Errorf("unexpected detail header: %+v", detail)
	}

	gotFields := make(map[string]string)
	for _, fe := range detail.GetFieldErrors() {
		gotFields[fe.GetField()] = fe.GetCode()
		if strings.HasPrefix(fe.GetField(), "ticket.") {
			t.Errorf("expected ticket. prefix stripped, got %q", fe.GetField())
		}
	}

	for _, want := range []string{"title", "priority", "estimated_hours", "estimated_cost", "due_at"} {
		if _, ok := gotFields[want]; !ok {
			t.Errorf("expected field error for %q, got %v", want, gotFields)
		}
	}
}

func TestMapError_InternalErrorDoesNotLeak(t *testing.T) {
	rawErr := errors.New(`pq: relation "core.secret_keys" does not exist at /app/db.go:42`)
	cErr := errcontract.MapError(rawErr, "trace-999")

	if cErr.Code() != connect.CodeInternal {
		t.Fatalf("expected CodeInternal, got %v", cErr.Code())
	}
	if strings.Contains(cErr.Message(), "pq:") || strings.Contains(cErr.Message(), "secret_keys") {
		t.Fatalf("internal error leaked into Connect message: %q", cErr.Message())
	}

	details := cErr.Details()
	if len(details) != 1 {
		t.Fatalf("expected 1 error detail, got %d", len(details))
	}
	msg, err := connectproto.UnmarshalErrorDetail(details[0])
	if err != nil {
		t.Fatalf("UnmarshalErrorDetail: %v", err)
	}
	detail := msg.(*errv1.ErrorDetail)
	if detail.GetCode() != "INTERNAL_ERROR" || detail.GetTraceId() != "trace-999" || !detail.GetRetryable() {
		t.Errorf("unexpected internal detail: %+v", detail)
	}
	if len(detail.GetFieldErrors()) != 0 {
		t.Errorf("expected no field errors on internal error, got %d", len(detail.GetFieldErrors()))
	}
}
