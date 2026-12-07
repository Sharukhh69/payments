package gateway

import (
	"errors"
	"net/http"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/httpx"
)

// FromRPC translates a gRPC error (and any attached google.rpc.errdetails) into
// an HTTP error handled by httpx.Error.
func FromRPC(err error) error {
	if err == nil {
		return nil
	}

	st, ok := status.FromError(err)
	if !ok {
		return err
	}

	switch st.Code() {
	case codes.InvalidArgument:
		var fields []apperr.FieldError
		for _, d := range st.Details() {
			if br, ok := d.(*errdetails.BadRequest); ok {
				for _, fv := range br.GetFieldViolations() {
					fields = append(fields, apperr.FieldError{
						Field:   fv.GetField(),
						Message: fv.GetDescription(),
					})
				}
			}
		}
		return &httpx.StatusError{
			Status:  http.StatusUnprocessableEntity,
			Code:    "invalid_input",
			Message: st.Message(),
			Fields:  fields,
		}

	case codes.FailedPrecondition:
		for _, d := range st.Details() {
			if ei, ok := d.(*errdetails.ErrorInfo); ok && ei.GetReason() != "" {
				return apperr.NewRule(ei.GetReason(), st.Message())
			}
		}
		return httpx.NewError(http.StatusUnprocessableEntity, "failed_precondition", st.Message())

	case codes.NotFound:
		return apperr.ErrNotFound

	case codes.AlreadyExists, codes.Aborted:
		for _, d := range st.Details() {
			if ei, ok := d.(*errdetails.ErrorInfo); ok && ei.GetReason() != "" {
				return httpx.NewError(http.StatusConflict, ei.GetReason(), st.Message())
			}
		}
		return apperr.ErrConflict

	case codes.Unauthenticated:
		return apperr.ErrUnauthenticated

	case codes.DeadlineExceeded:
		return httpx.NewError(http.StatusGatewayTimeout, "gateway_timeout", "upstream wallet service timed out")

	case codes.Unavailable:
		return httpx.NewError(http.StatusBadGateway, "bad_gateway", "upstream wallet service unavailable")

	default:
		return errors.New("upstream wallet service error")
	}
}
