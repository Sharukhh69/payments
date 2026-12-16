package wallet

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"google.golang.org/protobuf/types/known/timestamppb"

	walletv1 "github.com/sharukhh69/payment/gen/wallet/v1"
	"github.com/sharukhh69/payment/internal/fx"
	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/wallet/walletdb"
	"github.com/sharukhh69/payment/internal/wallet/walletevents"
)

var (
	// ErrAccountFrozen is returned when a hold or capture targets a frozen wallet.
	ErrAccountFrozen = apperr.NewRule("account_frozen", "wallet is frozen")
	// ErrInvalidHoldState is returned when settling an already-settled hold with a different action.
	ErrInvalidHoldState = apperr.NewRule("invalid_hold_state", "hold is already settled")
	// ErrHoldMismatch is returned when an idempotent hold_id is reused with different parameters.
	ErrHoldMismatch = apperr.NewRule("hold_mismatch", "hold already exists with different parameters")
)

// HoldGRPCServer implements walletv1.HoldServiceServer.
type HoldGRPCServer struct {
	walletv1.UnimplementedHoldServiceServer
	store   *Store
	metrics *Metrics
}

// NewHoldGRPCServer creates a HoldService gRPC server backed by store.
func NewHoldGRPCServer(store *Store) *HoldGRPCServer {
	return &HoldGRPCServer{store: store}
}

// SetMetrics attaches Prometheus ledger metrics to HoldGRPCServer.
func (s *HoldGRPCServer) SetMetrics(m *Metrics) {
	s.metrics = m
}

func toProtoHoldStatus(s string) walletv1.HoldStatus {
	switch s {
	case "held":
		return walletv1.HoldStatus_HOLD_STATUS_HELD
	case "captured":
		return walletv1.HoldStatus_HOLD_STATUS_CAPTURED
	case "released":
		return walletv1.HoldStatus_HOLD_STATUS_RELEASED
	default:
		return walletv1.HoldStatus_HOLD_STATUS_UNSPECIFIED
	}
}

func toProtoHold(h walletdb.Hold) *walletv1.Hold {
	out := &walletv1.Hold{
		Id:       h.ID.String(),
		WalletId: h.WalletID.String(),
		Amount: &walletv1.Money{
			AmountMinor: h.Amount,
			Currency:    h.Currency,
		},
		Status:     toProtoHoldStatus(h.Status),
		HoldTxId:   h.HoldTxID.String(),
		CreateTime: timestamppb.New(h.CreatedAt),
	}
	if h.ToWalletID != nil {
		out.ToWalletId = h.ToWalletID.String()
	}
	if h.SettleTxID != nil {
		out.SettleTxId = h.SettleTxID.String()
	}
	if h.SettledAt != nil {
		out.SettleTime = timestamppb.New(*h.SettledAt)
	}
	return out
}

func parseUUIDField(field, raw string, ve *apperr.ValidationError) uuid.UUID {
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		ve.Add(field, "must be a valid non-nil UUID")
		return uuid.Nil
	}
	return id
}

// Hold places an idempotent hold on wallet_id for hold_id, debiting the sender
// wallet and crediting the currency's holds system account.
func (s *HoldGRPCServer) Hold(ctx context.Context, req *walletv1.HoldRequest) (*walletv1.HoldResponse, error) {
	var ve apperr.ValidationError
	holdID := parseUUIDField("hold_id", req.GetHoldId(), &ve)
	ownerID := parseUUIDField("owner_id", req.GetOwnerId(), &ve)
	walletID := parseUUIDField("wallet_id", req.GetWalletId(), &ve)

	var amount int64
	var currency string
	if req.GetAmount() == nil {
		ve.Add("amount", "is required")
	} else {
		amount = req.GetAmount().GetAmountMinor()
		currency = req.GetAmount().GetCurrency()
		if amount <= 0 {
			ve.Add("amount", "must be positive")
		}
		if !isValidCurrency(currency) {
			ve.Add("currency", "must be a 3-letter uppercase ISO currency code")
		}
	}
	if err := ve.Err(); err != nil {
		return nil, err
	}

	var hold walletdb.Hold
	err := s.store.inTx(ctx, func(q *walletdb.Queries) error {
		existing, err := q.GetHold(ctx, holdID)
		if err == nil {
			if existing.WalletID != walletID || existing.Amount != amount || existing.Currency != currency {
				return ErrHoldMismatch
			}
			hold = existing
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return fmt.Errorf("get hold: %w", err)
		}

		if _, err := q.LockAccount(ctx, walletID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrWalletNotFound
			}
			return fmt.Errorf("lock wallet: %w", err)
		}

		acct, err := q.GetAccount(ctx, walletID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrWalletNotFound
			}
			return fmt.Errorf("get wallet: %w", err)
		}
		if acct.Kind != KindWallet || acct.OwnerID == nil || *acct.OwnerID != ownerID {
			return ErrWalletNotFound
		}
		if acct.Frozen {
			return ErrAccountFrozen
		}
		if acct.Currency != currency {
			var cve apperr.ValidationError
			cve.Add("currency", fmt.Sprintf("must match wallet currency %s", acct.Currency))
			return cve.Err()
		}

		bal, err := q.GetAccountBalance(ctx, walletID)
		if err != nil {
			return fmt.Errorf("get balance: %w", err)
		}
		if bal.Balance < amount {
			return fmt.Errorf("%w: balance %d < %d", ErrInsufficientFunds, bal.Balance, amount)
		}

		holdsAcct, err := q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{
			Name:     "holds",
			Currency: currency,
		})
		if err != nil {
			return fmt.Errorf("get holds system account: %w", err)
		}

		posted, err := insertTransaction(ctx, q, PostTransactionParams{
			Description: fmt.Sprintf("hold %s on wallet %s", holdID, walletID),
			Entries: []EntryInput{
				{
					AccountID: walletID,
					Direction: walletdb.EntryDirectionDebit,
					Amount:    amount,
					Currency:  currency,
				},
				{
					AccountID: holdsAcct.ID,
					Direction: walletdb.EntryDirectionCredit,
					Amount:    amount,
					Currency:  currency,
				},
			},
		})
		if err != nil {
			return err
		}

		hold, err = q.CreateHold(ctx, walletdb.CreateHoldParams{
			ID:       holdID,
			WalletID: walletID,
			Amount:   amount,
			Currency: currency,
			HoldTxID: posted.Transaction.ID,
		})
		if err != nil {
			return fmt.Errorf("create hold: %w", err)
		}
		return nil
	})
	s.metrics.recordOp("hold", err)
	if err != nil {
		return nil, err
	}

	return &walletv1.HoldResponse{Hold: toProtoHold(hold)}, nil
}

// Capture settles a held amount into to_wallet_id and enqueues wallet.transfer.completed.v1.
func (s *HoldGRPCServer) Capture(ctx context.Context, req *walletv1.CaptureRequest) (*walletv1.CaptureResponse, error) {
	var ve apperr.ValidationError
	holdID := parseUUIDField("hold_id", req.GetHoldId(), &ve)
	toWalletID := parseUUIDField("to_wallet_id", req.GetToWalletId(), &ve)
	reqTargetCurrency := req.GetTargetCurrency()
	reqTargetAmount := req.GetTargetAmountMinor()
	if reqTargetCurrency != "" && !fx.IsSupported(reqTargetCurrency) {
		ve.Add("target_currency", fmt.Sprintf("unsupported currency %q", reqTargetCurrency))
	}
	if reqTargetAmount < 0 {
		ve.Add("target_amount_minor", "must be positive")
	}
	if err := ve.Err(); err != nil {
		return nil, err
	}

	var hold walletdb.Hold
	var isFX bool
	var fxFromCurr, fxToCurr string
	err := s.store.inTx(ctx, func(q *walletdb.Queries) error {
		locked, err := q.LockHold(ctx, holdID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apperr.ErrNotFound
			}
			return fmt.Errorf("lock hold: %w", err)
		}

		if locked.Status == "captured" && locked.ToWalletID != nil && *locked.ToWalletID == toWalletID {
			hold = locked
			return nil
		}
		if locked.Status != "held" {
			return ErrInvalidHoldState
		}

		if _, err := q.LockAccount(ctx, toWalletID); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrWalletNotFound
			}
			return fmt.Errorf("lock receiver wallet: %w", err)
		}

		toAcct, err := q.GetAccount(ctx, toWalletID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrWalletNotFound
			}
			return fmt.Errorf("get receiver wallet: %w", err)
		}
		if toAcct.Kind != KindWallet {
			return ErrWalletNotFound
		}
		if toAcct.Frozen {
			return ErrAccountFrozen
		}

		targetCurrency := locked.Currency
		targetAmount := locked.Amount
		if reqTargetCurrency != "" && reqTargetCurrency != locked.Currency {
			if reqTargetAmount <= 0 {
				var cve apperr.ValidationError
				cve.Add("target_amount_minor", "must be positive for cross-currency capture")
				return cve.Err()
			}
			targetCurrency = reqTargetCurrency
			targetAmount = reqTargetAmount
			isFX = true
			fxFromCurr = locked.Currency
			fxToCurr = targetCurrency
		}

		if toAcct.Currency != targetCurrency {
			var cve apperr.ValidationError
			cve.Add("currency", fmt.Sprintf("receiver currency %s does not match target currency %s", toAcct.Currency, targetCurrency))
			return cve.Err()
		}

		holdsAcct, err := q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{
			Name:     "holds",
			Currency: locked.Currency,
		})
		if err != nil {
			return fmt.Errorf("get holds system account: %w", err)
		}

		entries := []EntryInput{
			{
				AccountID: holdsAcct.ID,
				Direction: walletdb.EntryDirectionDebit,
				Amount:    locked.Amount,
				Currency:  locked.Currency,
			},
		}
		if isFX {
			fxSrc, err := q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{
				Name:     "fx_clearing",
				Currency: locked.Currency,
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
			entries = append(entries,
				EntryInput{
					AccountID: fxSrc.ID,
					Direction: walletdb.EntryDirectionCredit,
					Amount:    locked.Amount,
					Currency:  locked.Currency,
				},
				EntryInput{
					AccountID: fxDst.ID,
					Direction: walletdb.EntryDirectionDebit,
					Amount:    targetAmount,
					Currency:  targetCurrency,
				},
			)
		}
		entries = append(entries, EntryInput{
			AccountID: toWalletID,
			Direction: walletdb.EntryDirectionCredit,
			Amount:    targetAmount,
			Currency:  targetCurrency,
		})

		posted, err := insertTransaction(ctx, q, PostTransactionParams{
			Description: fmt.Sprintf("capture hold %s to wallet %s", holdID, toWalletID),
			Entries:     entries,
		})
		if err != nil {
			return err
		}

		settleTxID := posted.Transaction.ID
		hold, err = q.SettleHold(ctx, walletdb.SettleHoldParams{
			ID:         holdID,
			Status:     "captured",
			ToWalletID: &toWalletID,
			SettleTxID: &settleTxID,
		})
		if err != nil {
			return fmt.Errorf("settle hold: %w", err)
		}

		return enqueueEvent(
			ctx,
			q,
			walletevents.SubjectTransferCompleted,
			walletevents.TypeTransferCompleted,
			locked.WalletID,
			walletevents.TransferCompleted{
				TransactionID: settleTxID,
				FromWalletID:  locked.WalletID,
				ToWalletID:    toWalletID,
				Amount:        locked.Amount,
				Currency:      locked.Currency,
			},
		)
	})
	s.metrics.recordOp("capture", err)
	if isFX {
		s.metrics.recordFX(fxFromCurr, fxToCurr, err)
	}
	if err != nil {
		return nil, err
	}

	return &walletv1.CaptureResponse{Hold: toProtoHold(hold)}, nil
}

// Release returns a held amount back to the sender wallet. Release succeeds
// even if the sender wallet is frozen so saga compensation never fails.
func (s *HoldGRPCServer) Release(ctx context.Context, req *walletv1.ReleaseRequest) (*walletv1.ReleaseResponse, error) {
	var ve apperr.ValidationError
	holdID := parseUUIDField("hold_id", req.GetHoldId(), &ve)
	if err := ve.Err(); err != nil {
		return nil, err
	}

	var hold walletdb.Hold
	err := s.store.inTx(ctx, func(q *walletdb.Queries) error {
		locked, err := q.LockHold(ctx, holdID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return apperr.ErrNotFound
			}
			return fmt.Errorf("lock hold: %w", err)
		}

		if locked.Status == "released" {
			hold = locked
			return nil
		}
		if locked.Status != "held" {
			return ErrInvalidHoldState
		}

		holdsAcct, err := q.GetSystemAccount(ctx, walletdb.GetSystemAccountParams{
			Name:     "holds",
			Currency: locked.Currency,
		})
		if err != nil {
			return fmt.Errorf("get holds system account: %w", err)
		}

		posted, err := insertTransaction(ctx, q, PostTransactionParams{
			Description: fmt.Sprintf("release hold %s to wallet %s", holdID, locked.WalletID),
			Entries: []EntryInput{
				{
					AccountID: holdsAcct.ID,
					Direction: walletdb.EntryDirectionDebit,
					Amount:    locked.Amount,
					Currency:  locked.Currency,
				},
				{
					AccountID: locked.WalletID,
					Direction: walletdb.EntryDirectionCredit,
					Amount:    locked.Amount,
					Currency:  locked.Currency,
				},
			},
		})
		if err != nil {
			return err
		}

		settleTxID := posted.Transaction.ID
		hold, err = q.SettleHold(ctx, walletdb.SettleHoldParams{
			ID:         holdID,
			Status:     "released",
			ToWalletID: nil,
			SettleTxID: &settleTxID,
		})
		if err != nil {
			return fmt.Errorf("release hold: %w", err)
		}
		return nil
	})
	s.metrics.recordOp("release", err)
	if err != nil {
		return nil, err
	}

	return &walletv1.ReleaseResponse{Hold: toProtoHold(hold)}, nil
}

// GetWalletOwner returns the owner user ID for a wallet ID (internal service-to-service lookup).
func (s *HoldGRPCServer) GetWalletOwner(ctx context.Context, req *walletv1.GetWalletOwnerRequest) (*walletv1.GetWalletOwnerResponse, error) {
	var ve apperr.ValidationError
	walletID := parseUUIDField("wallet_id", req.GetWalletId(), &ve)
	if err := ve.Err(); err != nil {
		return nil, err
	}

	acct, err := s.store.q.GetAccount(ctx, walletID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrWalletNotFound
		}
		return nil, fmt.Errorf("get wallet: %w", err)
	}
	if acct.Kind != KindWallet || acct.OwnerID == nil {
		return nil, ErrWalletNotFound
	}

	return &walletv1.GetWalletOwnerResponse{
		WalletId: acct.ID.String(),
		OwnerId:  acct.OwnerID.String(),
	}, nil
}
