package wallet

import (
	"context"
	"fmt"
	"math"

	"github.com/google/uuid"

	"github.com/sharukhh69/payment/internal/wallet/walletdb"
	"github.com/sharukhh69/payment/internal/wallet/walletevents"
)

// EntryInput describes a single debit or credit line within a transaction.
type EntryInput struct {
	AccountID uuid.UUID
	Direction walletdb.EntryDirection
	Amount    int64
	Currency  string
}

// PostTransactionParams defines the inputs for posting an atomic ledger transaction.
type PostTransactionParams struct {
	Description string
	Entries     []EntryInput
}

// PostedTransaction holds the persisted transaction and its entries.
type PostedTransaction struct {
	Transaction walletdb.Transaction
	Entries     []walletdb.Entry
}

// PostTransaction atomically records a transaction and all of its entries.
// Postgres enforces at COMMIT that the transaction has entries and that debits
// equal credits per currency.
func (s *Store) PostTransaction(ctx context.Context, params PostTransactionParams) (PostedTransaction, error) {
	var result PostedTransaction

	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		var err error
		result, err = insertTransaction(ctx, q, params)
		return err
	})
	if err != nil {
		return PostedTransaction{}, err
	}

	return result, nil
}

func insertTransaction(ctx context.Context, q *walletdb.Queries, params PostTransactionParams) (PostedTransaction, error) {
	txRow, err := q.CreateTransaction(ctx, params.Description)
	if err != nil {
		return PostedTransaction{}, fmt.Errorf("create transaction: %w", err)
	}

	entries := make([]walletdb.Entry, 0, len(params.Entries))
	for _, in := range params.Entries {
		entry, err := q.CreateEntry(ctx, walletdb.CreateEntryParams{
			TransactionID: txRow.ID,
			AccountID:     in.AccountID,
			Direction:     in.Direction,
			Amount:        in.Amount,
			Currency:      in.Currency,
		})
		if err != nil {
			return PostedTransaction{}, fmt.Errorf("create entry: %w", err)
		}
		entries = append(entries, entry)
	}

	return PostedTransaction{
		Transaction: txRow,
		Entries:     entries,
	}, nil
}

// Deposit atomically credits walletID from settlementID and enqueues a
// wallet.deposit.completed.v1 outbox event in the same transaction.
func (s *Store) Deposit(ctx context.Context, settlementID, walletID uuid.UUID, amount int64, currency string) (PostedTransaction, error) {
	var result PostedTransaction

	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		var err error
		result, err = insertTransaction(ctx, q, PostTransactionParams{
			Description: fmt.Sprintf("deposit to wallet %s", walletID),
			Entries: []EntryInput{
				{
					AccountID: settlementID,
					Direction: walletdb.EntryDirectionDebit,
					Amount:    amount,
					Currency:  currency,
				},
				{
					AccountID: walletID,
					Direction: walletdb.EntryDirectionCredit,
					Amount:    amount,
					Currency:  currency,
				},
			},
		})
		if err != nil {
			return err
		}

		return enqueueEvent(
			ctx,
			q,
			walletevents.SubjectDepositCompleted,
			walletevents.TypeDepositCompleted,
			walletID,
			walletevents.DepositCompleted{
				TransactionID: result.Transaction.ID,
				WalletID:      walletID,
				Amount:        amount,
				Currency:      currency,
			},
		)
	})
	if err != nil {
		return PostedTransaction{}, err
	}
	return result, nil
}

// ListEntriesByAccount returns keyset-paginated entries for an account ordered newest-first.
// Pass beforeID <= 0 to start from the most recent entry.
func (s *Store) ListEntriesByAccount(ctx context.Context, accountID uuid.UUID, beforeID int64, limit int32) ([]walletdb.Entry, error) {
	if beforeID <= 0 {
		beforeID = math.MaxInt64
	}
	entries, err := s.q.ListEntriesByAccount(ctx, walletdb.ListEntriesByAccountParams{
		AccountID: accountID,
		ID:        beforeID,
		Limit:     limit,
	})
	if err != nil {
		return nil, fmt.Errorf("list entries by account: %w", err)
	}
	return entries, nil
}
