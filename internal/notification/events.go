package notification

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	DLQStreamName    = "NOTIFICATION_DLQ"
	DLQSubjectPrefix = "notification.dlq."
)

// DLQStreamConfig returns the JetStream stream configuration for dead-lettered
// notification events.
func DLQStreamConfig(replicas int) jetstream.StreamConfig {
	if replicas < 1 {
		replicas = 1
	}
	return jetstream.StreamConfig{
		Name:       DLQStreamName,
		Subjects:   []string{"notification.dlq.>"},
		Storage:    jetstream.FileStorage,
		Retention:  jetstream.LimitsPolicy,
		MaxAge:     30 * 24 * time.Hour,
		Duplicates: 10 * time.Minute,
		Replicas:   replicas,
	}
}

// DLQEnvelope is published to the NOTIFICATION_DLQ JetStream stream when an
// event exhausts its retry budget.
type DLQEnvelope struct {
	EventID         uuid.UUID       `json:"event_id"`
	EventType       string          `json:"event_type"`
	OriginalSubject string          `json:"original_subject"`
	Attempts        int             `json:"attempts"`
	LastError       string          `json:"last_error"`
	FailedAt        time.Time       `json:"failed_at"`
	Payload         json.RawMessage `json:"payload"`
}
