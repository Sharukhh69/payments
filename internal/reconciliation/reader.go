package reconciliation

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// CurrencySum holds the total debits and credits for a single currency in the wallet ledger.
type CurrencySum struct {
	Currency     string
	TotalDebits  int64
	TotalCredits int64
}

// AccountBalanceCheck holds an account's metadata, view balance, and direct ledger replay balance.
type AccountBalanceCheck struct {
	ID              uuid.UUID
	Kind            string
	Name            string
	Currency        string
	NormalBalance   string
	ViewBalance     int64
	ReplayedBalance int64
}

// WalletHold represents a row from the wallet.holds table.
type WalletHold struct {
	ID         uuid.UUID
	WalletID   uuid.UUID
	Amount     int64
	Currency   string
	Status     string
	HoldTxID   uuid.UUID
	ToWalletID *uuid.UUID
	SettleTxID *uuid.UUID
	CreatedAt  time.Time
	SettledAt  *time.Time
}

// LedgerEntry represents a single entry joined with its account metadata.
type LedgerEntry struct {
	ID            int64
	TransactionID uuid.UUID
	AccountID     uuid.UUID
	AccountKind   string
	AccountName   string
	Direction     string
	Amount        int64
	Currency      string
	CreatedAt     time.Time
}

// FXClearingMovement holds aggregated debits and credits on fx_clearing accounts in a window.
type FXClearingMovement struct {
	Currency     string
	TotalDebits  int64
	TotalCredits int64
}

// TransferRecord represents a row from the transfer.transfers table.
type TransferRecord struct {
	ID             uuid.UUID
	UserID         uuid.UUID
	FromWalletID   uuid.UUID
	ToWalletID     uuid.UUID
	Amount         int64
	Currency       string
	TargetAmount   *int64
	TargetCurrency *string
	State          string
	CreatedAt      time.Time
	UpdatedAt      time.Time
}

// IsFX returns true if the transfer is cross-currency.
func (t TransferRecord) IsFX() bool {
	return t.TargetCurrency != nil && *t.TargetCurrency != "" && *t.TargetCurrency != t.Currency
}

// EffectiveTargetCurrency returns TargetCurrency for FX transfers or Currency for same-currency transfers.
func (t TransferRecord) EffectiveTargetCurrency() string {
	if t.IsFX() {
		return *t.TargetCurrency
	}
	return t.Currency
}

// EffectiveTargetAmount returns TargetAmount for FX transfers or Amount for same-currency transfers.
func (t TransferRecord) EffectiveTargetAmount() int64 {
	if t.IsFX() && t.TargetAmount != nil {
		return *t.TargetAmount
	}
	return t.Amount
}

func withReadOnlyTx(ctx context.Context, pool *pgxpool.Pool, fn func(pgx.Tx) error) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		return fmt.Errorf("begin read-only tx: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := fn(tx); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func fetchCurrencySums(ctx context.Context, walletPool *pgxpool.Pool) ([]CurrencySum, error) {
	var out []CurrencySum
	err := withReadOnlyTx(ctx, walletPool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT
				currency,
				COALESCE(SUM(CASE WHEN direction = 'debit' THEN amount ELSE 0 END), 0)::bigint AS total_debits,
				COALESCE(SUM(CASE WHEN direction = 'credit' THEN amount ELSE 0 END), 0)::bigint AS total_credits
			FROM entries
			GROUP BY currency
			ORDER BY currency
		`)
		if err != nil {
			return fmt.Errorf("query currency sums: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var cs CurrencySum
			if err := rows.Scan(&cs.Currency, &cs.TotalDebits, &cs.TotalCredits); err != nil {
				return fmt.Errorf("scan currency sum: %w", err)
			}
			out = append(out, cs)
		}
		return rows.Err()
	})
	return out, err
}

func fetchAccountBalances(ctx context.Context, walletPool *pgxpool.Pool) ([]AccountBalanceCheck, error) {
	var out []AccountBalanceCheck
	err := withReadOnlyTx(ctx, walletPool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT
				a.id,
				a.kind::text,
				a.name,
				a.currency,
				a.normal_balance::text,
				COALESCE(ab.balance, 0)::bigint AS view_balance,
				COALESCE(SUM(CASE WHEN e.direction = a.normal_balance THEN e.amount ELSE -e.amount END), 0)::bigint AS replayed_balance
			FROM accounts a
			LEFT JOIN account_balances ab ON ab.account_id = a.id
			LEFT JOIN entries e ON e.account_id = a.id
			GROUP BY a.id, a.kind, a.name, a.currency, a.normal_balance, ab.balance
			ORDER BY a.id
		`)
		if err != nil {
			return fmt.Errorf("query account balances: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var ab AccountBalanceCheck
			if err := rows.Scan(&ab.ID, &ab.Kind, &ab.Name, &ab.Currency, &ab.NormalBalance, &ab.ViewBalance, &ab.ReplayedBalance); err != nil {
				return fmt.Errorf("scan account balance: %w", err)
			}
			out = append(out, ab)
		}
		return rows.Err()
	})
	return out, err
}

func fetchTransfersInWindow(ctx context.Context, transferPool *pgxpool.Pool, start, end time.Time) ([]TransferRecord, error) {
	var out []TransferRecord
	err := withReadOnlyTx(ctx, transferPool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, user_id, from_wallet_id, to_wallet_id, amount, currency,
			       target_amount, target_currency, state, created_at, updated_at
			FROM transfers
			WHERE (updated_at >= $1 AND updated_at < $2)
			   OR (created_at >= $1 AND created_at < $2)
			ORDER BY updated_at ASC, id ASC
		`, start, end)
		if err != nil {
			return fmt.Errorf("query transfers in window: %w", err)
		}
		defer rows.Close()
		out, err = scanTransferRows(rows)
		return err
	})
	return out, err
}

func fetchStuckTransfers(ctx context.Context, transferPool *pgxpool.Pool, cutoff time.Time) ([]TransferRecord, error) {
	var out []TransferRecord
	err := withReadOnlyTx(ctx, transferPool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, user_id, from_wallet_id, to_wallet_id, amount, currency,
			       target_amount, target_currency, state, created_at, updated_at
			FROM transfers
			WHERE state IN ('pending', 'funds_held', 'compensating')
			  AND updated_at < $1
			ORDER BY updated_at ASC, id ASC
		`, cutoff)
		if err != nil {
			return fmt.Errorf("query stuck transfers: %w", err)
		}
		defer rows.Close()
		out, err = scanTransferRows(rows)
		return err
	})
	return out, err
}

func fetchTransfersByIDs(ctx context.Context, transferPool *pgxpool.Pool, ids []uuid.UUID) ([]TransferRecord, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var out []TransferRecord
	err := withReadOnlyTx(ctx, transferPool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, user_id, from_wallet_id, to_wallet_id, amount, currency,
			       target_amount, target_currency, state, created_at, updated_at
			FROM transfers
			WHERE id = ANY($1)
		`, ids)
		if err != nil {
			return fmt.Errorf("query transfers by ids: %w", err)
		}
		defer rows.Close()
		out, err = scanTransferRows(rows)
		return err
	})
	return out, err
}

func scanTransferRows(rows pgx.Rows) ([]TransferRecord, error) {
	var out []TransferRecord
	for rows.Next() {
		var t TransferRecord
		if err := rows.Scan(
			&t.ID, &t.UserID, &t.FromWalletID, &t.ToWalletID,
			&t.Amount, &t.Currency, &t.TargetAmount, &t.TargetCurrency,
			&t.State, &t.CreatedAt, &t.UpdatedAt,
		); err != nil {
			return nil, fmt.Errorf("scan transfer: %w", err)
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func fetchHoldsForWindowAndIDs(ctx context.Context, walletPool *pgxpool.Pool, start, end time.Time, ids []uuid.UUID) ([]WalletHold, error) {
	var out []WalletHold
	err := withReadOnlyTx(ctx, walletPool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT id, wallet_id, amount, currency, status, hold_tx_id, to_wallet_id, settle_tx_id, created_at, settled_at
			FROM holds
			WHERE (created_at >= $1 AND created_at < $2)
			   OR (settled_at >= $1 AND settled_at < $2)
			   OR id = ANY($3)
			ORDER BY created_at ASC, id ASC
		`, start, end, ids)
		if err != nil {
			return fmt.Errorf("query holds: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var h WalletHold
			if err := rows.Scan(
				&h.ID, &h.WalletID, &h.Amount, &h.Currency, &h.Status,
				&h.HoldTxID, &h.ToWalletID, &h.SettleTxID, &h.CreatedAt, &h.SettledAt,
			); err != nil {
				return fmt.Errorf("scan hold: %w", err)
			}
			out = append(out, h)
		}
		return rows.Err()
	})
	return out, err
}

func fetchEntriesByTxIDs(ctx context.Context, walletPool *pgxpool.Pool, txIDs []uuid.UUID) (map[uuid.UUID][]LedgerEntry, error) {
	result := make(map[uuid.UUID][]LedgerEntry)
	if len(txIDs) == 0 {
		return result, nil
	}
	err := withReadOnlyTx(ctx, walletPool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT e.id, e.transaction_id, e.account_id, a.kind::text, a.name,
			       e.direction::text, e.amount, e.currency, e.created_at
			FROM entries e
			JOIN accounts a ON a.id = e.account_id
			WHERE e.transaction_id = ANY($1)
			ORDER BY e.id ASC
		`, txIDs)
		if err != nil {
			return fmt.Errorf("query entries by tx ids: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var le LedgerEntry
			if err := rows.Scan(
				&le.ID, &le.TransactionID, &le.AccountID, &le.AccountKind, &le.AccountName,
				&le.Direction, &le.Amount, &le.Currency, &le.CreatedAt,
			); err != nil {
				return fmt.Errorf("scan ledger entry: %w", err)
			}
			result[le.TransactionID] = append(result[le.TransactionID], le)
		}
		return rows.Err()
	})
	return result, err
}

func fetchFXClearingMovements(ctx context.Context, walletPool *pgxpool.Pool, start, end time.Time) ([]FXClearingMovement, error) {
	var out []FXClearingMovement
	err := withReadOnlyTx(ctx, walletPool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			SELECT
				e.currency,
				COALESCE(SUM(CASE WHEN e.direction = 'debit' THEN e.amount ELSE 0 END), 0)::bigint AS total_debits,
				COALESCE(SUM(CASE WHEN e.direction = 'credit' THEN e.amount ELSE 0 END), 0)::bigint AS total_credits
			FROM entries e
			JOIN accounts a ON a.id = e.account_id
			WHERE a.kind = 'system' AND a.name = 'fx_clearing'
			  AND e.created_at >= $1 AND e.created_at < $2
			GROUP BY e.currency
			ORDER BY e.currency
		`, start, end)
		if err != nil {
			return fmt.Errorf("query fx clearing movements: %w", err)
		}
		defer rows.Close()
		for rows.Next() {
			var m FXClearingMovement
			if err := rows.Scan(&m.Currency, &m.TotalDebits, &m.TotalCredits); err != nil {
				return fmt.Errorf("scan fx clearing movement: %w", err)
			}
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}
