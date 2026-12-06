package wallet_test

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/wallet"
	"github.com/sharukhh69/payment/internal/wallet/walletdb"
)

func setupTestStore(t *testing.T) *wallet.Store {
	t.Helper()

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

	return wallet.NewStore(pool)
}

func TestDepositHappyPath(t *testing.T) {
	store := setupTestStore(t)
	ctx := context.Background()

	ownerID := uuid.New()

	bankAcct, err := store.CreateAccount(ctx, walletdb.CreateAccountParams{
		Kind:          wallet.KindSystem,
		OwnerID:       nil,
		Name:          "bank-clearing-" + uuid.NewString(),
		Currency:      "USD",
		NormalBalance: walletdb.EntryDirectionDebit,
	})
	if err != nil {
		t.Fatalf("CreateAccount(bank): %v", err)
	}

	userAcct, err := store.CreateAccount(ctx, walletdb.CreateAccountParams{
		Kind:          wallet.KindWallet,
		OwnerID:       &ownerID,
		Name:          "user-wallet",
		Currency:      "USD",
		NormalBalance: walletdb.EntryDirectionCredit,
	})
	if err != nil {
		t.Fatalf("CreateAccount(user): %v", err)
	}

	posted, err := store.PostTransaction(ctx, wallet.PostTransactionParams{
		Description: "initial deposit",
		Entries: []wallet.EntryInput{
			{
				AccountID: bankAcct.ID,
				Direction: walletdb.EntryDirectionDebit,
				Amount:    100_00,
				Currency:  "USD",
			},
			{
				AccountID: userAcct.ID,
				Direction: walletdb.EntryDirectionCredit,
				Amount:    100_00,
				Currency:  "USD",
			},
		},
	})
	if err != nil {
		t.Fatalf("PostTransaction: %v", err)
	}
	if len(posted.Entries) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(posted.Entries))
	}

	userBal, err := store.GetAccountBalance(ctx, userAcct.ID)
	if err != nil {
		t.Fatalf("GetAccountBalance(user): %v", err)
	}
	if userBal.Balance != 100_00 {
		t.Fatalf("expected user balance 10000, got %d", userBal.Balance)
	}

	bankBal, err := store.GetAccountBalance(ctx, bankAcct.ID)
	if err != nil {
		t.Fatalf("GetAccountBalance(bank): %v", err)
	}
	if bankBal.Balance != 100_00 {
		t.Fatalf("expected bank balance 10000, got %d", bankBal.Balance)
	}

	entries, err := store.ListEntriesByAccount(ctx, userAcct.ID, 0, 10)
	if err != nil {
		t.Fatalf("ListEntriesByAccount: %v", err)
	}
	if len(entries) != 1 || entries[0].Amount != 100_00 {
		t.Fatalf("unexpected entries: %+v", entries)
	}

	ownerAccts, err := store.ListAccountsByOwner(ctx, ownerID)
	if err != nil {
		t.Fatalf("ListAccountsByOwner: %v", err)
	}
	if len(ownerAccts) != 1 || ownerAccts[0].ID != userAcct.ID {
		t.Fatalf("unexpected owner accounts: %+v", ownerAccts)
	}
}

func TestAccountNotFound(t *testing.T) {
	store := setupTestStore(t)
	ctx := context.Background()

	missingID := uuid.New()

	if _, err := store.GetAccount(ctx, missingID); !errors.Is(err, wallet.ErrAccountNotFound) {
		t.Fatalf("GetAccount: expected ErrAccountNotFound, got %v", err)
	}

	if _, err := store.GetAccountBalance(ctx, missingID); !errors.Is(err, wallet.ErrAccountNotFound) {
		t.Fatalf("GetAccountBalance: expected ErrAccountNotFound, got %v", err)
	}
}

func TestRejectsUnbalancedTransaction(t *testing.T) {
	store := setupTestStore(t)
	ctx := context.Background()

	ownerID := uuid.New()
	acct, err := store.CreateAccount(ctx, walletdb.CreateAccountParams{
		Kind:          wallet.KindWallet,
		OwnerID:       &ownerID,
		Name:          "unbalanced-test",
		Currency:      "USD",
		NormalBalance: walletdb.EntryDirectionCredit,
	})
	if err != nil {
		t.Fatalf("CreateAccount: %v", err)
	}

	_, err = store.PostTransaction(ctx, wallet.PostTransactionParams{
		Description: "unbalanced deposit",
		Entries: []wallet.EntryInput{
			{
				AccountID: acct.ID,
				Direction: walletdb.EntryDirectionCredit,
				Amount:    50_00,
				Currency:  "USD",
			},
		},
	})
	if err == nil {
		t.Fatal("expected error for unbalanced transaction, got nil")
	}

	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) {
		t.Fatalf("expected *pgconn.PgError, got %T: %v", err, err)
	}
	if pgErr.Code != "23514" {
		t.Fatalf("expected PgError code 23514 (check_violation), got %s (%s)", pgErr.Code, pgErr.Message)
	}
}
