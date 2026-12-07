package walletevents

import (
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
)

const (
	StreamName = "WALLET"

	TypeWalletCreated    = "wallet.wallet.created.v1"
	SubjectWalletCreated = "wallet.events.wallet.created.v1"

	TypeDepositCompleted    = "wallet.deposit.completed.v1"
	SubjectDepositCompleted = "wallet.events.deposit.completed.v1"

	TypeTransferCompleted    = "wallet.transfer.completed.v1"
	SubjectTransferCompleted = "wallet.events.transfer.completed.v1"
)

// StreamConfig returns the JetStream stream configuration for WALLET events.
func StreamConfig(replicas int) jetstream.StreamConfig {
	if replicas < 1 {
		replicas = 1
	}
	return jetstream.StreamConfig{
		Name:       StreamName,
		Subjects:   []string{"wallet.events.>"},
		Storage:    jetstream.FileStorage,
		Retention:  jetstream.LimitsPolicy,
		MaxAge:     30 * 24 * time.Hour,
		Duplicates: 10 * time.Minute,
		Replicas:   replicas,
	}
}

// WalletCreated is emitted when a user wallet is created.
type WalletCreated struct {
	WalletID uuid.UUID `json:"wallet_id"`
	OwnerID  uuid.UUID `json:"owner_id"`
	Currency string    `json:"currency"`
}

// DepositCompleted is emitted when a deposit transaction commits.
type DepositCompleted struct {
	TransactionID uuid.UUID `json:"transaction_id"`
	WalletID      uuid.UUID `json:"wallet_id"`
	Amount        int64     `json:"amount"`
	Currency      string    `json:"currency"`
}

// TransferCompleted is emitted when a wallet-to-wallet transfer commits.
type TransferCompleted struct {
	TransactionID uuid.UUID `json:"transaction_id"`
	FromWalletID  uuid.UUID `json:"from_wallet_id"`
	ToWalletID    uuid.UUID `json:"to_wallet_id"`
	Amount        int64     `json:"amount"`
	Currency      string    `json:"currency"`
}
