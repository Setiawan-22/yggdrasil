package errcontract_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connecthttp"
	"connectrpc.com/connect/v2/connectproto"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	iamv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1"
	"github.com/Setiawan-22/yggdrasil/gen/go/ygg/iam/v1/iamv1connect"
	queryv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/query/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/errcontract"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protodesc"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
	"google.golang.org/protobuf/types/dynamicpb"
)

func unmarshalDetail(t *testing.T, cErr *connect.Error) *errv1.ErrorDetail {
	t.Helper()
	if cErr == nil {
		t.Fatal("expected non-nil *connect.Error")
	}
	details := cErr.Details()
	if len(details) != 1 {
		t.Fatalf("expected 1 error detail, got %d (err=%v)", len(details), cErr)
	}
	msg, err := connectproto.UnmarshalErrorDetail(details[0])
	if err != nil {
		t.Fatalf("UnmarshalErrorDetail: %v", err)
	}
	detail, ok := msg.(*errv1.ErrorDetail)
	if !ok {
		t.Fatalf("expected *errv1.ErrorDetail, got %T", msg)
	}
	return detail
}

func TestErrorConstructorsAndUnwrap(t *testing.T) {
	cause := errors.New("root db cause")
	ctx := obs.WithTraceID(context.Background(), "tr-ctor-1")

	cases := []struct {
		name        string
		err         *errcontract.Error
		wantConnect connect.Code
		wantCode    string
		wantKey     string
		wantRetry   bool
	}{
		{"ValidationFailed", errcontract.ValidationFailed("", &errv1.FieldErrorInfo{Field: "email", Code: "INVALID"}), connect.CodeInvalidArgument, "VALIDATION_FAILED", "err.validation.failed", false},
		{"Unauthenticated", errcontract.Unauthenticated(""), connect.CodeUnauthenticated, "UNAUTHENTICATED", "err.iam.unauthenticated", false},
		{"PermissionDenied", errcontract.PermissionDenied("err.iam.permission_denied"), connect.CodePermissionDenied, "PERMISSION_DENIED", "err.iam.permission_denied", false},
		{"NotFound", errcontract.NotFound(""), connect.CodeNotFound, "NOT_FOUND", "err.resource.not_found", false},
		{"AlreadyExists", errcontract.AlreadyExists(""), connect.CodeAlreadyExists, "ALREADY_EXISTS", "err.resource.already_exists", false},
		{"VersionConflict", errcontract.VersionConflict(""), connect.CodeFailedPrecondition, "VERSION_CONFLICT", "err.concurrency.version_conflict", false},
		{"ReferenceInUse", errcontract.ReferenceInUse(""), connect.CodeFailedPrecondition, "REFERENCE_IN_USE", "err.integrity.reference_in_use", false},
		{"InvalidStateTransition", errcontract.InvalidStateTransition(""), connect.CodeFailedPrecondition, "INVALID_STATE_TRANSITION", "err.workflow.invalid_transition", false},
		{"ServiceUnavailable", errcontract.ServiceUnavailable(""), connect.CodeUnavailable, "SERVICE_UNAVAILABLE", "err.resiliency.unavailable", true},
		{"Internal", errcontract.Internal(cause), connect.CodeInternal, "INTERNAL_ERROR", "err.system.internal", false},
	}

	var logBuf bytes.Buffer
	logger := obs.NewLogger(&logBuf, slog.LevelInfo)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cErr := errcontract.ToConnectError(ctx, tc.err, logger)
			if cErr.Code() != tc.wantConnect {
				t.Fatalf("Code() = %v, want %v", cErr.Code(), tc.wantConnect)
			}
			if strings.Contains(cErr.Message(), "root db cause") {
				t.Fatalf("raw cause leaked to connect message: %q", cErr.Message())
			}
			detail := unmarshalDetail(t, cErr)
			if detail.GetCode() != tc.wantCode || detail.GetI18NKey() != tc.wantKey || detail.GetRetryable() != tc.wantRetry || detail.GetTraceId() != "tr-ctor-1" {
				t.Fatalf("unexpected ErrorDetail: %+v", detail)
			}
		})
	}

	if !errors.Is(errcontract.Internal(cause), cause) {
		t.Fatal("Internal(cause) did not unwrap to cause")
	}
}

func TestToConnectError_ProtovalidateFlatAndRepeated(t *testing.T) {
	v, err := protovalidate.New()
	if err != nil {
		t.Fatalf("protovalidate.New: %v", err)
	}
	ctx := obs.WithTraceID(context.Background(), "tr-pv-flat")
	logger := obs.NewLogger(&bytes.Buffer{}, slog.LevelInfo)

	// 1. Flat request keeps top-level scalar field names intact.
	req := &iamv1.LoginRequest{Email: "not-an-email", Password: "123"}
	valErr := v.Validate(req)
	if valErr == nil {
		t.Fatal("expected LoginRequest validation error")
	}
	cErr := errcontract.ToConnectError(ctx, valErr, logger)
	if cErr.Code() != connect.CodeInvalidArgument {
		t.Fatalf("Code = %v, want InvalidArgument", cErr.Code())
	}
	detail := unmarshalDetail(t, cErr)
	got := make(map[string]bool)
	for _, fe := range detail.GetFieldErrors() {
		got[fe.GetField()] = true
	}
	if !got["email"] || !got["password"] {
		t.Fatalf("expected email and password field errors, got %+v", detail.GetFieldErrors())
	}

	// 2. Repeated message field keeps subscripted path filters[0].field (never stripped).
	qReq := &queryv1.QueryRequest{
		Filters: []*queryv1.FilterClause{{Field: "INVALID FIELD!", Operator: queryv1.FilterOperator_FILTER_OPERATOR_UNSPECIFIED}},
	}
	qErr := v.Validate(qReq)
	if qErr == nil {
		t.Fatal("expected QueryRequest validation error")
	}
	qDetail := unmarshalDetail(t, errcontract.ToConnectError(ctx, qErr, logger))
	foundSubscript := false
	for _, fe := range qDetail.GetFieldErrors() {
		if fe.GetField() == "filters[0].field" {
			foundSubscript = true
		}
	}
	if !foundSubscript {
		t.Fatalf("expected filters[0].field to remain unstripped, got %+v", qDetail.GetFieldErrors())
	}
}

func buildDynamicValidationDescriptors(t *testing.T) (protoreflect.MessageDescriptor, protoreflect.MessageDescriptor, protoreflect.MethodDescriptor, protoreflect.MethodDescriptor) {
	t.Helper()

	minLen := uint64(3)
	strRule := &validate.FieldRules{
		Type: &validate.FieldRules_String_{
			String_: &validate.StringRules{MinLen: &minLen},
		},
	}
	strOpts := &descriptorpb.FieldOptions{}
	proto.SetExtension(strOpts, validate.E_Field, strRule)

	reqRule := &validate.FieldRules{Required: proto.Bool(true)}
	reqOpts := &descriptorpb.FieldOptions{}
	proto.SetExtension(reqOpts, validate.E_Field, reqRule)

	fdp := &descriptorpb.FileDescriptorProto{
		Name:    proto.String("test/dynamic/v1/order.proto"),
		Package: proto.String("test.dynamic.v1"),
		Syntax:  proto.String("proto3"),
		Dependency: []string{
			validate.File_buf_validate_validate_proto.Path(),
		},
		MessageType: []*descriptorpb.DescriptorProto{
			{
				Name: proto.String("Address"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("city"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("city"),
						Options:  strOpts,
					},
				},
			},
			{
				Name: proto.String("Order"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("code"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("code"),
						Options:  strOpts,
					},
					{
						Name:     proto.String("shipping_address"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".test.dynamic.v1.Address"),
						JsonName: proto.String("shippingAddress"),
					},
				},
			},
			{
				Name: proto.String("CreateOrderRequest"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("request_id"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_STRING.Enum(),
						JsonName: proto.String("requestId"),
					},
					{
						Name:     proto.String("order"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".test.dynamic.v1.Order"),
						JsonName: proto.String("order"),
						Options:  reqOpts,
					},
				},
			},
			{
				Name: proto.String("CreateTwoPartRequest"),
				Field: []*descriptorpb.FieldDescriptorProto{
					{
						Name:     proto.String("billing"),
						Number:   proto.Int32(1),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".test.dynamic.v1.Address"),
						JsonName: proto.String("billing"),
					},
					{
						Name:     proto.String("shipping"),
						Number:   proto.Int32(2),
						Label:    descriptorpb.FieldDescriptorProto_LABEL_OPTIONAL.Enum(),
						Type:     descriptorpb.FieldDescriptorProto_TYPE_MESSAGE.Enum(),
						TypeName: proto.String(".test.dynamic.v1.Address"),
						JsonName: proto.String("shipping"),
					},
				},
			},
		},
		Service: []*descriptorpb.ServiceDescriptorProto{
			{
				Name: proto.String("OrderService"),
				Method: []*descriptorpb.MethodDescriptorProto{
					{
						Name:       proto.String("CreateOrder"),
						InputType:  proto.String(".test.dynamic.v1.CreateOrderRequest"),
						OutputType: proto.String(".test.dynamic.v1.Order"),
					},
					{
						Name:       proto.String("CreateTwoPart"),
						InputType:  proto.String(".test.dynamic.v1.CreateTwoPartRequest"),
						OutputType: proto.String(".test.dynamic.v1.Order"),
					},
				},
			},
		},
	}

	fds := &descriptorpb.FileDescriptorSet{}
	seen := make(map[string]bool)
	var addDeps func(protoreflect.FileDescriptor)
	addDeps = func(fd protoreflect.FileDescriptor) {
		if seen[fd.Path()] {
			return
		}
		seen[fd.Path()] = true
		imports := fd.Imports()
		for i := 0; i < imports.Len(); i++ {
			addDeps(imports.Get(i).FileDescriptor)
		}
		fds.File = append(fds.File, protodesc.ToFileDescriptorProto(fd))
	}
	addDeps(validate.File_buf_validate_validate_proto)
	addDeps(descriptorpb.File_google_protobuf_descriptor_proto)
	fds.File = append(fds.File, fdp)

	files, err := protodesc.NewFiles(fds)
	if err != nil {
		t.Fatalf("protodesc.NewFiles: %v", err)
	}
	fd, err := files.FindFileByPath("test/dynamic/v1/order.proto")
	if err != nil {
		t.Fatalf("FindFileByPath: %v", err)
	}
	return fd.Messages().ByName("CreateOrderRequest"),
		fd.Messages().ByName("CreateTwoPartRequest"),
		fd.Services().ByName("OrderService").Methods().ByName("CreateOrder"),
		fd.Services().ByName("OrderService").Methods().ByName("CreateTwoPart")
}

func TestToConnectError_GenericWrapperStripping(t *testing.T) {
	singleReqDesc, multiReqDesc, singleMethodDesc, multiMethodDesc := buildDynamicValidationDescriptors(t)
	v, err := protovalidate.New(protovalidate.WithMessageDescriptors(singleReqDesc, multiReqDesc))
	if err != nil {
		t.Fatalf("protovalidate.New: %v", err)
	}
	logger := obs.NewLogger(&bytes.Buffer{}, slog.LevelInfo)
	ctx := obs.WithTraceID(context.Background(), "tr-wrapper-1")

	// 1. Single top-level wrapper "order" (NOT hardcoded "ticket") strips "order." prefix generically,
	//    preserving nested path "shipping_address.city".
	orderDesc := singleReqDesc.Fields().ByName("order").Message()
	addrDesc := orderDesc.Fields().ByName("shipping_address").Message()

	addrMsg := dynamicpb.NewMessage(addrDesc)
	addrMsg.Set(addrDesc.Fields().ByName("city"), protoreflect.ValueOfString("A"))

	orderMsg := dynamicpb.NewMessage(orderDesc)
	orderMsg.Set(orderDesc.Fields().ByName("code"), protoreflect.ValueOfString("X"))
	orderMsg.Set(orderDesc.Fields().ByName("shipping_address"), protoreflect.ValueOfMessage(addrMsg))

	reqMsg := dynamicpb.NewMessage(singleReqDesc)
	reqMsg.Set(singleReqDesc.Fields().ByName("order"), protoreflect.ValueOfMessage(orderMsg))

	valErr := v.Validate(reqMsg)
	if valErr == nil {
		t.Fatal("expected validation error for wrapped Order")
	}
	detail := unmarshalDetail(t, errcontract.ToConnectError(ctx, valErr, logger))
	fields := make(map[string]bool)
	for _, fe := range detail.GetFieldErrors() {
		if strings.HasPrefix(fe.GetField(), "order.") {
			t.Fatalf("wrapper prefix order. was not stripped: %q", fe.GetField())
		}
		fields[fe.GetField()] = true
	}
	if !fields["code"] || !fields["shipping_address.city"] {
		t.Fatalf("expected stripped fields code and shipping_address.city, got %+v", detail.GetFieldErrors())
	}

	// 2. When two singular top-level message fields exist (CreateTwoPartRequest: billing & shipping),
	//    descriptor inspection keeps full "billing.city" and "shipping.city" even if only one fails.
	multiMsg := dynamicpb.NewMessage(multiReqDesc)
	badBill := dynamicpb.NewMessage(addrDesc)
	badBill.Set(addrDesc.Fields().ByName("city"), protoreflect.ValueOfString("X"))
	multiMsg.Set(multiReqDesc.Fields().ByName("billing"), protoreflect.ValueOfMessage(badBill))

	multiErr := v.Validate(multiMsg)
	if multiErr == nil {
		t.Fatal("expected validation error for CreateTwoPartRequest")
	}

	// 2. Run both single-wrapper and multi-message descriptors through Connect Server CallInfo
	//    so resolveWrapperPrefix inspects MethodDescriptor.Input() directly.
	srv := connect.NewServer(errcontract.NewInterceptor(logger))
	srv.Register(
		connect.Method{
			Spec: connect.Spec{
				StreamType: connect.StreamTypeUnary,
				Schema:     singleMethodDesc,
				Procedure:  "/test.dynamic.v1.OrderService/CreateOrder",
			},
			Handler: func(context.Context, connect.Spec, connect.ServerStream) error {
				return valErr
			},
		},
		connect.Method{
			Spec: connect.Spec{
				StreamType: connect.StreamTypeUnary,
				Schema:     multiMethodDesc,
				Procedure:  "/test.dynamic.v1.OrderService/CreateTwoPart",
			},
			Handler: func(context.Context, connect.Spec, connect.ServerStream) error {
				return multiErr
			},
		},
	)
	mux := http.NewServeMux()
	connecthttp.Mount(mux, srv)

	// Single wrapper via RPC: "order." stripped, "shipping_address.city" preserved.
	singleHTTPReq := httptest.NewRequest(http.MethodPost, "/test.dynamic.v1.OrderService/CreateOrder", strings.NewReader("{}"))
	singleHTTPReq.Header.Set("Content-Type", "application/json")
	singleHTTPRec := httptest.NewRecorder()
	mux.ServeHTTP(singleHTTPRec, singleHTTPReq)
	if singleHTTPRec.Code != http.StatusBadRequest {
		t.Fatalf("CreateOrder http status = %d, want 400 (body=%s)", singleHTTPRec.Code, singleHTTPRec.Body.String())
	}
	if strings.Contains(singleHTTPRec.Body.String(), `"order.`) || !strings.Contains(singleHTTPRec.Body.String(), "shipping_address.city") {
		t.Fatalf("CreateOrder wrapper stripping mismatch: %s", singleHTTPRec.Body.String())
	}

	// Two-message input descriptor via RPC: "billing.city" preserved unstripped.
	httpReq := httptest.NewRequest(http.MethodPost, "/test.dynamic.v1.OrderService/CreateTwoPart", strings.NewReader("{}"))
	httpReq.Header.Set("Content-Type", "application/json")
	httpRec := httptest.NewRecorder()
	mux.ServeHTTP(httpRec, httpReq)
	if httpRec.Code != http.StatusBadRequest {
		t.Fatalf("CreateTwoPart http status = %d, want 400 (body=%s)", httpRec.Code, httpRec.Body.String())
	}
	if !strings.Contains(httpRec.Body.String(), "billing.city") {
		t.Fatalf("expected billing.city to be preserved for multi-message input descriptor, got %s", httpRec.Body.String())
	}
}

func TestToConnectError_PostgresSQLSTATEsAndNoLeaks(t *testing.T) {
	ctx := obs.WithTraceID(context.Background(), "tr-pg-1")
	var logBuf bytes.Buffer
	logger := obs.NewLogger(&logBuf, slog.LevelInfo)

	// Verify all 10 pre-populated core.* unique constraint mappings + custom registration.
	coreConstraints := map[string]string{
		"uq_users_email_active":                  "email",
		"uq_tenants_slug_active":                 "slug",
		"uq_org_units_tenant_code_active":        "code",
		"uq_groups_tenant_code_active":           "code",
		"uq_tenant_memberships_active":           "user_id",
		"uq_roles_tenant_code_active":            "code",
		"uq_cedar_policies_tenant_policy_active": "policy_id",
		"uq_service_accounts_tenant_name_active": "name",
		"uq_outbox_tenant_idempotency":           "idempotency_key",
		"uq_files_tenant_object_key_active":      "object_key",
	}
	for cname, wantField := range coreConstraints {
		pgErr := &pgconn.PgError{
			Code:           "23505",
			ConstraintName: cname,
			TableName:      "core.secret_table",
			Detail:         "Key (secret)=(val) already exists.",
		}
		cErr := errcontract.ToConnectError(ctx, fmt.Errorf("wrap: %w", pgErr), logger)
		if cErr.Code() != connect.CodeAlreadyExists {
			t.Fatalf("%s: ConnectCode = %v, want AlreadyExists", cname, cErr.Code())
		}
		if strings.Contains(cErr.Message(), cname) || strings.Contains(cErr.Message(), "secret_table") {
			t.Fatalf("%s: leaked raw DB details in message: %q", cname, cErr.Message())
		}
		detail := unmarshalDetail(t, cErr)
		if detail.GetCode() != "ALREADY_EXISTS" || detail.GetTraceId() != "tr-pg-1" || detail.GetRetryable() {
			t.Fatalf("%s: unexpected detail: %+v", cname, detail)
		}
		if len(detail.GetFieldErrors()) != 1 || detail.GetFieldErrors()[0].GetField() != wantField {
			t.Fatalf("%s: fieldErrors=%+v, want field=%q", cname, detail.GetFieldErrors(), wantField)
		}
	}

	errcontract.RegisterConstraint("uq_custom_ticket_number", errcontract.ConstraintMapping{
		Field:   "ticket_number",
		Code:    "ALREADY_EXISTS",
		I18nKey: "err.ticket.duplicate_number",
	})
	customErr := errcontract.ToConnectError(ctx, &pgconn.PgError{Code: "23505", ConstraintName: "uq_custom_ticket_number"}, logger)
	customDetail := unmarshalDetail(t, customErr)
	if len(customDetail.GetFieldErrors()) != 1 || customDetail.GetFieldErrors()[0].GetField() != "ticket_number" {
		t.Fatalf("custom constraint mapping failed: %+v", customDetail.GetFieldErrors())
	}

	// pgx.ErrNoRows -> NOT_FOUND
	noRowsErr := errcontract.ToConnectError(ctx, fmt.Errorf("tx: %w", pgx.ErrNoRows), logger)
	if noRowsErr.Code() != connect.CodeNotFound || unmarshalDetail(t, noRowsErr).GetCode() != "NOT_FOUND" {
		t.Fatalf("pgx.ErrNoRows mapping failed: %v", noRowsErr)
	}

	// 23503 -> REFERENCE_IN_USE
	fkErr := errcontract.ToConnectError(ctx, &pgconn.PgError{Code: "23503", ConstraintName: "fk_tenant_memberships_org_unit", Detail: "Key (default_org_unit_id)=(...) is not present in table \"org_units\""}, logger)
	if fkErr.Code() != connect.CodeFailedPrecondition {
		t.Fatalf("23503 ConnectCode = %v, want FailedPrecondition", fkErr.Code())
	}
	fkDetail := unmarshalDetail(t, fkErr)
	if fkDetail.GetCode() != "REFERENCE_IN_USE" || strings.Contains(fkErr.Message(), "org_units") {
		t.Fatalf("23503 detail/leak check failed: msg=%q detail=%+v", fkErr.Message(), fkDetail)
	}

	// 42501 -> PERMISSION_DENIED
	rlsErr := errcontract.ToConnectError(ctx, &pgconn.PgError{Code: "42501", Message: "new row violates row-level security policy for table \"files\""}, logger)
	if rlsErr.Code() != connect.CodePermissionDenied || unmarshalDetail(t, rlsErr).GetCode() != "PERMISSION_DENIED" {
		t.Fatalf("42501 mapping failed: %v", rlsErr)
	}

	// 40001 / 40P01 -> SERVICE_UNAVAILABLE (retryable: true)
	for _, code := range []string{"40001", "40P01"} {
		retryErr := errcontract.ToConnectError(ctx, &pgconn.PgError{Code: code}, logger)
		detail := unmarshalDetail(t, retryErr)
		if retryErr.Code() != connect.CodeUnavailable || detail.GetCode() != "SERVICE_UNAVAILABLE" || !detail.GetRetryable() {
			t.Fatalf("%s mapping failed: code=%v detail=%+v", code, retryErr.Code(), detail)
		}
	}

	// 25P02 -> INTERNAL_ERROR (retryable: false) + logged with trace_id
	logBuf.Reset()
	abortedErr := errcontract.ToConnectError(ctx, &pgconn.PgError{Code: "25P02", Message: "current transaction is aborted, commands ignored until end of transaction block"}, logger)
	abortedDetail := unmarshalDetail(t, abortedErr)
	if abortedErr.Code() != connect.CodeInternal || abortedDetail.GetCode() != "INTERNAL_ERROR" || abortedDetail.GetRetryable() {
		t.Fatalf("25P02 mapping failed: code=%v detail=%+v", abortedErr.Code(), abortedDetail)
	}
	if strings.Contains(abortedErr.Message(), "transaction is aborted") {
		t.Fatalf("25P02 leaked SQL message: %q", abortedErr.Message())
	}
	if !strings.Contains(logBuf.String(), `"trace_id":"tr-pg-1"`) || !strings.Contains(logBuf.String(), `"pg_code":"25P02"`) {
		t.Fatalf("expected 25P02 to be logged with trace_id, got: %s", logBuf.String())
	}

	// Arbitrary raw SQL error must never leak
	logBuf.Reset()
	rawErr := errcontract.ToConnectError(ctx, errors.New(`SELECT password_hash FROM core.users WHERE id = 'abc'`), logger)
	if rawErr.Code() != connect.CodeInternal || strings.Contains(rawErr.Message(), "SELECT") || strings.Contains(rawErr.Message(), "core.users") {
		t.Fatalf("raw SQL leaked to client: %q", rawErr.Message())
	}
	if !strings.Contains(logBuf.String(), `"trace_id":"tr-pg-1"`) {
		t.Fatalf("internal error log missing trace_id: %s", logBuf.String())
	}
}

func TestInterceptor_PanicRecoveryAndConcurrentRegistry(t *testing.T) {
	var logBuf bytes.Buffer
	logger := obs.NewLogger(&logBuf, slog.LevelInfo)
	interceptor := errcontract.NewInterceptor(logger)

	// Panic recovery via AuthService ConnectRPC server endpoint over HTTP
	panicMux := http.NewServeMux()
	srv := connect.NewServer(interceptor)
	iamv1connect.RegisterAuthServiceHandler(srv, &panickingAuthHandler{})
	connecthttp.Mount(panicMux, srv)

	handler := obs.TraceMiddleware(panicMux, obs.NewLogger(&bytes.Buffer{}, slog.LevelInfo), nil)
	req := httptest.NewRequest(http.MethodPost, iamv1connect.AuthServiceMeProcedure, strings.NewReader("{}"))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(obs.TraceIDHeader, "trace-panic-77")

	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("panic HTTP status = %d, want 500 (body=%s)", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if strings.Contains(body, "kaboom secret") || strings.Contains(body, "goroutine") {
		t.Fatalf("panic message or stack trace leaked to client: %s", body)
	}
	if !strings.Contains(body, "INTERNAL_ERROR") || !strings.Contains(body, "trace-panic-77") {
		t.Fatalf("expected INTERNAL_ERROR and trace-panic-77 in client response, got: %s", body)
	}
	if !strings.Contains(logBuf.String(), `"trace_id":"trace-panic-77"`) || !strings.Contains(logBuf.String(), "kaboom secret") {
		t.Fatalf("expected panic + stack logged internally with trace_id, got: %s", logBuf.String())
	}

	// Concurrent RegisterConstraint + ToConnectError race check
	var wg sync.WaitGroup
	ctx := obs.WithTraceID(context.Background(), "tr-race")
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			cname := fmt.Sprintf("uq_race_%d", idx%4)
			errcontract.RegisterConstraint(cname, errcontract.ConstraintMapping{
				Field:   "code",
				Code:    "ALREADY_EXISTS",
				I18nKey: "err.resource.already_exists",
			})
			_ = errcontract.ToConnectError(ctx, &pgconn.PgError{Code: "23505", ConstraintName: cname}, logger)
		}(i)
	}
	wg.Wait()
}

type panickingAuthHandler struct {
	iamv1connect.UnimplementedAuthServiceHandler
}

func (p *panickingAuthHandler) Me(context.Context, *iamv1.MeRequest) (*iamv1.MeResponse, error) {
	panic("kaboom secret pointer nil at core.users")
}
