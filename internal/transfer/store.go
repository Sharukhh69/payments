package transfer

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/platform/events"
	"github.com/sharukhh69/payment/internal/platform/httpx"
	"github.com/sharukhh69/payment/internal/platform/postgres"
	"github.com/sharukhh69/payment/internal/risk"
	"github.com/sharukhh69/payment/internal/transfer/transferdb"
	"github.com/sharukhh69/payment/internal/transfer/transferevents"
)

var (
	// ErrTransferNotFound is returned when a transfer does not exist or belongs to another user.
	ErrTransferNotFound = fmt.Errorf("transfer %w", apperr.ErrNotFound)
	// ErrVersionConflict is returned when an optimistic CAS update loses a race.
	ErrVersionConflict = errors.New("transfer version conflict")
	// ErrInvalidTransition is returned on illegal saga state transitions.
	ErrInvalidTransition = errors.New("invalid transfer state transition")
	// ErrKeyReused is returned when an idempotency key is reused with different transfer params.
	ErrKeyReused = httpx.NewError(
		http.StatusUnprocessableEntity,
		"idempotency_key_reused",
		"idempotency key was already used with different transfer parameters",
	)
)

// CreateParams holds the inputs for creating a new transfer saga.
type CreateParams struct {
	UserID         uuid.UUID
	IdempotencyKey string
	FromWalletID   uuid.UUID
	ToWalletID     uuid.UUID
	Amount         int64
	Currency       string
	TargetAmount   int64
	TargetCurrency string
	FXRate         string
	FXRateMicros   int64
	QuotedAt       time.Time
}

// Store manages transfer sagas and their transactional outbox in Postgres.
type Store struct {
	pool *pgxpool.Pool
	q    *transferdb.Queries
}

// NewStore creates a transfer Store backed by pool.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{
		pool: pool,
		q:    transferdb.New(pool),
	}
}

// Create idempotently inserts a pending transfer saga. If (user_id, idempotency_key)
// already exists with matching parameters, it returns (existing, true, nil).
func (s *Store) Create(ctx context.Context, p CreateParams) (transferdb.Transfer, bool, error) {
	targetAmount := p.TargetAmount
	if targetAmount == 0 {
		targetAmount = p.Amount
	}
	targetCurrency := p.TargetCurrency
	if targetCurrency == "" {
		targetCurrency = p.Currency
	}
	fxRate := p.FXRate
	if fxRate == "" {
		fxRate = "1.000000"
	}
	fxRateMicros := p.FXRateMicros
	if fxRateMicros == 0 {
		fxRateMicros = 1_000_000
	}
	quotedAt := p.QuotedAt
	if quotedAt.IsZero() {
		quotedAt = time.Now().UTC()
	}

	t, err := s.q.CreateTransfer(ctx, transferdb.CreateTransferParams{
		UserID:         p.UserID,
		IdempotencyKey: p.IdempotencyKey,
		FromWalletID:   p.FromWalletID,
		ToWalletID:     p.ToWalletID,
		Amount:         p.Amount,
		Currency:       p.Currency,
		TargetAmount:   pgtype.Int8{Int64: targetAmount, Valid: true},
		TargetCurrency: pgtype.Text{String: targetCurrency, Valid: true},
		FxRate:         pgtype.Text{String: fxRate, Valid: true},
		FxRateMicros:   pgtype.Int8{Int64: fxRateMicros, Valid: true},
		QuotedAt:       &quotedAt,
	})
	if err == nil {
		return t, false, nil
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return transferdb.Transfer{}, false, fmt.Errorf("create transfer: %w", err)
	}

	existing, err := s.q.GetTransferByKey(ctx, transferdb.GetTransferByKeyParams{
		UserID:         p.UserID,
		IdempotencyKey: p.IdempotencyKey,
	})
	if err != nil {
		return transferdb.Transfer{}, false, fmt.Errorf("get existing transfer: %w", err)
	}

	existingTargetCurr := existing.Currency
	if existing.TargetCurrency.Valid && existing.TargetCurrency.String != "" {
		existingTargetCurr = existing.TargetCurrency.String
	}
	if existing.FromWalletID != p.FromWalletID ||
		existing.ToWalletID != p.ToWalletID ||
		existing.Amount != p.Amount ||
		existing.Currency != p.Currency ||
		existingTargetCurr != targetCurrency {
		return transferdb.Transfer{}, false, ErrKeyReused
	}

	return existing, true, nil
}

// GetByID fetches a transfer owned by userID, returning ErrTransferNotFound otherwise.
func (s *Store) GetByID(ctx context.Context, userID, id uuid.UUID) (transferdb.Transfer, error) {
	t, err := s.q.GetTransferByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return transferdb.Transfer{}, ErrTransferNotFound
		}
		return transferdb.Transfer{}, fmt.Errorf("get transfer: %w", err)
	}
	if t.UserID != userID {
		return transferdb.Transfer{}, ErrTransferNotFound
	}
	return t, nil
}

// Claim leases up to limit due unfinished transfers using FOR UPDATE SKIP LOCKED.
func (s *Store) Claim(ctx context.Context, lease time.Duration, limit int32) ([]transferdb.Transfer, error) {
	rows, err := s.q.ClaimTransfers(ctx, transferdb.ClaimTransfersParams{
		NextAttemptAt: time.Now().UTC().Add(lease),
		Limit:         limit,
	})
	if err != nil {
		return nil, fmt.Errorf("claim transfers: %w", err)
	}
	return rows, nil
}

// Advance atomically transitions a transfer from fromState (at version) to toState,
// appends a transfer_steps audit row, and enqueues terminal events in outbox.
func (s *Store) Advance(
	ctx context.Context,
	id uuid.UUID,
	fromState State,
	version int32,
	toState State,
	failureReason *string,
	nextAttemptAt time.Time,
) (transferdb.Transfer, error) {
	if !CanTransition(fromState, toState) {
		return transferdb.Transfer{}, fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, fromState, toState)
	}

	var updated transferdb.Transfer
	err := postgres.Retry(ctx, func() error {
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			return fmt.Errorf("begin advance tx: %w", err)
		}
		defer tx.Rollback(ctx)

		qtx := s.q.WithTx(tx)

		var reasonText pgtype.Text
		if failureReason != nil {
			reasonText = pgtype.Text{String: *failureReason, Valid: true}
		}

		updated, err = qtx.AdvanceTransfer(ctx, transferdb.AdvanceTransferParams{
			ID:            id,
			State:         string(fromState),
			Version:       version,
			State_2:       string(toState),
			FailureReason: reasonText,
			NextAttemptAt: nextAttemptAt,
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrVersionConflict
			}
			return fmt.Errorf("advance transfer: %w", err)
		}

		if err := qtx.InsertStep(ctx, transferdb.InsertStepParams{
			TransferID: id,
			FromState:  string(fromState),
			ToState:    string(toState),
			Reason:     reasonText,
		}); err != nil {
			return fmt.Errorf("insert transfer step: %w", err)
		}

		if IsTerminal(toState) {
			if err := enqueueTransferEvent(ctx, qtx, updated, toState); err != nil {
				return err
			}
		}

		if err := tx.Commit(ctx); err != nil {
			return fmt.Errorf("commit advance tx: %w", err)
		}
		return nil
	})
	if err != nil {
		return transferdb.Transfer{}, err
	}
	return updated, nil
}

// Retry schedules the next retry attempt using optimistic version CAS.
func (s *Store) Retry(ctx context.Context, id uuid.UUID, version int32, nextAttemptAt time.Time) (transferdb.Transfer, error) {
	updated, err := s.q.RetryTransfer(ctx, transferdb.RetryTransferParams{
		ID:            id,
		Version:       version,
		NextAttemptAt: nextAttemptAt,
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return transferdb.Transfer{}, ErrVersionConflict
		}
		return transferdb.Transfer{}, fmt.Errorf("retry transfer: %w", err)
	}
	return updated, nil
}

// SaveRiskAssessment persists the immutable pre-transfer risk evaluation audit row.
func (s *Store) SaveRiskAssessment(ctx context.Context, transferID uuid.UUID, res risk.Result) error {
	reasonsJSON, err := json.Marshal(res.Reasons)
	if err != nil {
		return fmt.Errorf("marshal risk reasons: %w", err)
	}
	if _, err := s.q.InsertRiskAssessment(ctx, transferdb.InsertRiskAssessmentParams{
		TransferID:  transferID,
		Decision:    string(res.Decision),
		Score:       int32(res.Score),
		Reasons:     reasonsJSON,
		EvaluatedAt: res.EvaluatedAt,
	}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("insert risk assessment: %w", err)
	}
	return nil
}

// GetRiskAssessment fetches the risk assessment audit record for transferID.
func (s *Store) GetRiskAssessment(ctx context.Context, transferID uuid.UUID) (transferdb.TransferRiskAssessment, error) {
	row, err := s.q.GetRiskAssessmentByTransferID(ctx, transferID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return transferdb.TransferRiskAssessment{}, ErrTransferNotFound
		}
		return transferdb.TransferRiskAssessment{}, fmt.Errorf("get risk assessment: %w", err)
	}
	return row, nil
}

// ReviewTransfer atomically approves or rejects a transfer in pending_review state,
// recording the operator decision in transfer_risk_assessments.
func (s *Store) ReviewTransfer(ctx context.Context, transferID, reviewerID uuid.UUID, approve bool, note string) (transferdb.Transfer, error) {
	var updated transferdb.Transfer
	err := postgres.Retry(ctx, func() error {
		tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
		if err != nil {
			return fmt.Errorf("begin review tx: %w", err)
		}
		defer tx.Rollback(ctx)

		qtx := s.q.WithTx(tx)
		cur, err := qtx.GetTransferByID(ctx, transferID)
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrTransferNotFound
			}
			return fmt.Errorf("get transfer for review: %w", err)
		}
		if State(cur.State) != StatePendingReview {
			return fmt.Errorf("%w: transfer is in state %s", ErrInvalidTransition, cur.State)
		}

		toState := StatePending
		action := "approved"
		var reasonText pgtype.Text
		if !approve {
			toState = StateDeclined
			action = "rejected"
			msg := "rejected during manual risk review"
			if note != "" {
				msg = msg + ": " + note
			}
			reasonText = pgtype.Text{String: msg, Valid: true}
		}

		updated, err = qtx.AdvanceTransfer(ctx, transferdb.AdvanceTransferParams{
			ID:            cur.ID,
			State:         string(StatePendingReview),
			Version:       cur.Version,
			State_2:       string(toState),
			FailureReason: reasonText,
			NextAttemptAt: time.Now().UTC(),
		})
		if err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrVersionConflict
			}
			return fmt.Errorf("advance reviewed transfer: %w", err)
		}

		if err := qtx.InsertStep(ctx, transferdb.InsertStepParams{
			TransferID: cur.ID,
			FromState:  string(StatePendingReview),
			ToState:    string(toState),
			Reason:     reasonText,
		}); err != nil {
			return fmt.Errorf("insert review step: %w", err)
		}

		var noteText pgtype.Text
		if note != "" {
			noteText = pgtype.Text{String: note, Valid: true}
		}
		if _, err := qtx.RecordRiskReview(ctx, transferdb.RecordRiskReviewParams{
			TransferID:   cur.ID,
			ReviewedBy:   &reviewerID,
			ReviewAction: pgtype.Text{String: action, Valid: true},
			ReviewNote:   noteText,
		}); err != nil {
			return fmt.Errorf("record risk review: %w", err)
		}

		if IsTerminal(toState) {
			if err := enqueueTransferEvent(ctx, qtx, updated, toState); err != nil {
				return err
			}
		}

		return tx.Commit(ctx)
	})
	if err != nil {
		return transferdb.Transfer{}, err
	}
	return updated, nil
}

func enqueueTransferEvent(ctx context.Context, q *transferdb.Queries, t transferdb.Transfer, toState State) error {
	var (
		subj   string
		evType string
		data   any
	)

	if toState == StateCompleted {
		subj = transferevents.SubjectTransferCompleted
		evType = transferevents.TypeTransferCompleted
		var targetAmt int64
		if t.TargetAmount.Valid {
			targetAmt = t.TargetAmount.Int64
		}
		var targetCurr string
		if t.TargetCurrency.Valid {
			targetCurr = t.TargetCurrency.String
		}
		var fxRate string
		if t.FxRate.Valid {
			fxRate = t.FxRate.String
		}
		data = transferevents.TransferCompleted{
			TransferID:     t.ID,
			UserID:         t.UserID,
			FromWalletID:   t.FromWalletID,
			ToWalletID:     t.ToWalletID,
			Amount:         t.Amount,
			Currency:       t.Currency,
			TargetAmount:   targetAmt,
			TargetCurrency: targetCurr,
			FXRate:         fxRate,
			QuotedAt:       t.QuotedAt,
		}
	} else {
		var reason string
		if t.FailureReason.Valid {
			reason = t.FailureReason.String
		}
		subj = transferevents.SubjectTransferFailed
		evType = transferevents.TypeTransferFailed
		data = transferevents.TransferFailed{
			TransferID:   t.ID,
			UserID:       t.UserID,
			FromWalletID: t.FromWalletID,
			ToWalletID:   t.ToWalletID,
			Amount:       t.Amount,
			Currency:     t.Currency,
			FinalState:   string(toState),
			Reason:       reason,
		}
	}

	ev, err := events.NewContext(ctx, evType, t.ID, data)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return fmt.Errorf("marshal transfer outbox event: %w", err)
	}
	if err := q.EnqueueOutbox(ctx, transferdb.EnqueueOutboxParams{
		ID:      ev.ID,
		Subject: subj,
		Payload: payload,
	}); err != nil {
		return fmt.Errorf("enqueue transfer outbox: %w", err)
	}
	return nil
}
