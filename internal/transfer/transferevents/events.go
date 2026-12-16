package transferevents

import (
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	StreamName = "TRANSFER"

	TypeTransferCompleted    = "transfer.transfer.completed.v1"
	SubjectTransferCompleted = "transfer.events.transfer.completed.v1"

	TypeTransferFailed    = "transfer.transfer.failed.v1"
	SubjectTransferFailed = "transfer.events.transfer.failed.v1"
)

// StreamConfig returns the JetStream stream configuration for TRANSFER events.
func StreamConfig(replicas int) jetstream.StreamConfig {
	if replicas < 1 {
		replicas = 1
	}
	return jetstream.StreamConfig{
		Name:       StreamName,
		Subjects:   []string{"transfer.events.>"},
		Storage:    jetstream.FileStorage,
		Retention:  jetstream.LimitsPolicy,
		MaxAge:     30 * 24 * time.Hour,
		Duplicates: 10 * time.Minute,
		Replicas:   replicas,
	}
}

// TransferCompleted is emitted when a transfer saga reaches completed.
type TransferCompleted struct {
	TransferID     uuid.UUID  `json:"transfer_id"`
	UserID         uuid.UUID  `json:"user_id"`
	FromWalletID   uuid.UUID  `json:"from_wallet_id"`
	ToWalletID     uuid.UUID  `json:"to_wallet_id"`
	Amount         int64      `json:"amount"`
	Currency       string     `json:"currency"`
	TargetAmount   int64      `json:"target_amount,omitempty"`
	TargetCurrency string     `json:"target_currency,omitempty"`
	FXRate         string     `json:"fx_rate,omitempty"`
	QuotedAt       *time.Time `json:"quoted_at,omitempty"`
}

// TransferFailed is emitted when a transfer saga reaches failed or reversed.
type TransferFailed struct {
	TransferID   uuid.UUID `json:"transfer_id"`
	UserID       uuid.UUID `json:"user_id"`
	FromWalletID uuid.UUID `json:"from_wallet_id"`
	ToWalletID   uuid.UUID `json:"to_wallet_id"`
	Amount       int64     `json:"amount"`
	Currency     string    `json:"currency"`
	FinalState   string    `json:"final_state"`
	Reason       string    `json:"reason,omitempty"`
}
