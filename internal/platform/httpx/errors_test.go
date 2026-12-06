package httpx_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/httpx"
)

type errorResp struct {
	Error struct {
		Code      string              `json:"code"`
		Message   string              `json:"message"`
		RequestID string              `json:"request_id"`
		Fields    []apperr.FieldError `json:"fields"`
	} `json:"error"`
}

func TestErrorMapping(t *testing.T) {
	t.Parallel()

	ve := &apperr.ValidationError{}
	ve.Add("currency", "must be 3 uppercase letters")
	ve.Add("amount", "must be positive")

	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantCode   string
		wantFields int
	}{
		{
			name:       "not found",
			err:        fmt.Errorf("account %w", apperr.ErrNotFound),
			wantStatus: http.StatusNotFound,
			wantCode:   "not_found",
		},
		{
			name:       "conflict",
			err:        apperr.ErrConflict,
			wantStatus: http.StatusConflict,
			wantCode:   "conflict",
		},
		{
			name:       "validation error",
			err:        ve.Err(),
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   "validation_error",
			wantFields: 2,
		},
		{
			name:       "rule error",
			err:        fmt.Errorf("transfer: %w", apperr.NewRule("insufficient_funds", "insufficient funds")),
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   "insufficient_funds",
		},
		{
			name:       "max bytes error",
			err:        &http.MaxBytesError{Limit: 1024},
			wantStatus: http.StatusRequestEntityTooLarge,
			wantCode:   "payload_too_large",
		},
		{
			name:       "unknown error maps to 500 without leaking details",
			err:        errors.New("secret db password leaked"),
			wantStatus: http.StatusInternalServerError,
			wantCode:   "internal_error",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			h := httpx.RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				httpx.Error(w, r, tc.err)
			}))

			req := httptest.NewRequest(http.MethodGet, "/test", nil)
			req.Header.Set("X-Request-Id", "req_123")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d", rec.Code, tc.wantStatus)
			}

			var body errorResp
			if err := json.NewDecoder(rec.Body).Decode(&body); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if body.Error.Code != tc.wantCode {
				t.Errorf("code = %q, want %q", body.Error.Code, tc.wantCode)
			}
			if body.Error.RequestID != "req_123" {
				t.Errorf("request_id = %q, want req_123", body.Error.RequestID)
			}
			if len(body.Error.Fields) != tc.wantFields {
				t.Errorf("fields len = %d, want %d", len(body.Error.Fields), tc.wantFields)
			}
			if tc.wantFields == 2 {
				if body.Error.Fields[0].Field != "amount" || body.Error.Fields[1].Field != "currency" {
					t.Errorf("expected sorted fields [amount, currency], got %+v", body.Error.Fields)
				}
			}
			if strings.Contains(rec.Body.String(), "secret db password") {
				t.Errorf("internal error message leaked in response: %s", rec.Body.String())
			}
		})
	}
}

func TestNotFoundHandler(t *testing.T) {
	t.Parallel()

	req := httptest.NewRequest(http.MethodGet, "/missing", nil)
	rec := httptest.NewRecorder()
	httpx.NotFound(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", rec.Code)
	}
}
