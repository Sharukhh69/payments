package gateway_test

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/gateway"
	"github.com/sharukhh69/payment/internal/platform/logging"
	platformredis "github.com/sharukhh69/payment/internal/platform/redis"
)

func TestLimiterFailsOpenWhenRedisUnavailable(t *testing.T) {
	t.Parallel()

	logger := logging.New(logging.Options{Service: "gw-test", Level: slog.LevelError, Out: io.Discard})
	lim := gateway.NewLimiter(nil, "rl:test", 2, time.Minute)
	h := lim.Middleware(gateway.ClientIP, logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for range 5 {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "127.0.0.1:12345"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("expected fail-open 200, got %d", rec.Code)
		}
	}
}

func TestLimiterTokenBucketAgainstRedis(t *testing.T) {
	redisURL := os.Getenv("GATEWAY_TEST_REDIS_URL")
	if redisURL == "" {
		t.Skip("GATEWAY_TEST_REDIS_URL not set")
	}

	logger := logging.New(logging.Options{Service: "gw-test", Level: slog.LevelError, Out: io.Discard})
	rdb, err := platformredis.NewClient(context.Background(), redisURL, logger)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = rdb.Close() })

	lim := gateway.NewLimiter(rdb, "rl:test:"+uuid.NewString(), 2, time.Minute)
	h := lim.Middleware(gateway.ClientIP, logger)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))

	for i := range 2 {
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.RemoteAddr = "10.0.0.1:5000"
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("req %d status = %d, want 200", i+1, rec.Code)
		}
		if rec.Header().Get("X-RateLimit-Limit") != "2" {
			t.Errorf("X-RateLimit-Limit = %q, want 2", rec.Header().Get("X-RateLimit-Limit"))
		}
	}

	// 3rd request must be rate-limited (429)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.RemoteAddr = "10.0.0.1:5000"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("3rd req status = %d, want 429: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Errorf("expected Retry-After header on 429")
	}
}
