package webhook

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"time"

	"github.com/sharukhh69/payment/internal/platform/events"
)

const (
	defaultMaxAttempts = 5
	defaultHTTPTimeout = 5 * time.Second
	defaultBaseBackoff = time.Second
	defaultMaxBackoff  = 30 * time.Second
)

// DispatcherOption configures a Dispatcher.
type DispatcherOption func(*Dispatcher)

// WithHTTPClient overrides the HTTP client used for outbound webhook requests.
func WithHTTPClient(c *http.Client) DispatcherOption {
	return func(d *Dispatcher) {
		if c != nil {
			d.client = c
		}
	}
}

// WithMaxAttempts overrides the maximum delivery attempts before marking failed (DLQ).
func WithMaxAttempts(n int) DispatcherOption {
	return func(d *Dispatcher) {
		if n > 0 {
			d.maxAttempts = n
		}
	}
}

// WithBackoff overrides the base and max retry backoff durations.
func WithBackoff(base, maxDelay time.Duration) DispatcherOption {
	return func(d *Dispatcher) {
		if base > 0 {
			d.baseBackoff = base
		}
		if maxDelay >= base {
			d.maxBackoff = maxDelay
		}
	}
}

// WithMetrics attaches Prometheus metrics to Dispatcher.
func WithMetrics(m *Metrics) DispatcherOption {
	return func(d *Dispatcher) {
		d.metrics = m
	}
}

// WithClock overrides time.Now for deterministic unit tests.
func WithClock(now func() time.Time) DispatcherOption {
	return func(d *Dispatcher) {
		if now != nil {
			d.now = now
		}
	}
}

// Dispatcher signs and delivers domain events to matching webhook subscriptions,
// scheduling exponential-backoff retries on transient failures and marking
// exhausted deliveries as failed (DLQ).
type Dispatcher struct {
	store       Store
	client      *http.Client
	logger      *slog.Logger
	metrics     *Metrics
	maxAttempts int
	baseBackoff time.Duration
	maxBackoff  time.Duration
	now         func() time.Time
}

// NewDispatcher creates a Dispatcher backed by store.
func NewDispatcher(store Store, logger *slog.Logger, opts ...DispatcherOption) *Dispatcher {
	d := &Dispatcher{
		store:       store,
		client:      &http.Client{Timeout: defaultHTTPTimeout},
		logger:      logger,
		maxAttempts: defaultMaxAttempts,
		baseBackoff: defaultBaseBackoff,
		maxBackoff:  defaultMaxBackoff,
		now:         func() time.Time { return time.Now().UTC() },
	}
	for _, opt := range opts {
		opt(d)
	}
	return d
}

// DispatchEvent records deliveries for all active subscriptions matching ev.Type
// and attempts immediate initial delivery for each.
func (d *Dispatcher) DispatchEvent(ctx context.Context, rawPayload []byte) error {
	var ev events.Event
	if err := json.Unmarshal(rawPayload, &ev); err != nil {
		return fmt.Errorf("unmarshal webhook event: %w", err)
	}

	subs, err := d.store.ListActiveSubscriptions(ctx)
	if err != nil {
		return err
	}

	for _, sub := range subs {
		if !sub.MatchesEvent(ev.Type) {
			continue
		}
		del, created, err := d.store.CreateDelivery(ctx, sub.ID, ev.ID, ev.Type, rawPayload, d.maxAttempts)
		if err != nil {
			return err
		}
		if !created {
			continue
		}
		d.deliverOne(ctx, sub, del)
	}
	return nil
}

// ProcessDue polls for pending deliveries whose next_retry_at <= now and attempts delivery.
func (d *Dispatcher) ProcessDue(ctx context.Context, limit int) (int, error) {
	due, err := d.store.ListDueDeliveries(ctx, d.now(), limit)
	if err != nil {
		return 0, err
	}
	if len(due) == 0 {
		return 0, nil
	}

	subs, err := d.store.ListSubscriptions(ctx)
	if err != nil {
		return 0, err
	}
	subMap := make(map[uuidMapKey]Subscription, len(subs))
	for _, s := range subs {
		subMap[uuidMapKey(s.ID)] = s
	}

	processed := 0
	for _, del := range due {
		sub, ok := subMap[uuidMapKey(del.SubscriptionID)]
		if !ok || !sub.Active {
			_, _ = d.store.MarkFailed(ctx, del.ID, nil, "subscription inactive or deleted")
			processed++
			continue
		}
		d.deliverOne(ctx, sub, del)
		processed++
	}
	return processed, nil
}

type uuidMapKey [16]byte

func (d *Dispatcher) deliverOne(ctx context.Context, sub Subscription, del Delivery) {
	start := d.now()
	tsHeader, sigHeader := Sign(sub.Secret, start, del.Payload)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.URL, bytes.NewReader(del.Payload))
	if err != nil {
		d.handleFailure(ctx, del, nil, fmt.Sprintf("build request: %v", err), start)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set(HeaderWebhookID, del.ID.String())
	req.Header.Set(HeaderWebhookEvent, del.EventType)
	req.Header.Set(HeaderSignatureTimestamp, tsHeader)
	req.Header.Set(HeaderSignatureHMAC, sigHeader)

	resp, err := d.client.Do(req)
	if err != nil {
		d.handleFailure(ctx, del, nil, err.Error(), start)
		return
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()

	code := resp.StatusCode
	if code >= 200 && code < 300 {
		if _, markErr := d.store.MarkDelivered(ctx, del.ID, code); markErr != nil && d.logger != nil {
			d.logger.WarnContext(ctx, "mark webhook delivered failed", "delivery_id", del.ID, "err", markErr)
		}
		d.recordMetric(del.EventType, StatusDelivered, start)
		return
	}

	d.handleFailure(ctx, del, &code, fmt.Sprintf("unexpected HTTP status %d", code), start)
}

func (d *Dispatcher) handleFailure(ctx context.Context, del Delivery, statusCode *int, errMsg string, start time.Time) {
	nextAttempt := del.Attempts + 1
	if nextAttempt >= del.MaxAttempts {
		if _, err := d.store.MarkFailed(ctx, del.ID, statusCode, errMsg); err != nil && d.logger != nil {
			d.logger.WarnContext(ctx, "mark webhook failed error", "delivery_id", del.ID, "err", err)
		}
		d.recordMetric(del.EventType, StatusFailed, start)
		if d.metrics != nil {
			d.metrics.dlq.WithLabelValues(del.EventType).Inc()
		}
		if d.logger != nil {
			d.logger.ErrorContext(ctx, "webhook delivery exhausted retries; moved to failed/DLQ",
				"delivery_id", del.ID,
				"subscription_id", del.SubscriptionID,
				"event_type", del.EventType,
				"attempts", nextAttempt,
				"err", errMsg,
			)
		}
		return
	}

	delay := d.backoffDelay(nextAttempt)
	nextRetryAt := d.now().Add(delay)
	if _, err := d.store.ScheduleRetry(ctx, del.ID, statusCode, errMsg, nextRetryAt); err != nil && d.logger != nil {
		d.logger.WarnContext(ctx, "schedule webhook retry failed", "delivery_id", del.ID, "err", err)
	}
	d.recordMetric(del.EventType, "retry", start)
	if d.logger != nil {
		d.logger.WarnContext(ctx, "webhook delivery failed; scheduled retry",
			"delivery_id", del.ID,
			"subscription_id", del.SubscriptionID,
			"event_type", del.EventType,
			"attempt", nextAttempt,
			"next_retry_at", nextRetryAt,
			"err", errMsg,
		)
	}
}

func (d *Dispatcher) backoffDelay(attempt int) time.Duration {
	delay := d.baseBackoff
	for i := 1; i < attempt; i++ {
		if delay >= d.maxBackoff/2 {
			return d.maxBackoff
		}
		delay *= 2
	}
	if delay > d.maxBackoff {
		return d.maxBackoff
	}
	return delay
}

func (d *Dispatcher) recordMetric(eventType, status string, start time.Time) {
	if d.metrics == nil {
		return
	}
	d.metrics.deliveries.WithLabelValues(eventType, status).Inc()
	d.metrics.duration.WithLabelValues(eventType, status).Observe(d.now().Sub(start).Seconds())
}
