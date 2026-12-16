package wallet

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sharukhh69/payment/internal/fx"
	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/wallet/walletdb"
)

const (
	maxDepositAmount = int64(100_000_000)
	defaultPageLimit = 20
	maxPageLimit     = 100
)

// ErrWalletNotFound is returned when a wallet does not exist (or is a system account).
var ErrWalletNotFound = fmt.Errorf("wallet %w", apperr.ErrNotFound)

// Money represents a monetary amount in minor units (e.g. cents) and its ISO-4217 currency.
type Money struct {
	Amount   int64  `json:"amount"`
	Currency string `json:"currency"`
}

// EntryPage holds a page of ledger entries and an optional cursor for the next page.
type EntryPage struct {
	Entries    []walletdb.Entry
	NextCursor string
}

// Service implements wallet domain operations and validation.
type Service struct {
	store   *Store
	user    *uuid.UUID
	metrics *Metrics
}

// NewService creates a new Service backed by store.
func NewService(store *Store) *Service {
	return &Service{store: store}
}

// SetMetrics attaches Prometheus ledger metrics to Service.
func (s *Service) SetMetrics(m *Metrics) {
	s.metrics = m
}

// As returns a copy of Service scoped to userID for ownership checks.
func (s *Service) As(userID uuid.UUID) *Service {
	return &Service{store: s.store, user: &userID, metrics: s.metrics}
}

// WithTx returns a Service whose Store is bound to tx, preserving user scope.
func (s *Service) WithTx(tx pgx.Tx) *Service {
	return &Service{store: s.store.WithTx(tx), user: s.user, metrics: s.metrics}
}

func isValidCurrency(c string) bool {
	if len(c) != 3 {
		return false
	}
	for i := range 3 {
		if c[i] < 'A' || c[i] > 'Z' {
			return false
		}
	}
	return true
}

// CreateWallet creates a new user wallet for ownerIDStr and currency.
func (s *Service) CreateWallet(ctx context.Context, ownerIDStr, currency string) (walletdb.Account, error) {
	var ve apperr.ValidationError

	ownerID, err := uuid.Parse(ownerIDStr)
	if err != nil || ownerID == uuid.Nil {
		ve.Add("owner_id", "must be a valid non-nil UUID")
	}
	if !isValidCurrency(currency) {
		ve.Add("currency", "must be a 3-letter uppercase ISO currency code")
	}
	if err := ve.Err(); err != nil {
		return walletdb.Account{}, err
	}

	if _, err := s.store.SystemAccount(ctx, "settlement", currency); err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			ve.Add("currency", fmt.Sprintf("unsupported currency %q", currency))
			return walletdb.Account{}, ve.Err()
		}
		return walletdb.Account{}, fmt.Errorf("lookup settlement account: %w", err)
	}

	acct, err := s.store.CreateAccount(ctx, walletdb.CreateAccountParams{
		Kind:          KindWallet,
		OwnerID:       &ownerID,
		Name:          "wallet",
		Currency:      currency,
		NormalBalance: walletdb.EntryDirectionCredit,
	})
	if err != nil {
		if errors.Is(err, ErrAccountExists) {
			return walletdb.Account{}, fmt.Errorf("wallet already exists for owner and currency: %w", apperr.ErrConflict)
		}
		return walletdb.Account{}, err
	}

	return acct, nil
}

// Wallet fetches a wallet by ID, hiding system accounts and wallets owned by
// other users as ErrWalletNotFound.
func (s *Service) Wallet(ctx context.Context, id uuid.UUID) (walletdb.Account, error) {
	acct, err := s.store.GetAccount(ctx, id)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return walletdb.Account{}, ErrWalletNotFound
		}
		return walletdb.Account{}, err
	}
	if acct.Kind != KindWallet {
		return walletdb.Account{}, ErrWalletNotFound
	}
	if s.user != nil && (acct.OwnerID == nil || *acct.OwnerID != *s.user) {
		return walletdb.Account{}, ErrWalletNotFound
	}
	return acct, nil
}

// Balance returns the current derived balance for a wallet.
func (s *Service) Balance(ctx context.Context, id uuid.UUID) (walletdb.AccountBalance, error) {
	if _, err := s.Wallet(ctx, id); err != nil {
		return walletdb.AccountBalance{}, err
	}
	bal, err := s.store.GetAccountBalance(ctx, id)
	if err != nil {
		if errors.Is(err, ErrAccountNotFound) {
			return walletdb.AccountBalance{}, ErrWalletNotFound
		}
		return walletdb.AccountBalance{}, err
	}
	return bal, nil
}

// Deposit atomically credits a wallet and debits the currency's settlement account.
func (s *Service) Deposit(ctx context.Context, walletID uuid.UUID, amount Money) (PostedTransaction, error) {
	var ve apperr.ValidationError

	if amount.Amount <= 0 || amount.Amount > maxDepositAmount {
		ve.Add("amount", fmt.Sprintf("must be between 1 and %d", maxDepositAmount))
	}
	if !isValidCurrency(amount.Currency) {
		ve.Add("currency", "must be a 3-letter uppercase ISO currency code")
	}
	if err := ve.Err(); err != nil {
		return PostedTransaction{}, err
	}

	w, err := s.Wallet(ctx, walletID)
	if err != nil {
		return PostedTransaction{}, err
	}

	if amount.Currency != w.Currency {
		ve.Add("currency", fmt.Sprintf("must match wallet currency %s", w.Currency))
		return PostedTransaction{}, ve.Err()
	}

	settlement, err := s.store.SystemAccount(ctx, "settlement", w.Currency)
	if err != nil {
		return PostedTransaction{}, fmt.Errorf("lookup settlement account: %w", err)
	}

	posted, err := s.store.Deposit(ctx, settlement.ID, w.ID, amount.Amount, w.Currency)
	s.metrics.recordOp("deposit", err)
	return posted, err
}

// Entries returns a keyset-paginated list of entries for a wallet.
func (s *Service) Entries(ctx context.Context, walletID uuid.UUID, limit int, cursor string) (EntryPage, error) {
	var ve apperr.ValidationError

	if limit < 0 {
		ve.Add("limit", "must be non-negative")
	}
	if limit == 0 {
		limit = defaultPageLimit
	} else if limit > maxPageLimit {
		limit = maxPageLimit
	}

	var beforeID int64
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil {
			ve.Add("cursor", "invalid cursor")
		} else {
			id, err := strconv.ParseInt(string(raw), 10, 64)
			if err != nil || id <= 0 {
				ve.Add("cursor", "invalid cursor")
			} else {
				beforeID = id
			}
		}
	}
	if err := ve.Err(); err != nil {
		return EntryPage{}, err
	}

	if _, err := s.Wallet(ctx, walletID); err != nil {
		return EntryPage{}, err
	}

	rows, err := s.store.ListEntriesByAccount(ctx, walletID, beforeID, int32(limit+1))
	if err != nil {
		return EntryPage{}, err
	}

	var nextCursor string
	if len(rows) > limit {
		rows = rows[:limit]
		lastID := rows[limit-1].ID
		nextCursor = base64.RawURLEncoding.EncodeToString([]byte(strconv.FormatInt(lastID, 10)))
	}

	return EntryPage{
		Entries:    rows,
		NextCursor: nextCursor,
	}, nil
}

// Transfer atomically moves money between two distinct wallets of the same currency.
func (s *Service) Transfer(ctx context.Context, fromIDStr, toIDStr string, amount Money) (PostedTransaction, error) {
	var ve apperr.ValidationError

	fromID, err := uuid.Parse(fromIDStr)
	if err != nil || fromID == uuid.Nil {
		ve.Add("from_wallet_id", "must be a valid non-nil UUID")
	}
	toID, err := uuid.Parse(toIDStr)
	if err != nil || toID == uuid.Nil {
		ve.Add("to_wallet_id", "must be a valid non-nil UUID")
	}
	if fromID != uuid.Nil && toID != uuid.Nil && fromID == toID {
		ve.Add("to_wallet_id", "must be different from from_wallet_id")
	}
	if amount.Amount <= 0 || amount.Amount > maxDepositAmount {
		ve.Add("amount", fmt.Sprintf("must be between 1 and %d", maxDepositAmount))
	}
	if !isValidCurrency(amount.Currency) {
		ve.Add("currency", "must be a 3-letter uppercase ISO currency code")
	}
	if err := ve.Err(); err != nil {
		return PostedTransaction{}, err
	}

	fromWallet, err := s.Wallet(ctx, fromID)
	if err != nil {
		return PostedTransaction{}, err
	}
	// Receivers can be any valid wallet, not necessarily owned by the caller.
	toWallet, err := (&Service{store: s.store}).Wallet(ctx, toID)
	if err != nil {
		return PostedTransaction{}, err
	}

	if fromWallet.Currency != amount.Currency || toWallet.Currency != amount.Currency {
		ve.Add("currency", "currency must match both wallets")
		return PostedTransaction{}, ve.Err()
	}

	posted, err := s.store.Transfer(ctx, fromID, toID, amount.Amount, amount.Currency)
	s.metrics.recordOp("transfer", err)
	return posted, err
}

// FXTransferResult describes the posted ledger transaction and applied FX conversion.
type FXTransferResult struct {
	Posted       PostedTransaction
	SourceAmount int64
	SourceCurr   string
	TargetAmount int64
	TargetCurr   string
	FXRate       string
	RateMicros   int64
}

// TransferFX atomically moves money between two wallets, performing integer FX conversion
// via fxProvider when their currencies differ.
func (s *Service) TransferFX(ctx context.Context, fromIDStr, toIDStr string, amount Money, fxProvider fx.Provider) (FXTransferResult, error) {
	var ve apperr.ValidationError

	fromID, err := uuid.Parse(fromIDStr)
	if err != nil || fromID == uuid.Nil {
		ve.Add("from_wallet_id", "must be a valid non-nil UUID")
	}
	toID, err := uuid.Parse(toIDStr)
	if err != nil || toID == uuid.Nil {
		ve.Add("to_wallet_id", "must be a valid non-nil UUID")
	}
	if fromID != uuid.Nil && toID != uuid.Nil && fromID == toID {
		ve.Add("to_wallet_id", "must be different from from_wallet_id")
	}
	if amount.Amount <= 0 || amount.Amount > maxDepositAmount {
		ve.Add("amount", fmt.Sprintf("must be between 1 and %d", maxDepositAmount))
	}
	if !isValidCurrency(amount.Currency) {
		ve.Add("currency", "must be a 3-letter uppercase ISO currency code")
	}
	if err := ve.Err(); err != nil {
		return FXTransferResult{}, err
	}

	fromWallet, err := s.Wallet(ctx, fromID)
	if err != nil {
		return FXTransferResult{}, err
	}
	toWallet, err := (&Service{store: s.store}).Wallet(ctx, toID)
	if err != nil {
		return FXTransferResult{}, err
	}

	if fromWallet.Currency != amount.Currency {
		ve.Add("currency", fmt.Sprintf("currency %s must match source wallet currency %s", amount.Currency, fromWallet.Currency))
		return FXTransferResult{}, ve.Err()
	}

	if fromWallet.Currency == toWallet.Currency {
		posted, err := s.store.Transfer(ctx, fromID, toID, amount.Amount, amount.Currency)
		s.metrics.recordOp("transfer", err)
		if err != nil {
			return FXTransferResult{}, err
		}
		return FXTransferResult{
			Posted:       posted,
			SourceAmount: amount.Amount,
			SourceCurr:   fromWallet.Currency,
			TargetAmount: amount.Amount,
			TargetCurr:   toWallet.Currency,
			FXRate:       "1.000000",
			RateMicros:   fx.RateScale,
		}, nil
	}

	if fxProvider == nil {
		fxProvider = fx.NewStaticProvider()
	}
	quote, err := fxProvider.Quote(ctx, fromWallet.Currency, toWallet.Currency)
	if err != nil {
		ve.Add("currency", err.Error())
		return FXTransferResult{}, ve.Err()
	}
	targetAmount, err := quote.Convert(amount.Amount)
	if err != nil {
		ve.Add("amount", err.Error())
		return FXTransferResult{}, ve.Err()
	}

	posted, err := s.store.TransferFX(ctx, fromID, toID, amount.Amount, fromWallet.Currency, targetAmount, toWallet.Currency, quote.FormatRate())
	s.metrics.recordOp("transfer_fx", err)
	s.metrics.recordFX(fromWallet.Currency, toWallet.Currency, err)
	if err != nil {
		return FXTransferResult{}, err
	}
	return FXTransferResult{
		Posted:       posted,
		SourceAmount: amount.Amount,
		SourceCurr:   fromWallet.Currency,
		TargetAmount: targetAmount,
		TargetCurr:   toWallet.Currency,
		FXRate:       quote.FormatRate(),
		RateMicros:   quote.RateMicros,
	}, nil
}
