package reconciliation

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestCheckPerCurrencyZeroSum(t *testing.T) {
	sums := []CurrencySum{
		{Currency: "USD", TotalDebits: 100_00, TotalCredits: 100_00},
		{Currency: "EUR", TotalDebits: 50_00, TotalCredits: 45_00},
	}

	got := checkPerCurrencyZeroSum(sums)
	if len(got) != 1 {
		t.Fatalf("expected 1 discrepancy, got %d", len(got))
	}
	d := got[0]
	if d.CheckType != CheckPerCurrencyZeroSum || d.Currency != "EUR" {
		t.Fatalf("unexpected discrepancy: %+v", d)
	}
	if d.ExpectedAmount != 50_00 || d.ActualAmount != 45_00 || d.DeltaAmount != 5_00 {
		t.Fatalf("unexpected amounts: expected=%d actual=%d delta=%d", d.ExpectedAmount, d.ActualAmount, d.DeltaAmount)
	}
}

func TestCheckAccountBalances(t *testing.T) {
	walletID := uuid.New()
	negWalletID := uuid.New()
	sysID := uuid.New()

	accounts := []AccountBalanceCheck{
		{ID: walletID, Kind: "wallet", Name: "user-1", Currency: "USD", ViewBalance: 500, ReplayedBalance: 450},
		{ID: negWalletID, Kind: "wallet", Name: "user-2", Currency: "USD", ViewBalance: -10, ReplayedBalance: -10},
		// System accounts (e.g. settlement) can legitimately have negative normal balance.
		{ID: sysID, Kind: "system", Name: "settlement", Currency: "USD", ViewBalance: -1000, ReplayedBalance: -1000},
	}

	got := checkAccountBalances(accounts)
	if len(got) != 2 {
		t.Fatalf("expected 2 discrepancies, got %d: %+v", len(got), got)
	}
	if got[0].CheckType != CheckBalanceReplay || got[0].EntityID != walletID.String() || got[0].DeltaAmount != 50 {
		t.Fatalf("unexpected first discrepancy: %+v", got[0])
	}
	if got[1].CheckType != CheckNegativeWalletBalance || got[1].EntityID != negWalletID.String() || got[1].ActualAmount != -10 {
		t.Fatalf("unexpected second discrepancy: %+v", got[1])
	}
}

func TestCheckTransfersAndHolds(t *testing.T) {
	fromW := uuid.New()
	toW := uuid.New()
	okTransferID := uuid.New()
	missingTransferID := uuid.New()
	mismatchTransferID := uuid.New()
	orphanHoldID := uuid.New()
	stuckTransferID := uuid.New()

	okHoldTx := uuid.New()
	okSettleTx := uuid.New()
	misHoldTx := uuid.New()
	misSettleTx := uuid.New()

	transfers := []TransferRecord{
		{ID: okTransferID, FromWalletID: fromW, ToWalletID: toW, Amount: 1000, Currency: "USD", State: "completed"},
		{ID: missingTransferID, FromWalletID: fromW, ToWalletID: toW, Amount: 2500, Currency: "USD", State: "completed"},
		{ID: mismatchTransferID, FromWalletID: fromW, ToWalletID: toW, Amount: 3000, Currency: "USD", State: "completed"},
	}
	stuck := []TransferRecord{
		{ID: stuckTransferID, FromWalletID: fromW, ToWalletID: toW, Amount: 500, Currency: "USD", State: "funds_held", UpdatedAt: time.Now().Add(-time.Hour)},
	}
	holdsByID := map[uuid.UUID]WalletHold{
		okTransferID:       {ID: okTransferID, WalletID: fromW, Amount: 1000, Currency: "USD", Status: "captured", HoldTxID: okHoldTx, SettleTxID: &okSettleTx},
		mismatchTransferID: {ID: mismatchTransferID, WalletID: fromW, Amount: 3000, Currency: "USD", Status: "captured", HoldTxID: misHoldTx, SettleTxID: &misSettleTx},
		orphanHoldID:       {ID: orphanHoldID, WalletID: fromW, Amount: 700, Currency: "USD", Status: "held", HoldTxID: uuid.New()},
	}
	txEntries := map[uuid.UUID][]LedgerEntry{
		okHoldTx:    {{TransactionID: okHoldTx, AccountID: fromW, Direction: "debit", Amount: 1000, Currency: "USD"}},
		okSettleTx:  {{TransactionID: okSettleTx, AccountID: toW, Direction: "credit", Amount: 1000, Currency: "USD"}},
		misHoldTx:   {{TransactionID: misHoldTx, AccountID: fromW, Direction: "debit", Amount: 3000, Currency: "USD"}},
		misSettleTx: {{TransactionID: misSettleTx, AccountID: toW, Direction: "credit", Amount: 2900, Currency: "USD"}},
	}
	transfersByID := map[uuid.UUID]TransferRecord{
		okTransferID:       transfers[0],
		missingTransferID:  transfers[1],
		mismatchTransferID: transfers[2],
	}

	got := checkTransfersAndHolds(transfers, stuck, holdsByID, txEntries, transfersByID)
	if len(got) != 4 {
		t.Fatalf("expected 4 discrepancies, got %d: %+v", len(got), got)
	}

	byType := make(map[string]Discrepancy)
	for _, d := range got {
		byType[d.CheckType] = d
	}
	if d, ok := byType[CheckMissingLedgerPosting]; !ok || d.EntityID != missingTransferID.String() || d.DeltaAmount != -2500 {
		t.Fatalf("missing CheckMissingLedgerPosting: %+v", byType)
	}
	if d, ok := byType[CheckAmountCurrencyMismatch]; !ok || d.EntityID != mismatchTransferID.String() || d.DeltaAmount != -100 {
		t.Fatalf("missing CheckAmountCurrencyMismatch: %+v", byType)
	}
	if d, ok := byType[CheckStuckSaga]; !ok || d.EntityID != stuckTransferID.String() {
		t.Fatalf("missing CheckStuckSaga: %+v", byType)
	}
	if d, ok := byType[CheckOrphanedLedgerPosting]; !ok || d.EntityID != orphanHoldID.String() {
		t.Fatalf("missing CheckOrphanedLedgerPosting: %+v", byType)
	}
}

func TestDefaultWindowAndParseTimestamp(t *testing.T) {
	now := time.Date(2026, 12, 20, 15, 30, 0, 0, time.UTC)
	start, end := DefaultWindow(now)
	wantStart := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	wantEnd := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	if !start.Equal(wantStart) || !end.Equal(wantEnd) {
		t.Fatalf("DefaultWindow = [%v, %v), want [%v, %v)", start, end, wantStart, wantEnd)
	}

	ts1, err := ParseTimestamp("2026-12-19")
	if err != nil || !ts1.Equal(wantStart) {
		t.Fatalf("ParseTimestamp(date) = %v, %v", ts1, err)
	}
	ts2, err := ParseTimestamp("2026-12-20T00:00:00Z")
	if err != nil || !ts2.Equal(wantEnd) {
		t.Fatalf("ParseTimestamp(rfc3339) = %v, %v", ts2, err)
	}
	if _, err := ParseTimestamp("not-a-date"); err == nil {
		t.Fatal("expected error for invalid timestamp")
	}
}
