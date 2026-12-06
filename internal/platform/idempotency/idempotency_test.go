package idempotency_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/idempotency"
	"github.com/sharukhh69/payment/internal/platform/postgres"
)

func setupIdempotencyStore(t *testing.T) *idempotency.Store {
	t.Helper()

	dsn := os.Getenv("WALLET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("WALLET_TEST_DATABASE_URL not set")
	}

	ctx := context.Background()
	pool, err := postgres.NewPool(ctx, dsn, 10)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)

	return idempotency.NewStore(pool, nil)
}

func makeKey(t *testing.T, scope, keyVal string, body any) idempotency.Key {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, "/v1/transfers", nil)
	req.Header.Set("Idempotency-Key", keyVal)
	k, err := idempotency.NewKey(req, scope, body)
	if err != nil {
		t.Fatalf("NewKey: %v", err)
	}
	return k
}

func TestIdempotencyFirstExecutionAndReplay(t *testing.T) {
	store := setupIdempotencyStore(t)
	ctx := context.Background()

	key := makeKey(t, "user-"+uuid.NewString(), "key-"+uuid.NewString(), map[string]any{"amount": 100})

	var calls atomic.Int32
	res1, err := store.Run(ctx, key, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		calls.Add(1)
		return idempotency.JSON(http.StatusCreated, map[string]string{"ok": "yes"})
	})
	if err != nil {
		t.Fatalf("Run(1): %v", err)
	}
	if res1.Replayed || res1.StatusCode != http.StatusCreated {
		t.Fatalf("unexpected res1: %+v", res1)
	}

	res2, err := store.Run(ctx, key, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		calls.Add(1)
		return idempotency.JSON(http.StatusCreated, map[string]string{"ok": "should-not-run"})
	})
	if err != nil {
		t.Fatalf("Run(2): %v", err)
	}
	if !res2.Replayed || res2.StatusCode != http.StatusCreated || string(res2.Body) != string(res1.Body) {
		t.Fatalf("unexpected res2: %+v", res2)
	}
	if calls.Load() != 1 {
		t.Fatalf("calls = %d, want 1", calls.Load())
	}
}

func TestIdempotencyMismatchedPayloadReturns422(t *testing.T) {
	store := setupIdempotencyStore(t)
	ctx := context.Background()

	scope := "user-" + uuid.NewString()
	keyVal := "key-" + uuid.NewString()

	k1 := makeKey(t, scope, keyVal, map[string]any{"amount": 100})
	if _, err := store.Run(ctx, k1, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		return idempotency.JSON(http.StatusCreated, map[string]string{"ok": "yes"})
	}); err != nil {
		t.Fatalf("Run(1): %v", err)
	}

	k2 := makeKey(t, scope, keyVal, map[string]any{"amount": 200})
	_, err := store.Run(ctx, k2, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		return idempotency.JSON(http.StatusCreated, map[string]string{"ok": "no"})
	})
	var statusErr *httpx.StatusError
	if !errors.As(err, &statusErr) || statusErr.Status != http.StatusUnprocessableEntity || statusErr.Code != "idempotency_key_reused" {
		t.Fatalf("expected 422 idempotency_key_reused, got %v", err)
	}
}

func TestIdempotencyScopeIsolation(t *testing.T) {
	store := setupIdempotencyStore(t)
	ctx := context.Background()

	sharedKey := "shared-" + uuid.NewString()
	kA := makeKey(t, "caller-a-"+uuid.NewString(), sharedKey, map[string]any{"amount": 100})
	kB := makeKey(t, "caller-b-"+uuid.NewString(), sharedKey, map[string]any{"amount": 200})

	var calls atomic.Int32
	if _, err := store.Run(ctx, kA, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		calls.Add(1)
		return idempotency.JSON(http.StatusCreated, map[string]string{"caller": "a"})
	}); err != nil {
		t.Fatalf("Run(A): %v", err)
	}

	resB, err := store.Run(ctx, kB, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		calls.Add(1)
		return idempotency.JSON(http.StatusCreated, map[string]string{"caller": "b"})
	})
	if err != nil {
		t.Fatalf("Run(B): %v", err)
	}
	if resB.Replayed || calls.Load() != 2 {
		t.Fatalf("expected independent execution for different scopes: calls=%d replayed=%v", calls.Load(), resB.Replayed)
	}
}

func TestIdempotencyFailedWorkDoesNotBurnKey(t *testing.T) {
	store := setupIdempotencyStore(t)
	ctx := context.Background()

	key := makeKey(t, "user-"+uuid.NewString(), "key-"+uuid.NewString(), map[string]any{"amount": 100})
	boom := errors.New("temporary failure")

	_, err := store.Run(ctx, key, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		return idempotency.Response{}, boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("expected boom, got %v", err)
	}

	res, err := store.Run(ctx, key, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		return idempotency.JSON(http.StatusCreated, map[string]string{"retried": "ok"})
	})
	if err != nil {
		t.Fatalf("retry Run: %v", err)
	}
	if res.Replayed || res.StatusCode != http.StatusCreated {
		t.Fatalf("unexpected retry response: %+v", res)
	}
}

func TestIdempotencyInProgressReturns409(t *testing.T) {
	store := setupIdempotencyStore(t)
	ctx := context.Background()

	key := makeKey(t, "user-"+uuid.NewString(), "key-"+uuid.NewString(), map[string]any{"amount": 100})

	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)

	go func() {
		_, err := store.Run(ctx, key, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
			close(started)
			<-release
			return idempotency.JSON(http.StatusCreated, map[string]string{"ok": "yes"})
		})
		done <- err
	}()

	<-started

	_, err := store.Run(ctx, key, func(ctx context.Context, tx pgx.Tx) (idempotency.Response, error) {
		return idempotency.JSON(http.StatusCreated, map[string]string{"ok": "no"})
	})
	var statusErr *httpx.StatusError
	if !errors.As(err, &statusErr) || statusErr.Status != http.StatusConflict || statusErr.Code != "request_in_progress" {
		close(release)
		t.Fatalf("expected 409 request_in_progress, got %v", err)
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("first Run failed: %v", err)
	}
}
