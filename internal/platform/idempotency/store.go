package idempotency

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/postgres"
)

const leaseTimeout = time.Minute

var (
	// ErrKeyReused is returned when an idempotency key is reused with a different payload.
	ErrKeyReused = httpx.NewError(
		http.StatusUnprocessableEntity,
		"idempotency_key_reused",
		"idempotency key was already used with a different request payload",
	)
	// ErrInProgress is returned when a concurrent request with the same key is still running.
	ErrInProgress = httpx.NewError(
		http.StatusConflict,
		"request_in_progress",
		"a request with this Idempotency-Key is currently in progress",
	)
)

// Store coordinates idempotent request execution backed by Postgres and an
// optional fail-open Redis cache.
type Store struct {
	pool *pgxpool.Pool
	rdb  *redis.Client
}

// NewStore creates an idempotency Store. rdb may be nil.
func NewStore(pool *pgxpool.Pool, rdb *redis.Client) *Store {
	return &Store{pool: pool, rdb: rdb}
}

// Run executes work at most once per (key.Scope, key.Value).
func (s *Store) Run(ctx context.Context, key Key, work func(ctx context.Context, tx pgx.Tx) (Response, error)) (Response, error) {
	if cached, ok := getFromCache(ctx, s.rdb, key); ok {
		if !bytes.Equal(cached.Fingerprint, key.Fingerprint) {
			return Response{}, ErrKeyReused
		}
		return Response{
			StatusCode: cached.Status,
			Body:       cached.Body,
			Replayed:   true,
		}, nil
	}

	replay, err := s.claim(ctx, key)
	if err != nil {
		return Response{}, err
	}
	if replay != nil {
		return *replay, nil
	}

	var resp Response
	err = postgres.Retry(ctx, func() error {
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			return fmt.Errorf("begin idempotency work tx: %w", err)
		}
		defer tx.Rollback(ctx)

		res, err := work(ctx, tx)
		if err != nil {
			return err
		}

		tag, err := tx.Exec(ctx, `
			UPDATE idempotency_keys
			SET status = 'completed',
				response_code = $3,
				response_body = $4,
				completed_at = now()
			WHERE scope = $1 AND key = $2 AND status = 'in_progress'
		`, key.Scope, key.Value, res.StatusCode, res.Body)
		if err != nil {
			return fmt.Errorf("complete idempotency key: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return httpx.NewError(
				http.StatusConflict,
				"request_in_progress",
				"idempotency key claim was lost",
			)
		}

		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit idempotency work tx: %w", err)
		}
		resp = res
		return nil
	})
	if err != nil {
		s.releaseClaim(context.WithoutCancel(ctx), key)
		return Response{}, err
	}

	setInCache(ctx, s.rdb, key, resp)
	return resp, nil
}

func (s *Store) claim(ctx context.Context, key Key) (*Response, error) {
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("begin idempotency claim tx: %w", err)
	}
	defer tx.Rollback(ctx)

	tag, err := tx.Exec(ctx, `
		INSERT INTO idempotency_keys (scope, key, fingerprint, status, expires_at)
		VALUES ($1, $2, $3, 'in_progress', now() + interval '24 hours')
		ON CONFLICT (scope, key) DO NOTHING
	`, key.Scope, key.Value, key.Fingerprint)
	if err != nil {
		return nil, fmt.Errorf("insert idempotency key: %w", err)
	}

	if tag.RowsAffected() == 1 {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit idempotency claim: %w", err)
		}
		return nil, nil
	}

	var (
		fp       []byte
		status   string
		code     *int
		body     []byte
		lockedAt time.Time
	)
	err = tx.QueryRow(ctx, `
		SELECT fingerprint, status, response_code, response_body, locked_at
		FROM idempotency_keys
		WHERE scope = $1 AND key = $2
		FOR UPDATE
	`, key.Scope, key.Value).Scan(&fp, &status, &code, &body, &lockedAt)
	if err != nil {
		return nil, fmt.Errorf("select existing idempotency key: %w", err)
	}

	if !bytes.Equal(fp, key.Fingerprint) {
		return nil, ErrKeyReused
	}

	if status == "completed" {
		if err := tx.Commit(ctx); err != nil {
			return nil, fmt.Errorf("commit idempotency read: %w", err)
		}
		res := Response{
			StatusCode: *code,
			Body:       body,
			Replayed:   true,
		}
		setInCache(ctx, s.rdb, key, res)
		return &res, nil
	}

	if time.Since(lockedAt) < leaseTimeout {
		return nil, ErrInProgress
	}

	// Take over abandoned lease >= 1 minute old.
	if _, err := tx.Exec(ctx, `
		UPDATE idempotency_keys
		SET locked_at = now()
		WHERE scope = $1 AND key = $2
	`, key.Scope, key.Value); err != nil {
		return nil, fmt.Errorf("take over idempotency lease: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit idempotency lease takeover: %w", err)
	}
	return nil, nil
}

func (s *Store) releaseClaim(ctx context.Context, key Key) {
	delCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	_, _ = s.pool.Exec(delCtx, `
		DELETE FROM idempotency_keys
		WHERE scope = $1 AND key = $2 AND status = 'in_progress'
	`, key.Scope, key.Value)
}

// Cleanup periodically deletes expired idempotency_keys rows until ctx is canceled.
func (s *Store) Cleanup(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			cleanCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			_, _ = s.pool.Exec(cleanCtx, `DELETE FROM idempotency_keys WHERE expires_at < now()`)
			cancel()
		}
	}
}
