package gateway_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"google.golang.org/genproto/googleapis/rpc/errdetails"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/sharukhh69/payment/internal/gateway"
	"github.com/sharukhh69/payment/internal/platform/httpx"
)

func statusWithDetails(t *testing.T, code codes.Code, msg string, details ...interface{ Reset() }) error {
	t.Helper()
	// Helper constructs status via grpc/status; see concrete cases below.
	return status.Error(code, msg)
}

func TestFromRPCMapping(t *testing.T) {
	t.Parallel()

	badReqSt, _ := status.New(codes.InvalidArgument, "validation failed").WithDetails(&errdetails.BadRequest{
		FieldViolations: []*errdetails.BadRequest_FieldViolation{
			{Field: "currency", Description: "invalid currency"},
		},
	})
	ruleSt, _ := status.New(codes.FailedPrecondition, "insufficient funds").WithDetails(&errdetails.ErrorInfo{
		Domain: "payments",
		Reason: "insufficient_funds",
	})

	cases := []struct {
		name       string
		rpcErr     error
		wantStatus int
		wantCode   string
		wantFields int
	}{
		{
			name:       "InvalidArgument with BadRequest -> 422 invalid_input",
			rpcErr:     badReqSt.Err(),
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   "invalid_input",
			wantFields: 1,
		},
		{
			name:       "FailedPrecondition with ErrorInfo -> 422 rule code",
			rpcErr:     ruleSt.Err(),
			wantStatus: http.StatusUnprocessableEntity,
			wantCode:   "insufficient_funds",
		},
		{
			name:       "NotFound -> 404",
			rpcErr:     status.Error(codes.NotFound, "not found"),
			wantStatus: http.StatusNotFound,
			wantCode:   "not_found",
		},
		{
			name:       "AlreadyExists -> 409",
			rpcErr:     status.Error(codes.AlreadyExists, "exists"),
			wantStatus: http.StatusConflict,
			wantCode:   "conflict",
		},
		{
			name:       "Aborted -> 409",
			rpcErr:     status.Error(codes.Aborted, "in progress"),
			wantStatus: http.StatusConflict,
			wantCode:   "conflict",
		},
		{
			name:       "Unauthenticated -> 401",
			rpcErr:     status.Error(codes.Unauthenticated, "no token"),
			wantStatus: http.StatusUnauthorized,
			wantCode:   "unauthenticated",
		},
		{
			name:       "DeadlineExceeded -> 504",
			rpcErr:     status.Error(codes.DeadlineExceeded, "timeout"),
			wantStatus: http.StatusGatewayTimeout,
			wantCode:   "gateway_timeout",
		},
		{
			name:       "Unavailable -> 502",
			rpcErr:     status.Error(codes.Unavailable, "down"),
			wantStatus: http.StatusBadGateway,
			wantCode:   "bad_gateway",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			httpErr := gateway.FromRPC(tc.rpcErr)
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			rec := httptest.NewRecorder()
			httpx.Error(rec, req, httpErr)

			if rec.Code != tc.wantStatus {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.wantStatus, rec.Body.String())
			}
			var body struct {
				Error struct {
					Code   string `json:"code"`
					Fields []any  `json:"fields"`
				} `json:"error"`
			}
			_ = json.Unmarshal(rec.Body.Bytes(), &body)
			if body.Error.Code != tc.wantCode {
				t.Errorf("code = %q, want %q", body.Error.Code, tc.wantCode)
			}
			if len(body.Error.Fields) != tc.wantFields {
				t.Errorf("fields len = %d, want %d", len(body.Error.Fields), tc.wantFields)
			}
		})
	}
}
