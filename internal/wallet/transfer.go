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

// TransferFX atomically moves sourceAmount of sourceCurrency from fromID to toID,
// crediting toID with targetAmount of targetCurrency through fx_clearing system
// accounts so every currency leg balances to zero.
func (s *Store) TransferFX(
	ctx context.Context,
	fromID, toID uuid.UUID,
	sourceAmount int64,
	sourceCurrency string,
	targetAmount int64,
	targetCurrency string,
	fxRate string,
) (PostedTransaction, error) {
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

		if bal.Balance < sourceAmount {
			return fmt.Errorf("%w: balance %d < %d", ErrInsufficientFunds, bal.Balance, sourceAmount)
		}

		fxSrc, err := q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{
			Name:     "fx_clearing",
			Currency: sourceCurrency,
		})
		if err != nil {
			return fmt.Errorf("get source fx_clearing account: %w", err)
		}
		fxDst, err := q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{
			Name:     "fx_clearing",
			Currency: targetCurrency,
		})
		if err != nil {
			return fmt.Errorf("get target fx_clearing account: %w", err)
		}

		result, err = insertTransaction(ctx, q, PostTransactionParams{
			Description: fmt.Sprintf("fx transfer from %s (%d %s) to %s (%d %s) @ %s", fromID, sourceAmount, sourceCurrency, toID, targetAmount, targetCurrency, fxRate),
			Entries: []EntryInput{
				{
					AccountID: fromID,
					Direction: walletdb.EntryDirectionDebit,
					Amount:    sourceAmount,
					Currency:  sourceCurrency,
				},
				{
					AccountID: fxSrc.ID,
					Direction: walletdb.EntryDirectionCredit,
					Amount:    sourceAmount,
					Currency:  sourceCurrency,
				},
				{
					AccountID: fxDst.ID,
					Direction: walletdb.EntryDirectionDebit,
					Amount:    targetAmount,
					Currency:  targetCurrency,
				},
				{
					AccountID: toID,
					Direction: walletdb.EntryDirectionCredit,
					Amount:    targetAmount,
					Currency:  targetCurrency,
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
				Amount:        sourceAmount,
				Currency:      sourceCurrency,
			},
		)
	})
	if err != nil {
		return PostedTransaction{}, err
	}

	return result, nil
}
