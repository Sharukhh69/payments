package httpx_test

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sharukhh69/payment/internal/platform/httpx"
)

type samplePayload struct {
	Name   string `json:"name"`
	Amount int64  `json:"amount"`
}

func TestDecodeJSON(t *testing.T) {
	t.Parallel()

	t.Run("valid payload", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"alice","amount":100}`))
		rec := httptest.NewRecorder()

		var dst samplePayload
		if err := httpx.DecodeJSON(rec, req, &dst); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if dst.Name != "alice" || dst.Amount != 100 {
			t.Fatalf("unexpected dst: %+v", dst)
		}
	})

	t.Run("unknown field returns 400", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"alice","extra":1}`))
		rec := httptest.NewRecorder()

		var dst samplePayload
		err := httpx.DecodeJSON(rec, req, &dst)
		if err == nil {
			t.Fatal("expected error for unknown field")
		}
		httpx.Error(rec, req, err)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "unknown field") {
			t.Errorf("expected user-friendly unknown field message, got %s", rec.Body.String())
		}
	})

	t.Run("trailing token returns 400", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":"alice"}{"extra":1}`))
		rec := httptest.NewRecorder()

		var dst samplePayload
		err := httpx.DecodeJSON(rec, req, &dst)
		if err == nil {
			t.Fatal("expected error for trailing token")
		}
		httpx.Error(rec, req, err)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})

	t.Run("malformed json returns 400", func(t *testing.T) {
		t.Parallel()
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"name":`))
		rec := httptest.NewRecorder()

		var dst samplePayload
		err := httpx.DecodeJSON(rec, req, &dst)
		if err == nil {
			t.Fatal("expected error for malformed json")
		}
		httpx.Error(rec, req, err)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want 400", rec.Code)
		}
	})

	t.Run("oversized body returns 413", func(t *testing.T) {
		t.Parallel()
		huge := `{"name":"` + strings.Repeat("a", 1<<20+100) + `"}`
		req := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(huge))
		rec := httptest.NewRecorder()

		var dst samplePayload
		err := httpx.DecodeJSON(rec, req, &dst)
		var maxErr *http.MaxBytesError
		if !errors.As(err, &maxErr) {
			t.Fatalf("expected *http.MaxBytesError, got %T: %v", err, err)
		}
		httpx.Error(rec, req, err)
		if rec.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", rec.Code)
		}
	})
}
