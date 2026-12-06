package httpx_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/logging"
)

func TestChainOrder(t *testing.T) {
	t.Parallel()

	var order []string
	mw := func(name string) httpx.Middleware {
		return func(next http.Handler) http.Handler {
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				order = append(order, name+":before")
				next.ServeHTTP(w, r)
				order = append(order, name+":after")
			})
		}
	}

	h := httpx.Chain(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			order = append(order, "handler")
		}),
		mw("first"),
		mw("second"),
	)

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))

	want := []string{"first:before", "second:before", "handler", "second:after", "first:after"}
	if strings.Join(order, ",") != strings.Join(want, ",") {
		t.Fatalf("order = %v, want %v", order, want)
	}
}

func TestRequestIDMiddleware(t *testing.T) {
	t.Parallel()

	t.Run("accepts valid incoming id", func(t *testing.T) {
		t.Parallel()
		var gotCtxID string
		h := httpx.RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gotCtxID = httpx.RequestIDFromContext(r.Context())
		}))

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Request-Id", "abc-123_XYZ")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		if gotCtxID != "abc-123_XYZ" {
			t.Errorf("ctx id = %q, want abc-123_XYZ", gotCtxID)
		}
		if rec.Header().Get("X-Request-Id") != "abc-123_XYZ" {
			t.Errorf("response header = %q, want abc-123_XYZ", rec.Header().Get("X-Request-Id"))
		}
	})

	t.Run("rejects invalid incoming id and generates 26-char id", func(t *testing.T) {
		t.Parallel()
		h := httpx.RequestID(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))

		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("X-Request-Id", "bad id with spaces!")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)

		id := rec.Header().Get("X-Request-Id")
		if len(id) != 26 {
			t.Errorf("generated id %q len = %d, want 26", id, len(id))
		}
	})
}

func TestAccessLogMiddleware(t *testing.T) {
	t.Parallel()

	var buf bytes.Buffer
	logger := logging.New(logging.Options{
		Service: "test",
		Version: "1",
		Level:   slog.LevelInfo,
		Format:  "json",
		Out:     &buf,
	})

	mux := http.NewServeMux()
	mux.HandleFunc("GET /ok", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("hello"))
	})
	mux.HandleFunc("GET /err", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte("boom"))
	})

	h := httpx.Chain(mux, httpx.RequestID, httpx.AccessLog(logger))

	reqOK := httptest.NewRequest(http.MethodGet, "/ok?secret=123", nil)
	h.ServeHTTP(httptest.NewRecorder(), reqOK)

	reqErr := httptest.NewRequest(http.MethodGet, "/err", nil)
	h.ServeHTTP(httptest.NewRecorder(), reqErr)

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("expected 2 log lines, got %d: %s", len(lines), buf.String())
	}

	var first, second map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &first); err != nil {
		t.Fatalf("unmarshal line 0: %v", err)
	}
	if err := json.Unmarshal([]byte(lines[1]), &second); err != nil {
		t.Fatalf("unmarshal line 1: %v", err)
	}

	if first["level"] != "INFO" || first["path"] != "/ok" {
		t.Errorf("unexpected first log: %+v", first)
	}
	if strings.Contains(lines[0], "secret=123") {
		t.Errorf("query string leaked in access log: %s", lines[0])
	}
	if _, ok := first["request_id"].(string); !ok {
		t.Errorf("expected request_id in log: %+v", first)
	}
	if second["level"] != "ERROR" || second["status"] != float64(500) {
		t.Errorf("unexpected second log: %+v", second)
	}
}

func TestRecoverMiddleware(t *testing.T) {
	t.Parallel()

	t.Run("recovers panic and returns 500 json", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		logger := logging.New(logging.Options{Service: "test", Level: slog.LevelInfo, Format: "json", Out: &buf})

		h := httpx.Chain(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				panic("kaboom")
			}),
			httpx.RequestID,
			httpx.Recover(logger),
		)

		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/", nil))

		if rec.Code != http.StatusInternalServerError {
			t.Fatalf("status = %d, want 500", rec.Code)
		}
		if !strings.Contains(buf.String(), "panic recovered") || !strings.Contains(buf.String(), "kaboom") {
			t.Errorf("expected panic log with stack, got: %s", buf.String())
		}
	})

	t.Run("re-panics http.ErrAbortHandler", func(t *testing.T) {
		t.Parallel()
		var buf bytes.Buffer
		logger := logging.New(logging.Options{Service: "test", Level: slog.LevelInfo, Format: "json", Out: &buf})

		h := httpx.Recover(logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			panic(http.ErrAbortHandler)
		}))

		defer func() {
			rec := recover()
			if rec != http.ErrAbortHandler {
				t.Fatalf("expected http.ErrAbortHandler re-panic, got %v", rec)
			}
		}()

		h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/", nil))
	})
}
