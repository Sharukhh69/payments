package wallet_test

import (
	"context"
	"errors"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/wallet"
)

func concurrently(n int, fn func(i int)) {
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(n)
	for i := range n {
		go func(idx int) {
			defer wg.Done()
			<-start
			fn(idx)
		}(i)
	}
	close(start)
	wg.Wait()
}

func TestConcurrentOverdrawPrevented(t *testing.T) {
	store := setupTestStore(t)
	svc := wallet.NewService(store)
	ctx := context.Background()

	fromWallet, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(from): %v", err)
	}
	toWallet, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
	if err != nil {
		t.Fatalf("CreateWallet(to): %v", err)
	}

	if _, err := svc.Deposit(ctx, fromWallet.ID, wallet.Money{Amount: 10_00, Currency: "USD"}); err != nil {
		t.Fatalf("Deposit: %v", err)
	}

	var succeeded atomic.Int32
	var insufficient atomic.Int32
	var otherErrs atomic.Int32

	concurrently(10, func(_ int) {
		_, err := svc.Transfer(ctx, fromWallet.ID.String(), toWallet.ID.String(), wallet.Money{
			Amount:   5_00,
			Currency: "USD",
		})
		switch {
		case err == nil:
			succeeded.Add(1)
		case errors.Is(err, wallet.ErrInsufficientFunds):
			insufficient.Add(1)
		default:
			otherErrs.Add(1)
			t.Errorf("unexpected transfer error: %v", err)
		}
	})

	if succeeded.Load() != 2 {
		t.Fatalf("succeeded = %d, want 2", succeeded.Load())
	}
	if insufficient.Load() != 8 {
		t.Fatalf("insufficient = %d, want 8", insufficient.Load())
	}
	if otherErrs.Load() != 0 {
		t.Fatalf("otherErrs = %d, want 0", otherErrs.Load())
	}

	fromBal, err := svc.Balance(ctx, fromWallet.ID)
	if err != nil {
		t.Fatalf("Balance(from): %v", err)
	}
	if fromBal.Balance != 0 {
		t.Fatalf("from balance = %d, want 0", fromBal.Balance)
	}

	toBal, err := svc.Balance(ctx, toWallet.ID)
	if err != nil {
		t.Fatalf("Balance(to): %v", err)
	}
	if toBal.Balance != 10_00 {
		t.Fatalf("to balance = %d, want 1000", toBal.Balance)
	}
}

func TestConcurrentRandomTransfersNoDeadlocksAndConservation(t *testing.T) {
	store := setupTestStore(t)
	svc := wallet.NewService(store)
	ctx := context.Background()

	const numWallets = 4
	const initialBalance = int64(100_00)

	wallets := make([]uuid.UUID, numWallets)
	for i := range numWallets {
		w, err := svc.CreateWallet(ctx, uuid.NewString(), "USD")
		if err != nil {
			t.Fatalf("CreateWallet(%d): %v", i, err)
		}
		if _, err := svc.Deposit(ctx, w.ID, wallet.Money{Amount: initialBalance, Currency: "USD"}); err != nil {
			t.Fatalf("Deposit(%d): %v", i, err)
		}
		wallets[i] = w.ID
	}

	concurrently(200, func(i int) {
		r := rand.New(rand.NewPCG(uint64(i+1), 42))
		fromIdx := r.IntN(numWallets)
		toIdx := (fromIdx + 1 + r.IntN(numWallets-1)) % numWallets
		amt := int64(1 + r.IntN(25_00))

		_, err := svc.Transfer(ctx, wallets[fromIdx].String(), wallets[toIdx].String(), wallet.Money{
			Amount:   amt,
			Currency: "USD",
		})
		if err != nil && !errors.Is(err, wallet.ErrInsufficientFunds) {
			t.Errorf("unexpected error on transfer %d: %v", i, err)
		}
	})

	var total int64
	for i, id := range wallets {
		bal, err := svc.Balance(ctx, id)
		if err != nil {
			t.Fatalf("Balance(%d): %v", i, err)
		}
		if bal.Balance < 0 {
			t.Fatalf("wallet %d has negative balance: %d", i, bal.Balance)
		}
		total += bal.Balance
	}

	wantTotal := int64(numWallets) * initialBalance
	if total != wantTotal {
		t.Fatalf("total balance = %d, want %d (conservation violated)", total, wantTotal)
	}
}
