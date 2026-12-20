package reconciliation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	"github.com/sharukhh69/payment/internal/platform/apperr"
	"github.com/sharukhh69/payment/internal/reconciliation/recondb"
)

const tracerName = "github.com/sharukhh69/payment/internal/reconciliation"

// Runner executes read-only reconciliation checks across the Wallet and Transfer
// databases and persists auditable reports in the Reconciliation database.
type Runner struct {
	reconPool    *pgxpool.Pool
	reconQ       *recondb.Queries
	walletPool   *pgxpool.Pool
	transferPool *pgxpool.Pool
	logger       *slog.Logger
	metrics      *Metrics
	opts         Options
}

// NewRunner constructs a reconciliation Runner.
func NewRunner(
	reconPool *pgxpool.Pool,
	walletPool *pgxpool.Pool,
	transferPool *pgxpool.Pool,
	logger *slog.Logger,
	m *Metrics,
	opts Options,
) *Runner {
	return &Runner{
		reconPool:    reconPool,
		reconQ:       recondb.New(reconPool),
		walletPool:   walletPool,
		transferPool: transferPool,
		logger:       logger,
		metrics:      m,
		opts:         opts.withDefaults(),
	}
}

// Run executes all reconciliation invariants for [windowStart, windowEnd),
// persisting the run and any detected discrepancies.
func (r *Runner) Run(ctx context.Context, windowStart, windowEnd time.Time) (*Report, error) {
	if !windowEnd.After(windowStart) {
		var ve apperr.ValidationError
		ve.Add("window", "window_end must be after window_start")
		return nil, ve.Err()
	}

	runCtx, cancel := context.WithTimeout(ctx, r.opts.RunTimeout)
	defer cancel()

	tracer := otel.Tracer(tracerName)
	runCtx, span := tracer.Start(runCtx, "reconciliation.run",
		trace.WithAttributes(
			attribute.String("window_start", windowStart.UTC().Format(time.RFC3339)),
			attribute.String("window_end", windowEnd.UTC().Format(time.RFC3339)),
		),
	)
	defer span.End()

	started := time.Now()
	runRow, err := r.reconQ.CreateReconciliationRun(runCtx, recondb.CreateReconciliationRunParams{
		WindowStart: windowStart.UTC(),
		WindowEnd:   windowEnd.UTC(),
	})
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, fmt.Errorf("create reconciliation run: %w", err)
	}
	span.SetAttributes(attribute.String("run_id", runRow.ID.String()))

	report, runErr := r.executeChecks(runCtx, tracer, runRow, windowStart.UTC(), windowEnd.UTC())
	durationSec := time.Since(started).Seconds()

	if runErr != nil {
		errMsg := runErr.Error()
		span.RecordError(runErr)
		span.SetStatus(codes.Error, errMsg)
		r.metrics.recordRun(RunStatusFailed, durationSec, nil)

		if r.logger != nil {
			r.logger.ErrorContext(runCtx, "reconciliation run failed",
				"run_id", runRow.ID,
				"window_start", windowStart.UTC(),
				"window_end", windowEnd.UTC(),
				"err", runErr,
			)
		}

		// Use a fresh short-lived context in case runCtx was canceled.
		failCtx, failCancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer failCancel()
		_, _ = r.reconQ.CompleteReconciliationRun(failCtx, recondb.CompleteReconciliationRunParams{
			ID:           runRow.ID,
			Status:       RunStatusFailed,
			ErrorMessage: pgtype.Text{String: errMsg, Valid: true},
		})
		return nil, runErr
	}

	r.metrics.recordRun(report.Status, durationSec, report.Discrepancies)
	span.SetAttributes(
		attribute.String("status", report.Status),
		attribute.Int("discrepancy_count", report.DiscrepancyCount),
	)

	if r.logger != nil {
		if report.DiscrepancyCount == 0 {
			r.logger.InfoContext(runCtx, "reconciliation run clean",
				"run_id", report.RunID,
				"window_start", report.WindowStart,
				"window_end", report.WindowEnd,
				"checked_accounts", report.CheckedAccounts,
				"checked_transfers", report.CheckedTransfers,
				"checked_holds", report.CheckedHolds,
				"duration_seconds", durationSec,
			)
		} else {
			for _, d := range report.Discrepancies {
				r.logger.ErrorContext(runCtx, "reconciliation discrepancy detected",
					"run_id", report.RunID,
					"check_type", d.CheckType,
					"severity", d.Severity,
					"currency", d.Currency,
					"entity_id", d.EntityID,
					"expected_amount", d.ExpectedAmount,
					"actual_amount", d.ActualAmount,
					"delta_amount", d.DeltaAmount,
				)
			}
			r.logger.ErrorContext(runCtx, "reconciliation run completed with discrepancies",
				"run_id", report.RunID,
				"discrepancy_count", report.DiscrepancyCount,
				"checked_accounts", report.CheckedAccounts,
				"checked_transfers", report.CheckedTransfers,
				"checked_holds", report.CheckedHolds,
				"duration_seconds", durationSec,
			)
		}
	}

	return report, nil
}

func (r *Runner) executeChecks(
	ctx context.Context,
	tracer trace.Tracer,
	runRow recondb.ReconciliationRun,
	windowStart, windowEnd time.Time,
) (*Report, error) {
	var allDiscrepancies []Discrepancy

	// Invariant 1: Per-currency zero-sum ledger check.
	sums, err := r.runCheckZeroSum(ctx, tracer, &allDiscrepancies)
	if err != nil {
		return nil, err
	}
	_ = sums

	// Invariant 2: Derived balance vs. ledger replay & no negative user wallets.
	accounts, err := r.runCheckBalances(ctx, tracer, &allDiscrepancies)
	if err != nil {
		return nil, err
	}

	// Invariant 3: Transfer-to-ledger cross-service check.
	transfers, holdsByID, txEntries, err := r.runCheckTransferToLedger(ctx, tracer, windowStart, windowEnd, &allDiscrepancies)
	if err != nil {
		return nil, err
	}

	// Invariant 4: FX clearing balance check.
	if err := r.runCheckFXClearing(ctx, tracer, windowStart, windowEnd, transfers, holdsByID, txEntries, &allDiscrepancies); err != nil {
		return nil, err
	}

	status := RunStatusClean
	if len(allDiscrepancies) > 0 {
		status = RunStatusDiscrepancy
	}

	persisted := make([]Discrepancy, 0, len(allDiscrepancies))
	for _, d := range allDiscrepancies {
		detailsBytes, err := json.Marshal(d.Details)
		if err != nil {
			detailsBytes = []byte("{}")
		}
		row, err := r.reconQ.InsertReconciliationDiscrepancy(ctx, recondb.InsertReconciliationDiscrepancyParams{
			RunID:          runRow.ID,
			CheckType:      d.CheckType,
			Severity:       d.Severity,
			Currency:       d.Currency,
			ExpectedAmount: d.ExpectedAmount,
			ActualAmount:   d.ActualAmount,
			DeltaAmount:    d.DeltaAmount,
			EntityID:       d.EntityID,
			Details:        detailsBytes,
		})
		if err != nil {
			return nil, fmt.Errorf("persist discrepancy: %w", err)
		}
		d.ID = row.ID
		d.ResolutionStatus = row.ResolutionStatus
		d.CreatedAt = row.CreatedAt
		persisted = append(persisted, d)
	}

	completed, err := r.reconQ.CompleteReconciliationRun(ctx, recondb.CompleteReconciliationRunParams{
		ID:               runRow.ID,
		Status:           status,
		CheckedAccounts:  int32(len(accounts)),
		CheckedTransfers: int32(len(transfers)),
		CheckedHolds:     int32(len(holdsByID)),
		DiscrepancyCount: int32(len(persisted)),
	})
	if err != nil {
		return nil, fmt.Errorf("complete reconciliation run: %w", err)
	}

	return &Report{
		RunID:            completed.ID,
		WindowStart:      completed.WindowStart,
		WindowEnd:        completed.WindowEnd,
		StartedAt:        completed.StartedAt,
		CompletedAt:      completed.CompletedAt,
		Status:           completed.Status,
		CheckedAccounts:  int(completed.CheckedAccounts),
		CheckedTransfers: int(completed.CheckedTransfers),
		CheckedHolds:     int(completed.CheckedHolds),
		DiscrepancyCount: int(completed.DiscrepancyCount),
		Discrepancies:    persisted,
	}, nil
}

func (r *Runner) runCheckZeroSum(ctx context.Context, tracer trace.Tracer, out *[]Discrepancy) ([]CurrencySum, error) {
	ctx, span := tracer.Start(ctx, "reconciliation.check.per_currency_zero_sum")
	defer span.End()

	sums, err := fetchCurrencySums(ctx, r.walletPool)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	found := checkPerCurrencyZeroSum(sums)
	span.SetAttributes(attribute.Int("currencies_checked", len(sums)), attribute.Int("discrepancies", len(found)))
	*out = append(*out, found...)
	return sums, nil
}

func (r *Runner) runCheckBalances(ctx context.Context, tracer trace.Tracer, out *[]Discrepancy) ([]AccountBalanceCheck, error) {
	ctx, span := tracer.Start(ctx, "reconciliation.check.balance_replay")
	defer span.End()

	accounts, err := fetchAccountBalances(ctx, r.walletPool)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, err
	}
	found := checkAccountBalances(accounts)
	span.SetAttributes(attribute.Int("accounts_checked", len(accounts)), attribute.Int("discrepancies", len(found)))
	*out = append(*out, found...)
	return accounts, nil
}

func (r *Runner) runCheckTransferToLedger(
	ctx context.Context,
	tracer trace.Tracer,
	windowStart, windowEnd time.Time,
	out *[]Discrepancy,
) ([]TransferRecord, map[uuid.UUID]WalletHold, map[uuid.UUID][]LedgerEntry, error) {
	ctx, span := tracer.Start(ctx, "reconciliation.check.transfer_to_ledger")
	defer span.End()

	transfers, err := fetchTransfersInWindow(ctx, r.transferPool, windowStart, windowEnd)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, nil, nil, err
	}

	stuckCutoff := windowEnd.Add(-r.opts.StuckSLA)
	stuckTransfers, err := fetchStuckTransfers(ctx, r.transferPool, stuckCutoff)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, nil, nil, err
	}

	transferIDs := make([]uuid.UUID, 0, len(transfers))
	transfersByID := make(map[uuid.UUID]TransferRecord, len(transfers))
	for _, t := range transfers {
		transferIDs = append(transferIDs, t.ID)
		transfersByID[t.ID] = t
	}

	holds, err := fetchHoldsForWindowAndIDs(ctx, r.walletPool, windowStart, windowEnd, transferIDs)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, nil, nil, err
	}

	holdsByID := make(map[uuid.UUID]WalletHold, len(holds))
	var missingTransferIDs []uuid.UUID
	txIDSet := make(map[uuid.UUID]struct{}, len(holds)*2)
	for _, h := range holds {
		holdsByID[h.ID] = h
		txIDSet[h.HoldTxID] = struct{}{}
		if h.SettleTxID != nil {
			txIDSet[*h.SettleTxID] = struct{}{}
		}
		if _, ok := transfersByID[h.ID]; !ok {
			missingTransferIDs = append(missingTransferIDs, h.ID)
		}
	}

	if len(missingTransferIDs) > 0 {
		extraTransfers, err := fetchTransfersByIDs(ctx, r.transferPool, missingTransferIDs)
		if err != nil {
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Error())
			return nil, nil, nil, err
		}
		for _, t := range extraTransfers {
			transfersByID[t.ID] = t
		}
	}

	txIDs := make([]uuid.UUID, 0, len(txIDSet))
	for id := range txIDSet {
		txIDs = append(txIDs, id)
	}
	txEntries, err := fetchEntriesByTxIDs(ctx, r.walletPool, txIDs)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return nil, nil, nil, err
	}

	found := checkTransfersAndHolds(transfers, stuckTransfers, holdsByID, txEntries, transfersByID)
	span.SetAttributes(
		attribute.Int("transfers_checked", len(transfers)),
		attribute.Int("holds_checked", len(holdsByID)),
		attribute.Int("discrepancies", len(found)),
	)
	*out = append(*out, found...)
	return transfers, holdsByID, txEntries, nil
}

func (r *Runner) runCheckFXClearing(
	ctx context.Context,
	tracer trace.Tracer,
	windowStart, windowEnd time.Time,
	transfers []TransferRecord,
	holdsByID map[uuid.UUID]WalletHold,
	txEntries map[uuid.UUID][]LedgerEntry,
	out *[]Discrepancy,
) error {
	ctx, span := tracer.Start(ctx, "reconciliation.check.fx_clearing")
	defer span.End()

	fxMovements, err := fetchFXClearingMovements(ctx, r.walletPool, windowStart, windowEnd)
	if err != nil {
		span.RecordError(err)
		span.SetStatus(codes.Error, err.Error())
		return err
	}

	found := checkFXClearing(transfers, holdsByID, txEntries, fxMovements)
	span.SetAttributes(attribute.Int("discrepancies", len(found)))
	*out = append(*out, found...)
	return nil
}

// RunScheduled executes daily reconciliation on interval until ctx is canceled.
func (r *Runner) RunScheduled(ctx context.Context, interval time.Duration) {
	if interval <= 0 {
		interval = 24 * time.Hour
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			start, end := DefaultWindow(now)
			if _, err := r.Run(ctx, start, end); err != nil && r.logger != nil && ctx.Err() == nil {
				r.logger.ErrorContext(ctx, "scheduled reconciliation failed", "err", err)
			}
		}
	}
}

// GetRun returns a persisted reconciliation run and its discrepancies.
func (r *Runner) GetRun(ctx context.Context, id uuid.UUID) (*Report, error) {
	runRow, err := r.reconQ.GetReconciliationRun(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, apperr.ErrNotFound
		}
		return nil, fmt.Errorf("get reconciliation run: %w", err)
	}

	discRows, err := r.reconQ.ListDiscrepanciesByRun(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("list discrepancies: %w", err)
	}

	discrepancies := make([]Discrepancy, 0, len(discRows))
	for _, row := range discRows {
		var details map[string]any
		if len(row.Details) > 0 {
			_ = json.Unmarshal(row.Details, &details)
		}
		discrepancies = append(discrepancies, Discrepancy{
			ID:               row.ID,
			CheckType:        row.CheckType,
			Severity:         row.Severity,
			Currency:         row.Currency,
			ExpectedAmount:   row.ExpectedAmount,
			ActualAmount:     row.ActualAmount,
			DeltaAmount:      row.DeltaAmount,
			EntityID:         row.EntityID,
			Details:          details,
			ResolutionStatus: row.ResolutionStatus,
			CreatedAt:        row.CreatedAt,
		})
	}

	var errMsg string
	if runRow.ErrorMessage.Valid {
		errMsg = runRow.ErrorMessage.String
	}

	return &Report{
		RunID:            runRow.ID,
		WindowStart:      runRow.WindowStart,
		WindowEnd:        runRow.WindowEnd,
		StartedAt:        runRow.StartedAt,
		CompletedAt:      runRow.CompletedAt,
		Status:           runRow.Status,
		CheckedAccounts:  int(runRow.CheckedAccounts),
		CheckedTransfers: int(runRow.CheckedTransfers),
		CheckedHolds:     int(runRow.CheckedHolds),
		DiscrepancyCount: int(runRow.DiscrepancyCount),
		Discrepancies:    discrepancies,
		ErrorMessage:     errMsg,
	}, nil
}

// ListRuns returns recent reconciliation run summaries.
func (r *Runner) ListRuns(ctx context.Context, limit, offset int) ([]Report, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	rows, err := r.reconQ.ListReconciliationRuns(ctx, recondb.ListReconciliationRunsParams{
		Limit:  int32(limit),
		Offset: int32(offset),
	})
	if err != nil {
		return nil, fmt.Errorf("list reconciliation runs: %w", err)
	}

	out := make([]Report, 0, len(rows))
	for _, row := range rows {
		var errMsg string
		if row.ErrorMessage.Valid {
			errMsg = row.ErrorMessage.String
		}
		out = append(out, Report{
			RunID:            row.ID,
			WindowStart:      row.WindowStart,
			WindowEnd:        row.WindowEnd,
			StartedAt:        row.StartedAt,
			CompletedAt:      row.CompletedAt,
			Status:           row.Status,
			CheckedAccounts:  int(row.CheckedAccounts),
			CheckedTransfers: int(row.CheckedTransfers),
			CheckedHolds:     int(row.CheckedHolds),
			DiscrepancyCount: int(row.DiscrepancyCount),
			ErrorMessage:     errMsg,
		})
	}
	return out, nil
}
