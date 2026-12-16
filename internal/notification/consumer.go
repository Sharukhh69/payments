package notification

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/sharukhh69/payment/internal/platform/events"
	"github.com/sharukhh69/payment/internal/platform/telemetry"
)

// BackoffDelay computes exponential backoff with full/equal jitter for a 1-based attempt.
func BackoffDelay(attempt int, base, maxDelay time.Duration) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if base <= 0 {
		base = time.Second
	}
	if maxDelay < base {
		maxDelay = base
	}

	delay := base
	for i := 1; i < attempt; i++ {
		if delay >= maxDelay/2 {
			delay = maxDelay
			break
		}
		delay *= 2
	}
	if delay > maxDelay {
		delay = maxDelay
	}

	// Equal jitter: [delay/2, delay]
	half := delay / 2
	if half <= 0 {
		return delay
	}
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

// Consumer subscribes to NATS JetStream streams, processes events via Service,
// retries transient failures with exponential backoff + jitter, and parks
// exhausted messages in the Dead-Letter Queue.
type Consumer struct {
	svc        *Service
	store      Store
	js         jetstream.JetStream
	logger     *slog.Logger
	metrics    *Metrics
	maxRetries int
	baseDelay  time.Duration
	maxDelay   time.Duration
	onEvent    func(ctx context.Context, subject string, data []byte)
}

// SetEventHook registers a callback invoked after an event is processed successfully.
func (c *Consumer) SetEventHook(fn func(ctx context.Context, subject string, data []byte)) {
	c.onEvent = fn
}

// SetMetrics attaches Prometheus consumer/DLQ metrics to Consumer.
func (c *Consumer) SetMetrics(m *Metrics) {
	c.metrics = m
}

// NewConsumer creates a JetStream Consumer.
func NewConsumer(
	svc *Service,
	store Store,
	js jetstream.JetStream,
	logger *slog.Logger,
	maxRetries int,
	baseDelay, maxDelay time.Duration,
) *Consumer {
	if maxRetries < 1 {
		maxRetries = 5
	}
	return &Consumer{
		svc:        svc,
		store:      store,
		js:         js,
		logger:     logger,
		maxRetries: maxRetries,
		baseDelay:  baseDelay,
		maxDelay:   maxDelay,
	}
}

// HandleMessage processes a single JetStream message with retry/backoff and DLQ handoff.
func (c *Consumer) HandleMessage(ctx context.Context, msg jetstream.Msg) {
	msgCtx := telemetry.ExtractNATS(ctx, msg.Headers())
	if !trace.SpanContextFromContext(msgCtx).IsValid() {
		var env struct {
			TraceParent string `json:"traceparent"`
		}
		if json.Unmarshal(msg.Data(), &env) == nil && env.TraceParent != "" {
			msgCtx = telemetry.ContextFromTraceParent(msgCtx, env.TraceParent)
		}
	}

	msgCtx, span := otel.Tracer("notification").Start(msgCtx, "notification.consume "+msg.Subject(),
		trace.WithSpanKind(trace.SpanKindConsumer),
		trace.WithAttributes(
			attribute.String("messaging.system", "nats"),
			attribute.String("messaging.destination.name", msg.Subject()),
		),
	)
	defer span.End()

	attempt := 1
	if meta, err := msg.Metadata(); err == nil && meta != nil && meta.NumDelivered > 0 {
		attempt = int(meta.NumDelivered)
	}

	err := c.svc.ProcessEvent(msgCtx, msg.Subject(), msg.Data())
	if err == nil {
		if c.onEvent != nil {
			c.onEvent(msgCtx, msg.Subject(), msg.Data())
		}
		if c.metrics != nil {
			c.metrics.consumerTotal.WithLabelValues(msg.Subject(), "acked").Inc()
		}
		if ackErr := msg.Ack(); ackErr != nil && c.logger != nil {
			c.logger.WarnContext(msgCtx, "failed to ack message", "subject", msg.Subject(), "err", ackErr)
		}
		return
	}

	span.RecordError(err)
	span.SetStatus(codes.Error, err.Error())

	if isPermanent(err) || attempt >= c.maxRetries {
		if dlqErr := c.sendToDLQ(msgCtx, msg.Subject(), msg.Data(), attempt, err); dlqErr != nil {
			if c.logger != nil {
				c.logger.ErrorContext(msgCtx, "failed to persist/publish DLQ; naking",
					"subject", msg.Subject(),
					"attempt", attempt,
					"dlq_err", dlqErr,
					"orig_err", err,
				)
			}
			_ = msg.NakWithDelay(BackoffDelay(attempt, c.baseDelay, c.maxDelay))
			return
		}

		if c.metrics != nil {
			c.metrics.consumerTotal.WithLabelValues(msg.Subject(), "dlq").Inc()
			c.metrics.dlqItems.Inc()
		}
		if ackErr := msg.Ack(); ackErr != nil && c.logger != nil {
			c.logger.WarnContext(msgCtx, "failed to ack message after DLQ handoff", "subject", msg.Subject(), "err", ackErr)
		}
		return
	}

	if c.metrics != nil {
		c.metrics.consumerTotal.WithLabelValues(msg.Subject(), "retried").Inc()
	}
	delay := BackoffDelay(attempt, c.baseDelay, c.maxDelay)
	if c.logger != nil {
		c.logger.WarnContext(msgCtx, "notification delivery failed; scheduling retry",
			"subject", msg.Subject(),
			"attempt", attempt,
			"max_retries", c.maxRetries,
			"retry_delay", delay,
			"err", err,
		)
	}
	if nakErr := msg.NakWithDelay(delay); nakErr != nil && c.logger != nil {
		c.logger.WarnContext(msgCtx, "failed to nak message", "subject", msg.Subject(), "err", nakErr)
	}
}

func (c *Consumer) sendToDLQ(ctx context.Context, subject string, raw []byte, attempt int, cause error) error {
	eventID := uuid.New()
	eventType := "unknown"

	var ev events.Event
	if json.Unmarshal(raw, &ev) == nil {
		if ev.ID != uuid.Nil {
			eventID = ev.ID
		}
		if ev.Type != "" {
			eventType = ev.Type
		}
	}

	// Ensure payload is valid JSON for JSONB column.
	payload := json.RawMessage(raw)
	if !json.Valid(raw) {
		wrapped, _ := json.Marshal(map[string]string{"raw": string(raw)})
		payload = wrapped
	}

	if _, err := c.store.UpsertDeadLetter(ctx, UpsertDeadLetterParams{
		EventID:      eventID,
		EventType:    eventType,
		Subject:      subject,
		Payload:      payload,
		AttemptCount: int32(attempt),
		LastError:    cause.Error(),
	}); err != nil {
		return fmt.Errorf("persist dead letter: %w", err)
	}

	if c.js != nil {
		dlqEnv := DLQEnvelope{
			EventID:         eventID,
			EventType:       eventType,
			OriginalSubject: subject,
			Attempts:        attempt,
			LastError:       cause.Error(),
			FailedAt:        time.Now().UTC(),
			Payload:         payload,
		}
		dlqBytes, err := json.Marshal(dlqEnv)
		if err != nil {
			return fmt.Errorf("marshal dlq envelope: %w", err)
		}
		dlqSubject := DLQSubjectPrefix + subject
		if _, err := c.js.Publish(ctx, dlqSubject, dlqBytes, jetstream.WithMsgID("dlq-"+eventID.String())); err != nil {
			return fmt.Errorf("publish dlq message to %s: %w", dlqSubject, err)
		}
	}

	if c.logger != nil {
		c.logger.ErrorContext(ctx, "notification parked in DLQ",
			"event_id", eventID,
			"event_type", eventType,
			"subject", subject,
			"attempts", attempt,
			"err", cause,
		)
	}
	return nil
}

// StartStreamConsumer ensures a durable JetStream consumer on stream and begins consuming.
func (c *Consumer) StartStreamConsumer(ctx context.Context, stream jetstream.Stream, durable string) (jetstream.ConsumeContext, error) {
	cons, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:       durable,
		DeliverPolicy: jetstream.DeliverAllPolicy,
		AckPolicy:     jetstream.AckExplicitPolicy,
		AckWait:       30 * time.Second,
		MaxDeliver:    c.maxRetries + 1,
	})
	if err != nil {
		return nil, fmt.Errorf("create consumer %s: %w", durable, err)
	}

	cc, err := cons.Consume(func(msg jetstream.Msg) {
		c.HandleMessage(ctx, msg)
	})
	if err != nil {
		return nil, fmt.Errorf("consume %s: %w", durable, err)
	}
	return cc, nil
}
