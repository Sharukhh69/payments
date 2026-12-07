package wallet

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/wallet/walletdb"
	"github.com/sharukhh69/payment/internal/wallet/walletevents"
)

const (
	KindWallet = walletdb.AccountKindWallet
	KindSystem = walletdb.AccountKindSystem
)

var (
	// ErrAccountNotFound is returned when a requested account does not exist.
	ErrAccountNotFound = fmt.Errorf("account %w", apperr.ErrNotFound)
	// ErrAccountExists is returned when creating an account violates a uniqueness constraint.
	ErrAccountExists = fmt.Errorf("account already exists: %w", apperr.ErrConflict)
)

// Store wraps walletdb.Queries and manages database transactions for the wallet domain.
type Store struct {
	pool *pgxpool.Pool
	tx   pgx.Tx
	q    *walletdb.Queries
}

// NewStore creates a new Store backed by the given pgxpool.Pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{
		pool: pool,
		q:    walletdb.New(pool),
	}
}

// WithTx returns a Store bound to an existing pgx.Tx.
func (s *Store) WithTx(tx pgx.Tx) *Store {
	return &Store{
		pool: s.pool,
		tx:   tx,
		q:    s.q.WithTx(tx),
	}
}

// inTx runs fn inside a ReadCommitted database transaction with automatic retries
// on Postgres serialization/deadlock errors (40001 / 40P01). When the Store is
// already bound to a caller transaction via WithTx, fn runs directly on it.
func (s *Store) inTx(ctx context.Context, fn func(q *walletdb.Queries) error) error {
	if s.tx != nil {
		return fn(s.q)
	}
	return postgres.Retry(ctx, func() error {
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			return fmt.Errorf("begin tx: %w", err)
		}
		defer tx.Rollback(ctx)

		if err := fn(s.q.WithTx(tx)); err != nil {
			return err
		}

		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit tx: %w", err)
		}
		return nil
	})
}

// CreateAccount creates a new ledger account and, for user wallets,
// atomically enqueues a wallet.wallet.created.v1 outbox event.
func (s *Store) CreateAccount(ctx context.Context, params walletdb.CreateAccountParams) (walletdb.Account, error) {
	if params.Kind != KindWallet {
		acct, err := s.q.CreateAccount(ctx, params)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return walletdb.Account{}, ErrAccountExists
			}
			return walletdb.Account{}, fmt.Errorf("create account: %w", err)
		}
		return acct, nil
	}

	var acct walletdb.Account
	err := s.inTx(ctx, func(q *walletdb.Queries) error {
		var err error
		acct, err = q.CreateAccount(ctx, params)
		if err != nil {
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "23505" {
				return ErrAccountExists
			}
			return fmt.Errorf("create account: %w", err)
		}

		var ownerID uuid.UUID
		if acct.OwnerID != nil {
			ownerID = *acct.OwnerID
		}
		return enqueueEvent(
			ctx,
			q,
			walletevents.SubjectWalletCreated,
			walletevents.TypeWalletCreated,
			acct.ID,
			walletevents.WalletCreated{
				WalletID: acct.ID,
				OwnerID:  ownerID,
				Currency: acct.Currency,
			},
		)
	})
	if err != nil {
		return walletdb.Account{}, err
	}
	return acct, nil
}

// SystemAccount fetches a system account by name and currency, returning ErrAccountNotFound if missing.
func (s *Store) SystemAccount(ctx context.Context, name, currency string) (walletdb.Account, error) {
	acct, err := s.q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{
		Name:     name,
		Currency: currency,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return walletdb.Account{}, ErrAccountNotFound
		}
		return walletdb.Account{}, fmt.Errorf("get system account: %w", err)
	}
	return acct, nil
}

// GetAccount fetches an account by ID, returning ErrAccountNotFound if it does not exist.
func (s *Store) GetAccount(ctx context.Context, id uuid.UUID) (walletdb.Account, error) {
	acct, err := s.q.GetAccount(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return walletdb.Account{}, ErrAccountNotFound
		}
		return walletdb.Account{}, fmt.Errorf("get account: %w", err)
	}
	return acct, nil
}

// ListAccountsByOwner returns all accounts belonging to ownerID.
func (s *Store) ListAccountsByOwner(ctx context.Context, ownerID uuid.UUID) ([]walletdb.Account, error) {
	accts, err := s.q.ListAccountsByOwner(ctx, &ownerID)
	if err != nil {
		return nil, fmt.Errorf("list accounts by owner: %w", err)
	}
	return accts, nil
}

// GetAccountBalance returns the derived balance for an account, or ErrAccountNotFound if missing.
func (s *Store) GetAccountBalance(ctx context.Context, accountID uuid.UUID) (walletdb.AccountBalance, error) {
	bal, err := s.q.GetAccountBalance(ctx, accountID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return walletdb.AccountBalance{}, ErrAccountNotFound
		}
		return walletdb.AccountBalance{}, fmt.Errorf("get account balance: %w", err)
	}
	return bal, nil
}
