package httpx

import (
	"errors"
	"net/http"

	"github.com/sharukhh69/payment/internal/platform/apperr"
)

type errorBody struct {
	Code      string              `json:"code"`
	Message   string              `json:"message"`
	RequestID string              `json:"request_id,omitempty"`
	Fields    []apperr.FieldError `json:"fields,omitempty"`
}

type errorEnvelope struct {
	Error errorBody `json:"error"`
}

// StatusError is an HTTP error with an explicit status code, machine-readable code, and message.
type StatusError struct {
	Status  int
	Code    string
	Message string
	Fields  []apperr.FieldError
}

func (e *StatusError) Error() string {
	return e.Message
}

// NewError constructs an HTTP StatusError handled by Error().
func NewError(status int, code, message string) error {
	return &StatusError{
		Status:  status,
		Code:    code,
		Message: message,
	}
}

// Error maps err to an HTTP status code and writes a standard JSON error envelope.
func Error(w http.ResponseWriter, r *http.Request, err error) {
	var (
		statusErr   *StatusError
		maxBytesErr *http.MaxBytesError
		decErr      *decodeError
		valErr      *apperr.ValidationError
		ruleErr     *apperr.RuleError
	)

	switch {
	case errors.As(err, &statusErr):
		writeErrorEnvelope(w, r, statusErr.Status, statusErr.Code, statusErr.Message, statusErr.Fields)
	case errors.As(err, &maxBytesErr):
		writeErrorEnvelope(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "request body exceeds maximum allowed size", nil)
	case errors.As(err, &decErr):
		writeErrorEnvelope(w, r, http.StatusBadRequest, "bad_request", decErr.Error(), nil)
	case errors.As(err, &valErr):
		writeErrorEnvelope(w, r, http.StatusUnprocessableEntity, "validation_error", "validation failed", valErr.Fields())
	case errors.As(err, &ruleErr):
		writeErrorEnvelope(w, r, http.StatusUnprocessableEntity, ruleErr.Code, ruleErr.Message, nil)
	case errors.Is(err, apperr.ErrUnauthenticated):
		w.Header().Set("WWW-Authenticate", "Bearer")
		writeErrorEnvelope(w, r, http.StatusUnauthorized, "unauthenticated", "authentication required", nil)
	case errors.Is(err, apperr.ErrNotFound):
		writeErrorEnvelope(w, r, http.StatusNotFound, "not_found", "resource not found", nil)
	case errors.Is(err, apperr.ErrConflict):
		writeErrorEnvelope(w, r, http.StatusConflict, "conflict", "resource conflict", nil)
	default:
		writeErrorEnvelope(w, r, http.StatusInternalServerError, "internal_error", "internal server error", nil)
	}
}

// NotFound writes a standard 404 JSON error response.
func NotFound(w http.ResponseWriter, r *http.Request) {
	Error(w, r, apperr.ErrNotFound)
}

func writeErrorEnvelope(w http.ResponseWriter, r *http.Request, status int, code, message string, fields []apperr.FieldError) {
	env := errorEnvelope{
		Error: errorBody{
			Code:      code,
			Message:   message,
			RequestID: RequestIDFromContext(r.Context()),
			Fields:    fields,
		},
	}
	_ = WriteJSON(w, status, env)
}
