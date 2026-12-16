package wallet_test

import (
	"context"
	"errors"
	"testing"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/fx"
	"github.com/sharukhh69/payment/internal/wallet"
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
		t.Fatalf("TransferFX: %v", err)
	}
	if res.TargetAmount != 46_00 || res.TargetCurr != "EUR" || res.FXRate != "0.920000" {
		t.Fatalf("unexpected FX result: %+v", res)
	}
	if len(res.Posted.Entries) != 4 {
		t.Fatalf("expected 4 double-entry rows (2 USD, 2 EUR), got %d", len(res.Posted.Entries))
	}

	usdBal, err := svc.Balance(ctx, usdWallet.ID)
	if err != nil {
		t.Fatalf("Balance(USD): %v", err)
	}
	if usdBal.Balance != 50_00 {
		t.Fatalf("USD balance = %d, want 5000", usdBal.Balance)
	}

	eurBal, err := svc.Balance(ctx, eurWallet.ID)
	if err != nil {
		t.Fatalf("Balance(EUR): %v", err)
	}
	if eurBal.Balance != 46_00 {
		t.Fatalf("EUR balance = %d, want 4600", eurBal.Balance)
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
