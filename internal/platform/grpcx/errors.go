package grpcx

import (
	"context"
	"errors"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/idempotency"
)

const errDomain = "payments"

// ToStatus maps domain and platform errors into gRPC status errors with
// structured google.rpc.errdetails where appropriate.
func ToStatus(err error) error {
	if err == nil {
		return nil
	}

	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return status.FromContextError(err).Err()
	}

	if _, ok := status.FromError(err); ok {
		return err
	}

	var valErr *apperr.ValidationError
	if errors.As(err, &valErr) {
		st := status.New(codes.InvalidArgument, "validation failed")
		fields := valErr.Fields()
		violations := make([]*errdetails.BadRequest_FieldViolation, len(fields))
		for i, f := range fields {
			violations[i] = &errdetails.BadRequest_FieldViolation{
				Field:       f.Field,
				Description: f.Message,
			}
		}
		if withDetails, detErr := st.WithDetails(&errdetails.BadRequest{FieldViolations: violations}); detErr == nil {
			return withDetails.Err()
		}
		return st.Err()
	}

	var ruleErr *apperr.RuleError
	if errors.As(err, &ruleErr) {
		return withErrorInfo(codes.FailedPrecondition, ruleErr.Code, ruleErr.Message)
	}

	switch {
	case errors.Is(err, idempotency.ErrKeyRequired):
		return withErrorInfo(codes.InvalidArgument, "idempotency_key_required", err.Error())
	case errors.Is(err, idempotency.ErrKeyReused):
		return withErrorInfo(codes.FailedPrecondition, "idempotency_key_reused", err.Error())
	case errors.Is(err, idempotency.ErrInProgress):
		return withErrorInfo(codes.Aborted, "request_in_progress", err.Error())
	case errors.Is(err, apperr.ErrNotFound):
		return status.Error(codes.NotFound, "resource not found")
	case errors.Is(err, apperr.ErrConflict):
		return status.Error(codes.AlreadyExists, "resource conflict")
	case errors.Is(err, apperr.ErrUnauthenticated):
		return status.Error(codes.Unauthenticated, "authentication required")
	default:
		return status.Error(codes.Internal, "internal server error")
	}
}

func withErrorInfo(code codes.Code, reason, message string) error {
	st := status.New(code, message)
	if withDetails, err := st.WithDetails(&errdetails.ErrorInfo{
		Domain: errDomain,
		Reason: reason,
	}); err == nil {
		return withDetails.Err()
	}
	return st.Err()
}
