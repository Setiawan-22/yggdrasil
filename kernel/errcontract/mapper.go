package errcontract

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime/debug"
	"strconv"
	"strings"

	"buf.build/gen/go/bufbuild/protovalidate/protocolbuffers/go/buf/validate"
	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	errv1 "github.com/Setiawan-22/yggdrasil/gen/go/ygg/err/v1"
	"github.com/Setiawan-22/yggdrasil/kernel/obs"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"google.golang.org/protobuf/reflect/protoreflect"
	"google.golang.org/protobuf/types/descriptorpb"
)

// NewInterceptor returns a ConnectRPC ServerInterceptor that recovers handler
// panics (logging stack traces internally) and normalizes all errors via ToConnectError.
func NewInterceptor(logger *slog.Logger) connect.ServerInterceptor {
	log := ensureLogger(logger)
	return func(next connect.ServerFunc) connect.ServerFunc {
		return func(ctx context.Context, spec connect.Spec, stream connect.ServerStream) (retErr error) {
			defer func() {
				if r := recover(); r != nil {
					traceID := obs.TraceIDFromContext(ctx)
					log.ErrorContext(ctx, "rpc handler panicked",
						"trace_id", traceID,
						"procedure", spec.Procedure,
						"panic", fmt.Sprint(r),
						"stack", string(debug.Stack()),
					)
					retErr = buildConnectError(ctx, connect.CodeInternal, "internal error", &errv1.ErrorDetail{
						Code:      "INTERNAL_ERROR",
						I18NKey:   "err.system.internal",
						TraceId:   traceID,
						Retryable: false,
					}, log)
				}
			}()

			err := next(ctx, spec, stream)
			if err == nil {
				return nil
			}
			return ToConnectError(ctx, err, log)
		}
	}
}

// ToConnectError translates domain, protovalidate, PostgreSQL, or unexpected errors
// into a ConnectRPC *connect.Error carrying ygg.err.v1.ErrorDetail. Raw SQL, table
// or constraint names, and stack traces are never exposed to clients.
func ToConnectError(ctx context.Context, err error, logger *slog.Logger) *connect.Error {
	if err == nil {
		return nil
	}
	log := ensureLogger(logger)
	traceID := obs.TraceIDFromContext(ctx)

	var contractErr *Error
	if errors.As(err, &contractErr) {
		return mapContractError(ctx, contractErr, err, traceID, log)
	}

	var valErr *protovalidate.ValidationError
	if errors.As(err, &valErr) {
		return mapValidationError(ctx, valErr, traceID, log)
	}

	if errors.Is(err, pgx.ErrNoRows) {
		return buildConnectError(ctx, connect.CodeNotFound, "not found", &errv1.ErrorDetail{
			Code:      "NOT_FOUND",
			I18NKey:   "err.resource.not_found",
			TraceId:   traceID,
			Retryable: false,
		}, log)
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return mapPgError(ctx, pgErr, err, traceID, log)
	}

	var cErr *connect.Error
	if errors.As(err, &cErr) {
		return normalizeRawConnectError(ctx, cErr, traceID, log)
	}

	log.ErrorContext(ctx, "internal error",
		"trace_id", traceID,
		"error", err,
	)
	return buildConnectError(ctx, connect.CodeInternal, "internal error", &errv1.ErrorDetail{
		Code:      "INTERNAL_ERROR",
		I18NKey:   "err.system.internal",
		TraceId:   traceID,
		Retryable: false,
	}, log)
}

func mapContractError(ctx context.Context, ce *Error, fullErr error, traceID string, log *slog.Logger) *connect.Error {
	connectCode := ce.ConnectCode
	if connectCode == 0 {
		connectCode = connect.CodeInternal
	}
	code := defaultString(ce.Code, "INTERNAL_ERROR")
	i18nKey := defaultString(ce.I18nKey, "err.system.internal")

	if connectCode == connect.CodeInternal || code == "INTERNAL_ERROR" {
		log.ErrorContext(ctx, "internal contract error",
			"trace_id", traceID,
			"code", code,
			"error", fullErr,
		)
	}

	detail := &errv1.ErrorDetail{
		Code:        code,
		I18NKey:     i18nKey,
		Params:      ce.Params,
		FieldErrors: ce.FieldErrors,
		TraceId:     traceID,
		Retryable:   ce.Retryable,
	}
	return buildConnectError(ctx, connectCode, safeClientMessage(code), detail, log)
}

func mapValidationError(ctx context.Context, valErr *protovalidate.ValidationError, traceID string, log *slog.Logger) *connect.Error {
	stripWrapper, wrapperName := resolveWrapperPrefix(ctx, valErr)
	fieldErrors := make([]*errv1.FieldErrorInfo, 0, len(valErr.Violations))

	for _, v := range valErr.Violations {
		field := formatViolationFieldPath(v, stripWrapper, wrapperName)
		ruleID := v.Proto.GetRuleId()
		i18nKey := "err.validation.failed"
		if ruleID != "" {
			i18nKey = "err.validation." + ruleID
		} else {
			ruleID = "VALIDATION_RULE"
		}
		fieldErrors = append(fieldErrors, &errv1.FieldErrorInfo{
			Field:   field,
			Code:    ruleID,
			I18NKey: i18nKey,
			Params: map[string]string{
				"field": field,
				"rule":  ruleID,
			},
			Message: v.Proto.GetMessage(),
		})
	}

	detail := &errv1.ErrorDetail{
		Code:    "VALIDATION_FAILED",
		I18NKey: "err.validation.failed",
		Params: map[string]string{
			"count": strconv.Itoa(len(fieldErrors)),
		},
		FieldErrors: fieldErrors,
		TraceId:     traceID,
		Retryable:   false,
	}
	return buildConnectError(ctx, connect.CodeInvalidArgument, "validation failed", detail, log)
}

// resolveWrapperPrefix detects a single top-level request message wrapper (e.g.
// CreateTicketRequest.ticket -> title) generically without hardcoding field names.
// When CallInfo provides the RPC input descriptor, it strips only if the input
// message has a single non-well-known singular message field.
func resolveWrapperPrefix(ctx context.Context, valErr *protovalidate.ValidationError) (bool, string) {
	if callInfo, ok := connect.CallInfoForServerContext(ctx); ok {
		if md, ok := callInfo.Spec.Schema.(protoreflect.MethodDescriptor); ok {
			return findSingleWrapperInDescriptor(md.Input())
		}
	}

	// Fallback when invoked outside a Connect server call: check whether all
	// multi-element message roots in the violations share one non-subscripted wrapper.
	var commonRoot string
	for _, v := range valErr.Violations {
		elems := v.Proto.GetField().GetElements()
		if len(elems) <= 1 {
			continue
		}
		e0 := elems[0]
		if e0.HasSubscript() || e0.GetFieldType() != descriptorpb.FieldDescriptorProto_TYPE_MESSAGE {
			return false, ""
		}
		name := e0.GetFieldName()
		if commonRoot == "" {
			commonRoot = name
		} else if commonRoot != name {
			return false, ""
		}
	}
	return commonRoot != "", commonRoot
}

func findSingleWrapperInDescriptor(input protoreflect.MessageDescriptor) (bool, string) {
	if input == nil {
		return false, ""
	}
	var wrapper string
	fields := input.Fields()
	for i := 0; i < fields.Len(); i++ {
		fd := fields.Get(i)
		if fd.Kind() != protoreflect.MessageKind || fd.IsList() || fd.IsMap() {
			continue
		}
		if strings.HasPrefix(string(fd.Message().FullName()), "google.protobuf.") {
			continue
		}
		if wrapper != "" {
			// Multiple singular message fields exist; preserve full dotted paths to avoid collisions.
			return false, ""
		}
		wrapper = string(fd.Name())
	}
	return wrapper != "", wrapper
}

func formatViolationFieldPath(v *protovalidate.Violation, stripWrapper bool, wrapperName string) string {
	fp := v.Proto.GetField()
	elems := fp.GetElements()
	if stripWrapper && len(elems) > 1 {
		e0 := elems[0]
		if !e0.HasSubscript() && e0.GetFieldName() == wrapperName {
			return protovalidate.FieldPathString(&validate.FieldPath{Elements: elems[1:]})
		}
	}
	return protovalidate.FieldPathString(fp)
}

func mapPgError(ctx context.Context, pgErr *pgconn.PgError, fullErr error, traceID string, log *slog.Logger) *connect.Error {
	switch pgErr.Code {
	case "23505":
		return buildConnectError(ctx, connect.CodeAlreadyExists, "already exists", &errv1.ErrorDetail{
			Code:        "ALREADY_EXISTS",
			I18NKey:     "err.resource.already_exists",
			FieldErrors: lookupConstraintFieldErrors(pgErr.ConstraintName, "ALREADY_EXISTS", "err.resource.already_exists"),
			TraceId:     traceID,
			Retryable:   false,
		}, log)

	case "23503":
		return buildConnectError(ctx, connect.CodeFailedPrecondition, "reference in use", &errv1.ErrorDetail{
			Code:        "REFERENCE_IN_USE",
			I18NKey:     "err.integrity.reference_in_use",
			FieldErrors: lookupConstraintFieldErrors(pgErr.ConstraintName, "REFERENCE_IN_USE", "err.integrity.reference_in_use"),
			TraceId:     traceID,
			Retryable:   false,
		}, log)

	case "42501":
		log.WarnContext(ctx, "database permission/RLS violation",
			"trace_id", traceID,
			"pg_code", pgErr.Code,
		)
		return buildConnectError(ctx, connect.CodePermissionDenied, "permission denied", &errv1.ErrorDetail{
			Code:      "PERMISSION_DENIED",
			I18NKey:   "err.iam.permission_denied",
			TraceId:   traceID,
			Retryable: false,
		}, log)

	case "40001", "40P01":
		log.WarnContext(ctx, "transient database concurrency conflict",
			"trace_id", traceID,
			"pg_code", pgErr.Code,
		)
		return buildConnectError(ctx, connect.CodeUnavailable, "service unavailable", &errv1.ErrorDetail{
			Code:      "SERVICE_UNAVAILABLE",
			I18NKey:   "err.resiliency.unavailable",
			TraceId:   traceID,
			Retryable: true,
		}, log)

	case "25P02":
		log.ErrorContext(ctx, "aborted sql transaction state",
			"trace_id", traceID,
			"pg_code", pgErr.Code,
			"error", fullErr,
		)
		return buildConnectError(ctx, connect.CodeInternal, "internal error", &errv1.ErrorDetail{
			Code:      "INTERNAL_ERROR",
			I18NKey:   "err.system.internal",
			TraceId:   traceID,
			Retryable: false,
		}, log)

	default:
		log.ErrorContext(ctx, "database error",
			"trace_id", traceID,
			"pg_code", pgErr.Code,
			"error", fullErr,
		)
		return buildConnectError(ctx, connect.CodeInternal, "internal error", &errv1.ErrorDetail{
			Code:      "INTERNAL_ERROR",
			I18NKey:   "err.system.internal",
			TraceId:   traceID,
			Retryable: false,
		}, log)
	}
}

func lookupConstraintFieldErrors(constraintName, defaultCode, defaultI18nKey string) []*errv1.FieldErrorInfo {
	m, ok := lookupConstraint(constraintName)
	if !ok {
		return nil
	}
	return []*errv1.FieldErrorInfo{{
		Field:   m.Field,
		Code:    defaultString(m.Code, defaultCode),
		I18NKey: defaultString(m.I18nKey, defaultI18nKey),
	}}
}

func normalizeRawConnectError(ctx context.Context, cErr *connect.Error, traceID string, log *slog.Logger) *connect.Error {
	for _, d := range cErr.Details() {
		if msg, err := connectproto.UnmarshalErrorDetail(d); err == nil {
			if _, ok := msg.(*errv1.ErrorDetail); ok {
				return cErr
			}
		}
	}

	code := cErr.Code()
	var detailCode, i18nKey string
	var retryable bool
	switch code {
	case connect.CodeInvalidArgument:
		detailCode, i18nKey = "VALIDATION_FAILED", "err.validation.failed"
	case connect.CodeUnauthenticated:
		detailCode, i18nKey = "UNAUTHENTICATED", "err.iam.unauthenticated"
	case connect.CodePermissionDenied:
		detailCode, i18nKey = "PERMISSION_DENIED", "err.iam.permission_denied"
	case connect.CodeNotFound:
		detailCode, i18nKey = "NOT_FOUND", "err.resource.not_found"
	case connect.CodeAlreadyExists:
		detailCode, i18nKey = "ALREADY_EXISTS", "err.resource.already_exists"
	case connect.CodeResourceExhausted:
		detailCode, i18nKey, retryable = "RATE_LIMITED", "err.resiliency.rate_limited", true
	case connect.CodeUnavailable:
		detailCode, i18nKey, retryable = "SERVICE_UNAVAILABLE", "err.resiliency.unavailable", true
	default:
		log.ErrorContext(ctx, "internal connect error",
			"trace_id", traceID,
			"connect_code", code.String(),
			"error", cErr,
		)
		code = connect.CodeInternal
		detailCode, i18nKey = "INTERNAL_ERROR", "err.system.internal"
	}

	return buildConnectError(ctx, code, safeClientMessage(detailCode), &errv1.ErrorDetail{
		Code:      detailCode,
		I18NKey:   i18nKey,
		TraceId:   traceID,
		Retryable: retryable,
	}, log)
}

func buildConnectError(ctx context.Context, code connect.Code, message string, detail *errv1.ErrorDetail, log *slog.Logger) *connect.Error {
	cErr := connect.NewError(code, message)
	packed, packErr := connectproto.NewErrorDetail(detail)
	if packErr != nil {
		log.ErrorContext(ctx, "failed to pack error detail",
			"trace_id", detail.GetTraceId(),
			"code", detail.GetCode(),
			"error", packErr,
		)
		return cErr
	}
	// connect.Error.WithDetail returns a cloned *Error; reassignment is mandatory.
	cErr = cErr.WithDetail(packed)
	return cErr
}

func safeClientMessage(code string) string {
	switch code {
	case "VALIDATION_FAILED":
		return "validation failed"
	case "UNAUTHENTICATED":
		return "unauthenticated"
	case "PERMISSION_DENIED":
		return "permission denied"
	case "NOT_FOUND":
		return "not found"
	case "ALREADY_EXISTS":
		return "already exists"
	case "VERSION_CONFLICT":
		return "version conflict"
	case "REFERENCE_IN_USE":
		return "reference in use"
	case "INVALID_STATE_TRANSITION":
		return "invalid state transition"
	case "RATE_LIMITED":
		return "rate limited"
	case "SERVICE_UNAVAILABLE":
		return "service unavailable"
	default:
		return "internal error"
	}
}

func ensureLogger(logger *slog.Logger) *slog.Logger {
	if logger == nil {
		return obs.NewLogger(nil, slog.LevelInfo)
	}
	return logger
}
