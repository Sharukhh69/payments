package wallet

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/wallet/walletdb"
	"github.com/sharukhh69/payment/internal/wallet/walletevents"
)

// ErrInsufficientFunds is returned when a sender wallet lacks enough balance for a transfer.
var ErrInsufficientFunds = apperr.NewRule("insufficient_funds", "insufficient funds")

// Transfer atomically moves amount of currency from fromID to toID.
// Both account rows are locked with SELECT ... FOR UPDATE in ascending UUID byte
// order to prevent deadlocks and concurrent overdraws.
func (s *Store) Transfer(ctx context.Context, fromID, toID uuid.UUID, amount int64, currency string) (PostedTransaction, error) {
	var result PostedTransaction

	first, second := fromID, toID
	if bytes.Compare(fromID[:], toID[:]) > 0 {
		first, second = toID, fromID
	}

	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		if _, err := q.LockAccount(ctx, first); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrAccountNotFound
			}
			return fmt.Errorf("lock first account: %w", err)
		}
		if _, err := q.LockAccount(ctx, second); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrAccountNotFound
			}
			return fmt.Errorf("lock second account: %w", err)
		}

		bal, err := q.GetAccountBalance(ctx, fromID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrAccountNotFound
			}
			return fmt.Errorf("get sender balance: %w", err)
		}

		if bal.Balance < amount {
			return fmt.Errorf("%w: balance %d < %d", ErrInsufficientFunds, bal.Balance, amount)
		}

		result, err = insertTransaction(ctx, q, PostTransactionParams{
			Description: fmt.Sprintf("transfer from %s to %s", fromID, toID),
			Entries: []EntryInput{
				{
					AccountID: fromID,
					Direction: walletdb.EntryDirectionDebit,
					Amount:    amount,
					Currency:  currency,
				},
				{
					AccountID: toID,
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
			walletevents.SubjectTransferCompleted,
			walletevents.TypeTransferCompleted,
			fromID,
			walletevents.TransferCompleted{
				TransactionID: result.Transaction.ID,
				FromWalletID:  fromID,
				ToWalletID:    toID,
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
