package webhook_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/events"
	"github.com/sharukhh69/payment/internal/platform/logging"
	"github.com/sharukhh69/payment/internal/platform/metrics"
	"github.com/sharukhh69/payment/internal/webhook"
)

func discardLogger() *slog.Logger {
	return logging.New(logging.Options{Service: "webhook-test", Level: slog.LevelError, Out: io.Discard})
}

func TestSignAndVerify(t *testing.T) {
	t.Parallel()

	secret := "whsec_test_secret_123456"
	payload := []byte(`{"id":"evt_1","type":"transfer.transfer.completed.v1"}`)
	now := time.Unix(1700000100, 0).UTC()

	tsHeader, sigHeader := webhook.Sign(secret, now, payload)

	// Valid signature within tolerance passes.
	if err := webhook.Verify(secret, tsHeader, sigHeader, payload, now.Add(30*time.Second), 5*time.Minute); err != nil {
		t.Fatalf("Verify(valid) unexpected error: %v", err)
	}

	// Tampered payload fails.
	tampered := []byte(`{"id":"evt_1","type":"transfer.transfer.failed.v1"}`)
	if err := webhook.Verify(secret, tsHeader, sigHeader, tampered, now, 5*time.Minute); !errors.Is(err, webhook.ErrInvalidSignature) {
		t.Fatalf("Verify(tampered) = %v, want ErrInvalidSignature", err)
	}

	// Wrong secret fails.
	if err := webhook.Verify("wrong_secret_123456", tsHeader, sigHeader, payload, now, 5*time.Minute); !errors.Is(err, webhook.ErrInvalidSignature) {
		t.Fatalf("Verify(wrong secret) = %v, want ErrInvalidSignature", err)
	}

	// Stale timestamp outside tolerance fails.
	if err := webhook.Verify(secret, tsHeader, sigHeader, payload, now.Add(10*time.Minute), 5*time.Minute); !errors.Is(err, webhook.ErrTimestampExpired) {
		t.Fatalf("Verify(stale) = %v, want ErrTimestampExpired", err)
	}

	// Missing headers fail.
	if err := webhook.Verify(secret, "", sigHeader, payload, now, 5*time.Minute); !errors.Is(err, webhook.ErrMissingSignature) {
		t.Fatalf("Verify(missing ts) = %v, want ErrMissingSignature", err)
	}
}

func TestDispatcher_RetryAndSuccess(t *testing.T) {
	t.Parallel()

	secret := "whsec_retry_test_secret"
	var calls atomic.Int32
	var verified atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		err := webhook.Verify(
			secret,
			r.Header.Get(webhook.HeaderSignatureTimestamp),
			r.Header.Get(webhook.HeaderSignatureHMAC),
			body,
			time.Now().UTC(),
			5*time.Minute,
		)
		if err == nil {
			verified.Add(1)
		}

		n := calls.Add(1)
		if n <= 2 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	store := webhook.NewMemoryStore()
	ctx := context.Background()
	_, err := store.CreateSubscription(ctx, webhook.CreateSubscriptionParams{
		URL:        srv.URL,
		Secret:     secret,
		EventTypes: []string{"transfer.transfer.completed.v1"},
		Active:     true,
	})
	if err != nil {
		t.Fatalf("CreateSubscription: %v", err)
	}

	now := time.Now().UTC()
	disp := webhook.NewDispatcher(
		store,
		discardLogger(),
		webhook.WithMaxAttempts(4),
		webhook.WithBackoff(time.Second, 10*time.Second),
		webhook.WithClock(func() time.Time { return now }),
		webhook.WithMetrics(webhook.NewMetrics(metrics.NewRegistry("webhook-test"))),
	)

	ev, _ := events.New("transfer.transfer.completed.v1", uuid.New(), map[string]any{"amount": 1000})
	raw, _ := json.Marshal(ev)

	// Attempt 1 -> 500 -> pending with retry scheduled.
	if err := disp.DispatchEvent(ctx, raw); err != nil {
		t.Fatalf("DispatchEvent: %v", err)
	}
	deliveries, _ := store.ListRecentDeliveries(ctx, 10)
	if len(deliveries) != 1 || deliveries[0].Status != webhook.StatusPending || deliveries[0].Attempts != 1 {
		t.Fatalf("after attempt 1: %+v", deliveries)
	}

	// Advance clock -> Attempt 2 -> 500 -> pending.
	now = now.Add(2 * time.Second)
	n, err := disp.ProcessDue(ctx, 10)
	if err != nil || n != 1 {
		t.Fatalf("ProcessDue(2) = (%d, %v), want (1, nil)", n, err)
	}

	// Advance clock -> Attempt 3 -> 200 -> delivered.
	now = now.Add(5 * time.Second)
	n, err = disp.ProcessDue(ctx, 10)
	if err != nil || n != 1 {
		t.Fatalf("ProcessDue(3) = (%d, %v), want (1, nil)", n, err)
	}

	deliveries, _ = store.ListRecentDeliveries(ctx, 10)
	if deliveries[0].Status != webhook.StatusDelivered {
		t.Fatalf("final status = %q, want delivered", deliveries[0].Status)
	}
	if deliveries[0].Attempts != 3 {
		t.Fatalf("final attempts = %d, want 3", deliveries[0].Attempts)
	}
	if deliveries[0].LastStatusCode == nil || *deliveries[0].LastStatusCode != 200 {
		t.Fatalf("last status code = %v, want 200", deliveries[0].LastStatusCode)
	}
	if verified.Load() != 3 {
		t.Fatalf("verified signatures = %d, want 3", verified.Load())
	}
}

func TestDispatcher_ExhaustedRetriesMovedToFailed(t *testing.T) {
	t.Parallel()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(80 * time.Millisecond)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	store := webhook.NewMemoryStore()
	ctx := context.Background()
	_, _ = store.CreateSubscription(ctx, webhook.CreateSubscriptionParams{
		URL:        srv.URL,
		Secret:     "whsec_timeout_secret_123",
		EventTypes: []string{"transfer.transfer.failed.v1"},
		Active:     true,
	})

	now := time.Now().UTC()
	disp := webhook.NewDispatcher(
		store,
		discardLogger(),
		webhook.WithHTTPClient(&http.Client{Timeout: 20 * time.Millisecond}),
		webhook.WithMaxAttempts(2),
		webhook.WithBackoff(time.Second, 5*time.Second),
		webhook.WithClock(func() time.Time { return now }),
	)

	ev, _ := events.New("transfer.transfer.failed.v1", uuid.New(), map[string]any{"reason": "insufficient_funds"})
	raw, _ := json.Marshal(ev)

	if err := disp.DispatchEvent(ctx, raw); err != nil {
		t.Fatalf("DispatchEvent: %v", err)
	}
	now = now.Add(2 * time.Second)
	if _, err := disp.ProcessDue(ctx, 10); err != nil {
		t.Fatalf("ProcessDue: %v", err)
	}

	deliveries, _ := store.ListRecentDeliveries(ctx, 10)
	if len(deliveries) != 1 {
		t.Fatalf("deliveries len = %d, want 1", len(deliveries))
	}
	if deliveries[0].Status != webhook.StatusFailed {
		t.Fatalf("status = %q, want failed", deliveries[0].Status)
	}
	if deliveries[0].Attempts != 2 || deliveries[0].LastError == nil {
		t.Fatalf("expected attempts=2 and non-nil LastError, got %+v", deliveries[0])
	}
}

func TestHandler_SubscriptionCRUD(t *testing.T) {
	t.Parallel()

	store := webhook.NewMemoryStore()
	mux := http.NewServeMux()
	webhook.NewHandler(store).RegisterInternalRoutes(mux)

	body := `{"url":"https://example.com/hook","secret":"whsec_1234567890abcdef","event_types":["transfer.transfer.completed.v1"]}`
	req := httptest.NewRequest(http.MethodPost, "/v1/webhooks", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusCreated {
		t.Fatalf("POST /v1/webhooks status = %d, body = %s", rec.Code, rec.Body.String())
	}

	var created webhook.Subscription
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created: %v", err)
	}
	if created.Secret != "" {
		t.Fatalf("expected secret to be omitted from JSON response, got %q", created.Secret)
	}

	reqList := httptest.NewRequest(http.MethodGet, "/v1/webhooks", nil)
	recList := httptest.NewRecorder()
	mux.ServeHTTP(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("GET /v1/webhooks status = %d", recList.Code)
	}
}
