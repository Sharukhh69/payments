package postgres

import (
	"context"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
)

const (
	retryMaxAttempts = 5
	retryBaseCeiling = 10 * time.Millisecond
	retryMaxCeiling  = 80 * time.Millisecond
)

// isRetryable returns true for Postgres serialization failure (40001) and
// deadlock detected (40P01).
func isRetryable(err error) bool {
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		return false
	}
	return pgErr.Code == "40001" || pgErr.Code == "40P01"
}

// Retry executes fn up to 5 times when it fails with a retryable Postgres
// error (40001 or 40P01), using exponential backoff with full jitter.
func Retry(ctx context.Context, fn func() error) error {
	ceiling := retryBaseCeiling

	for attempt := 1; attempt <= retryMaxAttempts; attempt++ {
		err := fn()
		if err == nil {
			return nil
		}
		if !isRetryable(err) || attempt == retryMaxAttempts {
			return err
		}

		wait := rand.N(ceiling)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}

		ceiling *= 2
		if ceiling > retryMaxCeiling {
			ceiling = retryMaxCeiling
		}
	}

	return nil
}
