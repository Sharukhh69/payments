package webhook

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sharukhh69/payment/internal/notification/notificationdb"
	"github.com/sharukhh69/payment/internal/platform/apperr"
)

const (
	StatusPending   = "pending"
	StatusDelivered = "delivered"
	StatusFailed    = "failed"
)

// Subscription configures an outbound webhook target and its HMAC signing secret.
type Subscription struct {
	ID         uuid.UUID `json:"id"`
	URL        string    `json:"url"`
	Secret     string    `json:"-"`
	EventTypes []string  `json:"event_types"`
	Active     bool      `json:"active"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// MatchesEvent reports whether sub is active and subscribed to eventType.
// An empty EventTypes slice acts as a wildcard matching all events.
func (s Subscription) MatchesEvent(eventType string) bool {
	if !s.Active {
		return false
	}
	if len(s.EventTypes) == 0 {
		return true
	}
	return slices.Contains(s.EventTypes, eventType)
}

// Delivery tracks an individual webhook delivery attempt lifecycle.
type Delivery struct {
	ID             uuid.UUID       `json:"id"`
	SubscriptionID uuid.UUID       `json:"subscription_id"`
	EventID        uuid.UUID       `json:"event_id"`
	EventType      string          `json:"event_type"`
	Payload        json.RawMessage `json:"payload"`
	Status         string          `json:"status"`
	Attempts       int             `json:"attempts"`
	MaxAttempts    int             `json:"max_attempts"`
	LastStatusCode *int            `json:"last_status_code,omitempty"`
	LastError      *string         `json:"last_error,omitempty"`
	NextRetryAt    time.Time       `json:"next_retry_at"`
	DeliveredAt    *time.Time      `json:"delivered_at,omitempty"`
	CreatedAt      time.Time       `json:"created_at"`
	UpdatedAt      time.Time       `json:"updated_at"`
}

// CreateSubscriptionParams holds inputs for registering a webhook subscription.
type CreateSubscriptionParams struct {
	URL        string
	Secret     string
	EventTypes []string
	Active     bool
}

// Store persists webhook subscriptions and delivery state.
type Store interface {
	CreateSubscription(ctx context.Context, p CreateSubscriptionParams) (Subscription, error)
	ListSubscriptions(ctx context.Context) ([]Subscription, error)
	ListActiveSubscriptions(ctx context.Context) ([]Subscription, error)
	DeactivateSubscription(ctx context.Context, id uuid.UUID) (Subscription, error)

	CreateDelivery(ctx context.Context, subID, eventID uuid.UUID, eventType string, payload []byte, maxAttempts int) (Delivery, bool, error)
	ListDueDeliveries(ctx context.Context, now time.Time, limit int) ([]Delivery, error)
	MarkDelivered(ctx context.Context, id uuid.UUID, statusCode int) (Delivery, error)
	ScheduleRetry(ctx context.Context, id uuid.UUID, statusCode *int, errMsg string, nextRetryAt time.Time) (Delivery, error)
	MarkFailed(ctx context.Context, id uuid.UUID, statusCode *int, errMsg string) (Delivery, error)
	ListRecentDeliveries(ctx context.Context, limit int) ([]Delivery, error)
}

// PostgresStore implements Store using notificationdb over pgxpool.Pool.
type PostgresStore struct {
	pool *pgxpool.Pool
	q    *notificationdb.Queries
}

// NewPostgresStore creates a Postgres-backed webhook Store.
func NewPostgresStore(pool *pgxpool.Pool) *PostgresStore {
	return &PostgresStore{
		pool: pool,
		q:    notificationdb.New(pool),
	}
}

func toSubscription(row notificationdb.WebhookSubscription) Subscription {
	return Subscription{
		ID:         row.ID,
		URL:        row.Url,
		Secret:     row.Secret,
		EventTypes: row.EventTypes,
		Active:     row.Active,
		CreatedAt:  row.CreatedAt,
		UpdatedAt:  row.UpdatedAt,
	}
}

func toDelivery(row notificationdb.WebhookDelivery) Delivery {
	var code *int
	if row.LastStatusCode.Valid {
		v := int(row.LastStatusCode.Int32)
		code = &v
	}
	var errStr *string
	if row.LastError.Valid {
		s := row.LastError.String
		errStr = &s
	}
	return Delivery{
		ID:             row.ID,
		SubscriptionID: row.SubscriptionID,
		EventID:        row.EventID,
		EventType:      row.EventType,
		Payload:        row.Payload,
		Status:         row.Status,
		Attempts:       int(row.Attempts),
		MaxAttempts:    int(row.MaxAttempts),
		LastStatusCode: code,
		LastError:      errStr,
		NextRetryAt:    row.NextRetryAt,
		DeliveredAt:    row.DeliveredAt,
		CreatedAt:      row.CreatedAt,
		UpdatedAt:      row.UpdatedAt,
	}
}

func (s *PostgresStore) CreateSubscription(ctx context.Context, p CreateSubscriptionParams) (Subscription, error) {
	eventTypes := p.EventTypes
	if eventTypes == nil {
		eventTypes = []string{}
	}
	row, err := s.q.CreateWebhookSubscription(ctx, notificationdb.CreateWebhookSubscriptionParams{
		Url:        p.URL,
		Secret:     p.Secret,
		EventTypes: eventTypes,
		Active:     p.Active,
	})
	if err != nil {
		return Subscription{}, fmt.Errorf("create webhook subscription: %w", err)
	}
	return toSubscription(row), nil
}

func (s *PostgresStore) ListSubscriptions(ctx context.Context) ([]Subscription, error) {
	rows, err := s.q.ListWebhookSubscriptions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list webhook subscriptions: %w", err)
	}
	out := make([]Subscription, 0, len(rows))
	for _, r := range rows {
		out = append(out, toSubscription(r))
	}
	return out, nil
}

func (s *PostgresStore) ListActiveSubscriptions(ctx context.Context) ([]Subscription, error) {
	rows, err := s.q.ListActiveWebhookSubscriptions(ctx)
	if err != nil {
		return nil, fmt.Errorf("list active webhook subscriptions: %w", err)
	}
	out := make([]Subscription, 0, len(rows))
	for _, r := range rows {
		out = append(out, toSubscription(r))
	}
	return out, nil
}

func (s *PostgresStore) DeactivateSubscription(ctx context.Context, id uuid.UUID) (Subscription, error) {
	row, err := s.q.DeactivateWebhookSubscription(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Subscription{}, fmt.Errorf("webhook subscription %w", apperr.ErrNotFound)
		}
		return Subscription{}, fmt.Errorf("deactivate webhook subscription: %w", err)
	}
	return toSubscription(row), nil
}

func (s *PostgresStore) CreateDelivery(ctx context.Context, subID, eventID uuid.UUID, eventType string, payload []byte, maxAttempts int) (Delivery, bool, error) {
	if maxAttempts < 1 {
		maxAttempts = 5
	}
	row, err := s.q.CreateWebhookDelivery(ctx, notificationdb.CreateWebhookDeliveryParams{
		SubscriptionID: subID,
		EventID:        eventID,
		EventType:      eventType,
		Payload:        payload,
		MaxAttempts:    int32(maxAttempts),
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return Delivery{}, false, nil
		}
		return Delivery{}, false, fmt.Errorf("create webhook delivery: %w", err)
	}
	return toDelivery(row), true, nil
}

func (s *PostgresStore) ListDueDeliveries(ctx context.Context, _ time.Time, limit int) ([]Delivery, error) {
	if limit <= 0 {
		limit = 50
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return nil, fmt.Errorf("begin due deliveries tx: %w", err)
	}
	defer tx.Rollback(ctx)

	rows, err := s.q.WithTx(tx).ListDueWebhookDeliveries(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("list due webhook deliveries: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("commit due deliveries tx: %w", err)
	}
	out := make([]Delivery, 0, len(rows))
	for _, r := range rows {
		out = append(out, toDelivery(r))
	}
	return out, nil
}

func (s *PostgresStore) MarkDelivered(ctx context.Context, id uuid.UUID, statusCode int) (Delivery, error) {
	row, err := s.q.MarkWebhookDelivered(ctx, notificationdb.MarkWebhookDeliveredParams{
		ID:             id,
		LastStatusCode: pgtype.Int4{Int32: int32(statusCode), Valid: true},
	})
	if err != nil {
		return Delivery{}, fmt.Errorf("mark webhook delivered: %w", err)
	}
	return toDelivery(row), nil
}

func (s *PostgresStore) ScheduleRetry(ctx context.Context, id uuid.UUID, statusCode *int, errMsg string, nextRetryAt time.Time) (Delivery, error) {
	var code pgtype.Int4
	if statusCode != nil {
		code = pgtype.Int4{Int32: int32(*statusCode), Valid: true}
	}
	row, err := s.q.ScheduleWebhookRetry(ctx, notificationdb.ScheduleWebhookRetryParams{
		ID:             id,
		LastStatusCode: code,
		LastError:      pgtype.Text{String: errMsg, Valid: true},
		NextRetryAt:    nextRetryAt,
	})
	if err != nil {
		return Delivery{}, fmt.Errorf("schedule webhook retry: %w", err)
	}
	return toDelivery(row), nil
}

func (s *PostgresStore) MarkFailed(ctx context.Context, id uuid.UUID, statusCode *int, errMsg string) (Delivery, error) {
	var code pgtype.Int4
	if statusCode != nil {
		code = pgtype.Int4{Int32: int32(*statusCode), Valid: true}
	}
	row, err := s.q.MarkWebhookFailed(ctx, notificationdb.MarkWebhookFailedParams{
		ID:             id,
		LastStatusCode: code,
		LastError:      pgtype.Text{String: errMsg, Valid: true},
	})
	if err != nil {
		return Delivery{}, fmt.Errorf("mark webhook failed: %w", err)
	}
	return toDelivery(row), nil
}

func (s *PostgresStore) ListRecentDeliveries(ctx context.Context, limit int) ([]Delivery, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.q.ListRecentWebhookDeliveries(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("list recent webhook deliveries: %w", err)
	}
	out := make([]Delivery, 0, len(rows))
	for _, r := range rows {
		out = append(out, toDelivery(r))
	}
	return out, nil
}

// MemoryStore is an in-memory thread-safe Store implementation for unit tests and local runs.
type MemoryStore struct {
	mu            sync.RWMutex
	subs          map[uuid.UUID]Subscription
	subOrder      []uuid.UUID
	deliveries    map[uuid.UUID]Delivery
	deliveryOrder []uuid.UUID
	seen          map[string]uuid.UUID
}

// NewMemoryStore creates an initialized MemoryStore.
func NewMemoryStore() *MemoryStore {
	return &MemoryStore{
		subs:       make(map[uuid.UUID]Subscription),
		deliveries: make(map[uuid.UUID]Delivery),
		seen:       make(map[string]uuid.UUID),
	}
}

func (m *MemoryStore) CreateSubscription(_ context.Context, p CreateSubscriptionParams) (Subscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	now := time.Now().UTC()
	sub := Subscription{
		ID:         uuid.New(),
		URL:        p.URL,
		Secret:     p.Secret,
		EventTypes: slices.Clone(p.EventTypes),
		Active:     p.Active,
		CreatedAt:  now,
		UpdatedAt:  now,
	}
	m.subs[sub.ID] = sub
	m.subOrder = append(m.subOrder, sub.ID)
	return sub, nil
}

func (m *MemoryStore) ListSubscriptions(_ context.Context) ([]Subscription, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Subscription, 0, len(m.subOrder))
	for i := len(m.subOrder) - 1; i >= 0; i-- {
		out = append(out, m.subs[m.subOrder[i]])
	}
	return out, nil
}

func (m *MemoryStore) ListActiveSubscriptions(_ context.Context) ([]Subscription, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]Subscription, 0, len(m.subOrder))
	for _, id := range m.subOrder {
		if sub := m.subs[id]; sub.Active {
			out = append(out, sub)
		}
	}
	return out, nil
}

func (m *MemoryStore) DeactivateSubscription(_ context.Context, id uuid.UUID) (Subscription, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	sub, ok := m.subs[id]
	if !ok {
		return Subscription{}, fmt.Errorf("webhook subscription %w", apperr.ErrNotFound)
	}
	sub.Active = false
	sub.UpdatedAt = time.Now().UTC()
	m.subs[id] = sub
	return sub, nil
}

func (m *MemoryStore) CreateDelivery(_ context.Context, subID, eventID uuid.UUID, eventType string, payload []byte, maxAttempts int) (Delivery, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	key := subID.String() + ":" + eventID.String()
	if _, exists := m.seen[key]; exists {
		return Delivery{}, false, nil
	}
	if maxAttempts < 1 {
		maxAttempts = 5
	}
	now := time.Now().UTC()
	d := Delivery{
		ID:             uuid.New(),
		SubscriptionID: subID,
		EventID:        eventID,
		EventType:      eventType,
		Payload:        slices.Clone(payload),
		Status:         StatusPending,
		Attempts:       0,
		MaxAttempts:    maxAttempts,
		NextRetryAt:    now,
		CreatedAt:      now,
		UpdatedAt:      now,
	}
	m.deliveries[d.ID] = d
	m.deliveryOrder = append(m.deliveryOrder, d.ID)
	m.seen[key] = d.ID
	return d, true, nil
}

func (m *MemoryStore) ListDueDeliveries(_ context.Context, now time.Time, limit int) ([]Delivery, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 {
		limit = 50
	}
	var out []Delivery
	for _, id := range m.deliveryOrder {
		d := m.deliveries[id]
		if d.Status == StatusPending && !d.NextRetryAt.After(now) {
			out = append(out, d)
			if len(out) >= limit {
				break
			}
		}
	}
	return out, nil
}

func (m *MemoryStore) MarkDelivered(_ context.Context, id uuid.UUID, statusCode int) (Delivery, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deliveries[id]
	if !ok {
		return Delivery{}, fmt.Errorf("delivery %w", apperr.ErrNotFound)
	}
	now := time.Now().UTC()
	d.Status = StatusDelivered
	d.Attempts++
	d.LastStatusCode = &statusCode
	d.LastError = nil
	d.DeliveredAt = &now
	d.UpdatedAt = now
	m.deliveries[id] = d
	return d, nil
}

func (m *MemoryStore) ScheduleRetry(_ context.Context, id uuid.UUID, statusCode *int, errMsg string, nextRetryAt time.Time) (Delivery, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deliveries[id]
	if !ok {
		return Delivery{}, fmt.Errorf("delivery %w", apperr.ErrNotFound)
	}
	d.Attempts++
	d.LastStatusCode = statusCode
	d.LastError = &errMsg
	d.NextRetryAt = nextRetryAt
	d.UpdatedAt = time.Now().UTC()
	m.deliveries[id] = d
	return d, nil
}

func (m *MemoryStore) MarkFailed(_ context.Context, id uuid.UUID, statusCode *int, errMsg string) (Delivery, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.deliveries[id]
	if !ok {
		return Delivery{}, fmt.Errorf("delivery %w", apperr.ErrNotFound)
	}
	d.Status = StatusFailed
	d.Attempts++
	d.LastStatusCode = statusCode
	d.LastError = &errMsg
	d.UpdatedAt = time.Now().UTC()
	m.deliveries[id] = d
	return d, nil
}

func (m *MemoryStore) ListRecentDeliveries(_ context.Context, limit int) ([]Delivery, error) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	if limit <= 0 {
		limit = 50
	}
	out := make([]Delivery, 0, min(limit, len(m.deliveryOrder)))
	for i := len(m.deliveryOrder) - 1; i >= 0 && len(out) < limit; i-- {
		out = append(out, m.deliveries[m.deliveryOrder[i]])
	}
	return out, nil
}
