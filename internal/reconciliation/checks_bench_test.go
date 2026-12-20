package reconciliation

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func BenchmarkCheckTransfersAndHolds(b *testing.B) {
	const count = 200
	transfers := make([]TransferRecord, 0, count)
	holdsByID := make(map[uuid.UUID]WalletHold, count)
	txEntries := make(map[uuid.UUID][]LedgerEntry, count*2)
	transfersByID := make(map[uuid.UUID]TransferRecord, count)

	now := time.Now().UTC()
	for i := 0; i < count; i++ {
		tID := uuid.New()
		fromW := uuid.New()
		toW := uuid.New()
		holdTx := uuid.New()
		settleTx := uuid.New()

		tr := TransferRecord{
			ID:           tID,
			FromWalletID: fromW,
			ToWalletID:   toW,
			Amount:       10_000,
			Currency:     "USD",
			State:        "completed",
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		transfers = append(transfers, tr)
		transfersByID[tID] = tr
		holdsByID[tID] = WalletHold{
			ID:         tID,
			WalletID:   fromW,
			Amount:     10_000,
			Currency:   "USD",
			Status:     "captured",
			HoldTxID:   holdTx,
			SettleTxID: &settleTx,
		}
		txEntries[holdTx] = []LedgerEntry{{TransactionID: holdTx, AccountID: fromW, Direction: "debit", Amount: 10_000, Currency: "USD"}}
		txEntries[settleTx] = []LedgerEntry{{TransactionID: settleTx, AccountID: toW, Direction: "credit", Amount: 10_000, Currency: "USD"}}
	}

	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got := checkTransfersAndHolds(transfers, nil, holdsByID, txEntries, transfersByID); len(got) != 0 {
			b.Fatalf("expected 0 discrepancies, got %d", len(got))
		}
	}
}
