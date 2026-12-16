package events

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/telemetry"
)

// Event is the versioned JSON envelope stored in the transactional outbox and
// published to NATS JetStream.
type Event struct {
	ID          uuid.UUID       `json:"id"`
	Type        string          `json:"type"`
	AggregateID uuid.UUID       `json:"aggregate_id"`
	OccurredAt  time.Time       `json:"occurred_at"`
	TraceParent string          `json:"traceparent,omitempty"`
	Data        json.RawMessage `json:"data"`
}

// New constructs an Event with a time-ordered UUIDv7 ID and UTC timestamp.
func New(eventType string, aggregateID uuid.UUID, data any) (Event, error) {
	return NewContext(context.Background(), eventType, aggregateID, data)
}

// NewContext constructs an Event and captures the active W3C traceparent from ctx.
func NewContext(ctx context.Context, eventType string, aggregateID uuid.UUID, data any) (Event, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return Event{}, fmt.Errorf("generate event uuidv7: %w", err)
	}

	var raw json.RawMessage
	switch v := data.(type) {
	case json.RawMessage:
		raw = v
	default:
		b, err := json.Marshal(data)
		if err != nil {
			return Event{}, fmt.Errorf("marshal event data: %w", err)
		}
		raw = b
	}

	return Event{
		ID:          id,
		Type:        eventType,
		AggregateID: aggregateID,
		OccurredAt:  time.Now().UTC(),
		TraceParent: telemetry.TraceParentFromContext(ctx),
		Data:        raw,
	}, nil
}
