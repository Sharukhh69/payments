package wallet_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/platform/events"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/wallet"
	"github.com/sharukhh69/payment/internal/wallet/walletevents"
)

func TestOutboxEventsWrittenAndRolledBackAtomically(t *testing.T) {
	dsn := os.Getenv("WALLET_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("WALLET_TEST_DATABASE_URL not set")
	}

	ctx := context.Background()
	pool, err := postgres.NewPool(ctx, dsn, 10)
	if err != nil {
		t.Fatalf("NewPool: %v", err)
	}
	t.Cleanup(pool.Close)

	store := wallet.NewStore(pool)
	svc := wallet.NewService(store)

	countOutbox := func(aggID uuid.UUID, evType string) int {
		var n int
		err := pool.QueryRow(ctx, `
			SELECT count(*)
			FROM outbox
			WHERE (payload->>'aggregate_id')::uuid = $1
			  AND payload->>'type' = $2
		`, aggID, evType).Scan(&n)
		if err != nil {
			t.Fatalf("countOutbox: %v", err)
		}
		return n
	}

	// 1. CreateWallet -> 1 wallet.wallet.created.v1 outbox row
	w1, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(1): %v", err)
	}
	w2, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(2): %v", err)
	}
	if got := countOutbox(w1.ID, walletevents.TypeWalletCreated); got != 1 {
		t.Fatalf("wallet.created outbox count = %d, want 1", got)
	}

	// 2. Deposit -> 1 wallet.deposit.completed.v1 outbox row
	if _, err := svc.Deposit(ctx, w1.ID, wallet.Money{Amount: 1000, Currency: "USD"}); err != nil {
		t.Fatalf("Deposit: %v", err)
	}
	if got := countOutbox(w1.ID, walletevents.TypeDepositCompleted); got != 1 {
		t.Fatalf("deposit.completed outbox count = %d, want 1", got)
	}

	// 3. Failed transfer (insufficient funds) -> 0 transfer.completed outbox rows
	if _, err := svc.Transfer(ctx, w1.ID.String(), w2.ID.String(), wallet.Money{Amount: 5000, Currency: "USD"}); !errors.Is(err, wallet.ErrInsufficientFunds) {
		t.Fatalf("expected ErrInsufficientFunds, got %v", err)
	}
	if got := countOutbox(w1.ID, walletevents.TypeTransferCompleted); got != 0 {
		t.Fatalf("failed transfer wrote %d outbox rows, want 0", got)
	}

	// 4. Successful transfer -> 1 wallet.transfer.completed.v1 outbox row with valid Event envelope
	if _, err := svc.Transfer(ctx, w1.ID.String(), w2.ID.String(), wallet.Money{Amount: 400, Currency: "USD"}); err != nil {
		t.Fatalf("Transfer: %v", err)
	}
	if got := countOutbox(w1.ID, walletevents.TypeTransferCompleted); got != 1 {
		t.Fatalf("transfer.completed outbox count = %d, want 1", got)
	}

	var rawPayload []byte
	if err := pool.QueryRow(ctx, `
		SELECT payload
		FROM outbox
		WHERE (payload->>'aggregate_id')::uuid = $1
		  AND payload->>'type' = $2
	`, w1.ID, walletevents.TypeTransferCompleted).Scan(&rawPayload); err != nil {
		t.Fatalf("select transfer outbox payload: %v", err)
	}
	var ev events.Event
	if err := json.Unmarshal(rawPayload, &ev); err != nil {
		t.Fatalf("unmarshal event: %v", err)
	}
	if ev.ID.Version() != 7 {
		t.Errorf("expected UUIDv7 event ID, got version %d", ev.ID.Version())
	}
}
