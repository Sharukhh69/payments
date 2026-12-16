package wallet_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/fx"
	"github.com/sharukhh69/payment/internal/wallet"
	"github.com/sharukhh69/payment/internal/wallet/walletdb"
)

func TestTransferFX_Integration(t *testing.T) {
	store := setupTestStore(t)
	svc := wallet.NewService(store)
	ctx := context.Background()

	usdWallet, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(USD): %v", err)
	}
	eurWallet, err := svc.CreateWallet(ctx, uuid.NewString(), "EUR")
	if err != nil {
		t.Fatalf("CreateWallet(EUR): %v", err)
	}
	jpyWallet, err := svc.CreateWallet(ctx, uuid.NewString(), "JPY")
	if err != nil {
		t.Fatalf("CreateWallet(JPY): %v", err)
	}

	// Deposit $100.00 (10,000 cents).
	if _, err := svc.Deposit(ctx, usdWallet.ID, wallet.Money{Amount: 100_00, Currency: "USD"}); err != nil {
		t.Fatalf("Deposit(USD): %v", err)
	}

	// Transfer $50.00 USD -> EUR at default 0.920000 => EUR 46.00 (4,600 cents).
	res, err := svc.As(*usdWallet.OwnerID).TransferFX(
		ctx,
		usdWallet.ID.String(),
		eurWallet.ID.String(),
		wallet.Money{Amount: 50_00, Currency: "USD"},
		fx.NewStaticProvider(),
	)
	if err != nil {
		t.Fatalf("TransferFX(USD->EUR): %v", err)
	}
	if res.TargetAmount != 46_00 || res.TargetCurr != "EUR" || res.FXRate != "0.920000" {
		t.Fatalf("unexpected FX result: %+v", res)
	}
	if len(res.Posted.Entries) != 4 {
		t.Fatalf("expected 4 double-entry rows (2 USD, 2 EUR), got %d", len(res.Posted.Entries))
	}

	// Verify per-currency zero-sum double-entry invariant on the posted entries.
	perCurrNet := make(map[string]int64)
	for _, e := range res.Posted.Entries {
		if e.Direction == walletdb.EntryDirectionDebit {
			perCurrNet[e.Currency] += e.Amount
		} else {
			perCurrNet[e.Currency] -= e.Amount
		}
	}
	for curr, net := range perCurrNet {
		if net != 0 {
			t.Fatalf("currency %s unbalanced: net=%d, want 0", curr, net)
		}
	}

	// Transfer $1.00 USD -> JPY (0-decimal) at 150.000000 => 150 JPY.
	resJPY, err := svc.As(*usdWallet.OwnerID).TransferFX(
		ctx,
		usdWallet.ID.String(),
		jpyWallet.ID.String(),
		wallet.Money{Amount: 1_00, Currency: "USD"},
		fx.NewStaticProvider(),
	)
	if err != nil {
		t.Fatalf("TransferFX(USD->JPY): %v", err)
	}
	if resJPY.TargetAmount != 150 || resJPY.TargetCurr != "JPY" {
		t.Fatalf("unexpected USD->JPY result: %+v", resJPY)
	}

	usdBal, err := svc.Balance(ctx, usdWallet.ID)
	if err != nil {
		t.Fatalf("Balance(USD): %v", err)
	}
	if usdBal.Balance != 49_00 {
		t.Fatalf("USD balance = %d, want 4900", usdBal.Balance)
	}

	eurBal, err := svc.Balance(ctx, eurWallet.ID)
	if err != nil {
		t.Fatalf("Balance(EUR): %v", err)
	}
	if eurBal.Balance != 46_00 {
		t.Fatalf("EUR balance = %d, want 4600", eurBal.Balance)
	}

	jpyBal, err := svc.Balance(ctx, jpyWallet.ID)
	if err != nil {
		t.Fatalf("Balance(JPY): %v", err)
	}
	if jpyBal.Balance != 150 {
		t.Fatalf("JPY balance = %d, want 150", jpyBal.Balance)
	}

	// Insufficient funds edge case.
	_, err = svc.As(*usdWallet.OwnerID).TransferFX(
		ctx,
		usdWallet.ID.String(),
		eurWallet.ID.String(),
		wallet.Money{Amount: 60_00, Currency: "USD"},
		fx.NewStaticProvider(),
	)
	if !errors.Is(err, wallet.ErrInsufficientFunds) {
		t.Fatalf("expected ErrInsufficientFunds, got %v", err)
	}
}
