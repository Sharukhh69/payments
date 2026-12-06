package postgres_test

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sharukhh69/payment/internal/platform/postgres"
)

func TestRetrySuccessAfterTransientErrors(t *testing.T) {
	t.Parallel()

	attempts := 0
	err := postgres.Retry(context.Background(), func() error {
		attempts++
		switch attempts {
		case 1:
			return &pgconn.PgError{Code: "40001", Message: "serialization_failure"}
		case 2:
			return &pgconn.PgError{Code: "40P01", Message: "deadlock_detected"}
		default:
			return nil
		}
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if attempts != 3 {
		t.Fatalf("attempts = %d, want 3", attempts)
	}
}

func TestRetryStopsImmediatelyOnNonRetryableError(t *testing.T) {
	t.Parallel()

	attempts := 0
	want := &pgconn.PgError{Code: "23514", Message: "check_violation"}
	err := postgres.Retry(context.Background(), func() error {
		attempts++
		return want
	})
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}

func TestRetryExhaustsMaxAttempts(t *testing.T) {
	t.Parallel()

	attempts := 0
	want := &pgconn.PgError{Code: "40001", Message: "serialization_failure"}
	err := postgres.Retry(context.Background(), func() error {
		attempts++
		return want
	})
	if !errors.Is(err, want) {
		t.Fatalf("err = %v, want %v", err, want)
	}
	if attempts != 5 {
		t.Fatalf("attempts = %d, want 5", attempts)
	}
}

func TestRetryRespectsContextCancellation(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithCancel(context.Background())
	attempts := 0
	err := postgres.Retry(ctx, func() error {
		attempts++
		cancel()
		return &pgconn.PgError{Code: "40P01", Message: "deadlock_detected"}
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1", attempts)
	}
}
