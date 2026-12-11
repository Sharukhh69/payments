package notification

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sharukhh69/payment/internal/notification/notificationdb"
	"github.com/sharukhh69/payment/internal/platform/apperr"
)

// DeadLetter represents a failed notification parked for operator inspection and replay.
type DeadLetter struct {
	ID           uuid.UUID       `json:"id"`
	EventID      uuid.UUID       `json:"event_id"`
	EventType    string          `json:"event_type"`
	Subject      string          `json:"subject"`
	Payload      json.RawMessage `json:"payload"`
	AttemptCount int32           `json:"attempt_count"`
	LastError    string          `json:"last_error"`
	Status       string          `json:"status"`
	CreatedAt    time.Time       `json:"created_at"`
	UpdatedAt    time.Time       `json:"updated_at"`
	ResolvedAt   *time.Time      `json:"resolved_at,omitempty"`
}

// UpsertDeadLetterParams holds the fields required to park or update a DLQ record.
type UpsertDeadLetterParams struct {
	EventID      uuid.UUID
	EventType    string
	Subject      string
	Payload      json.RawMessage
	AttemptCount int32
	LastError    string
}

// Store persists idempotent consumer deduplication state and dead-lettered notifications.
type Store interface {
	HasProcessed(ctx context.Context, eventID uuid.UUID) (bool, error)
	MarkProcessed(ctx context.Context, eventID uuid.UUID, eventType, subject string) error
	UpsertDeadLetter(ctx context.Context, p UpsertDeadLetterParams) (DeadLetter, error)
	GetDeadLetter(ctx context.Context, id uuid.UUID) (DeadLetter, error)
	ListDeadLetters(ctx context.Context, status string, limit, offset int32) ([]DeadLetter, error)
	ListPendingDeadLetters(ctx context.Context, limit int32) ([]DeadLetter, error)
	MarkDeadLetterResolved(ctx context.Context, id uuid.UUID) (DeadLetter, error)
	RecordDeadLetterRetryFailure(ctx context.Context, id uuid.UUID, lastErr string) (DeadLetter, error)
}

// PostgresStore implements Store using PostgreSQL via sqlc.
type PostgresStore struct {
	pool *pgxpool.Pool
	q    *notificationdb.Queries
}

// NewPostgresStore creates a PostgresStore backed by pool.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{
		pool: pool,
		q:    notificationdb.New(pool),
	}
}

func (s *PostgresStore) HasProcessed(ctx context.Context, eventID uuid.UUID) (bool, error) {
	ok, err := s.q.HasProcessedEvent(ctx, eventID)
	if err != nil {
		return false, fmt.Errorf("check processed event: %w", err)
	}
	return ok, nil
}

func (s *PostgresStore) MarkProcessed(ctx context.Context, eventID uuid.UUID, eventType, subject string) error {
	if err := s.q.MarkEventProcessed(ctx, notificationdb.MarkEventProcessedParams{
		EventID:   eventID,
		EventType: eventType,
		Subject:   subject,
	}); err != nil {
		return fmt.Errorf("mark event processed: %w", err)
	}
	return nil
}

func (s *PostgresStore) UpsertDeadLetter(ctx context.Context, p UpsertDeadLetterParams) (DeadLetter, error) {
	row, err := s.q.UpsertDeadLetter(ctx, notificationdb.UpsertDeadLetterParams{
		EventID:      p.EventID,
		EventType:    p.EventType,
		Subject:      p.Subject,
		Payload:      p.Payload,
		AttemptCount: p.AttemptCount,
		LastError:    p.LastError,
	})
	if err != nil {
		return DeadLetter{}, fmt.Errorf("upsert dead letter: %w", err)
	}
	return toDeadLetter(row), nil
}

func (s *PostgresStore) GetDeadLetter(ctx context.Context, id uuid.UUID) (DeadLetter, error) {
	row, err := s.q.GetDeadLetter(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DeadLetter{}, apperr.ErrNotFound
		}
		return DeadLetter{}, fmt.Errorf("get dead letter: %w", err)
	}
	return toDeadLetter(row), nil
}

func (s *PostgresStore) ListDeadLetters(ctx context.Context, status string, limit, offset int32) ([]DeadLetter, error) {
	rows, err := s.q.ListDeadLetters(ctx, notificationdb.ListDeadLettersParams{
		Status: status,
		Lim:    limit,
		Off:    offset,
	})
	if err != nil {
		return nil, fmt.Errorf("list dead letters: %w", err)
	}
	out := make([]DeadLetter, 0, len(rows))
	for _, r := range rows {
		out = append(out, toDeadLetter(r))
	}
	return out, nil
}

func (s *PostgresStore) ListPendingDeadLetters(ctx context.Context, limit int32) ([]DeadLetter, error) {
	rows, err := s.q.ListPendingDeadLetters(ctx, limit)
	if err != nil {
		return nil, fmt.Errorf("list pending dead letters: %w", err)
	}
	out := make([]DeadLetter, 0, len(rows))
	for _, r := range rows {
		out = append(out, toDeadLetter(r))
	}
	return out, nil
}

func (s *PostgresStore) MarkDeadLetterResolved(ctx context.Context, id uuid.UUID) (DeadLetter, error) {
	row, err := s.q.MarkDeadLetterResolved(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DeadLetter{}, apperr.ErrNotFound
		}
		return DeadLetter{}, fmt.Errorf("mark dead letter resolved: %w", err)
	}
	return toDeadLetter(row), nil
}

func (s *PostgresStore) RecordDeadLetterRetryFailure(ctx context.Context, id uuid.UUID, lastErr string) (DeadLetter, error) {
	row, err := s.q.RecordDeadLetterRetryFailure(ctx, notificationdb.RecordDeadLetterRetryFailureParams{
		ID:        id,
		LastError: lastErr,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return DeadLetter{}, apperr.ErrNotFound
		}
		return DeadLetter{}, fmt.Errorf("record dead letter retry failure: %w", err)
	}
	return toDeadLetter(row), nil
}

func toDeadLetter(r notificationdb.DeadLetter) DeadLetter {
	return DeadLetter{
		ID:           r.ID,
		EventID:      r.EventID,
		EventType:    r.EventType,
		Subject:      r.Subject,
		Payload:      r.Payload,
		AttemptCount: r.AttemptCount,
		LastError:    r.LastError,
		Status:       r.Status,
		CreatedAt:    r.CreatedAt,
		UpdatedAt:    r.UpdatedAt,
		ResolvedAt:   r.ResolvedAt,
	}
}
