package errcontract

import (
	"errors"
	"strconv"
	"strings"

	"buf.build/go/protovalidate"
	connect "connectrpc.com/connect/v2"
	"connectrpc.com/connect/v2/connectproto"
	errv1 "github.com/yggdrasil/spikes/04-proto-ui/gen/go/ygg/err/v1"
)

// MapError translates internal or validation errors into a standardized ConnectRPC error
// carrying ygg.err.v1.ErrorDetail. Raw internal error strings are never exposed to clients.
func MapError(err error, traceID string) *connect.Error {
	if err == nil {
		return nil
	}

	var valErr *protovalidate.ValidationError
	if errors.As(err, &valErr) {
		fieldErrors := make([]*errv1.FieldError, 0, len(valErr.Violations))
		for _, v := range valErr.Violations {
			rawPath := protovalidate.FieldPathString(v.Proto.GetField())
			field := strings.TrimPrefix(rawPath, "ticket.")
			ruleID := v.Proto.GetRuleId()
			fieldErrors = append(fieldErrors, &errv1.FieldError{
				Field:   field,
				Code:    ruleID,
				I18NKey: "errors.validation." + ruleID,
				Params: map[string]string{
					"field": field,
					"rule":  ruleID,
				},
				Message: v.Proto.GetMessage(),
			})
		}

		detail := &errv1.ErrorDetail{
			Code:    "VALIDATION_FAILED",
			I18NKey: "errors.validation.failed",
			Params: map[string]string{
				"count": strconv.Itoa(len(fieldErrors)),
			},
			FieldErrors: fieldErrors,
			TraceId:     traceID,
			Retryable:   false,
		}
		cErr := connect.NewError(connect.CodeInvalidArgument, "validation failed")
		if packed, packErr := connectproto.NewErrorDetail(detail); packErr == nil {
			// connect.Error.WithDetail returns a cloned *Error; reassignment is mandatory.
			cErr = cErr.WithDetail(packed)
		}
		return cErr
	}

	detail := &errv1.ErrorDetail{
		Code:      "INTERNAL_ERROR",
		I18NKey:   "errors.internal",
		TraceId:   traceID,
		Retryable: true,
	}
	cErr := connect.NewError(connect.CodeInternal, "internal error")
	if packed, packErr := connectproto.NewErrorDetail(detail); packErr == nil {
		cErr = cErr.WithDetail(packed)
	}
	return cErr
}
