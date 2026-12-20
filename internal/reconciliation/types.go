package reconciliation

import (
	"time"

	"github.com/google/uuid"
)

const (
	RunStatusRunning     = "running"
	RunStatusClean       = "clean"
	RunStatusDiscrepancy = "discrepancy"
	RunStatusFailed      = "failed"

	SeverityCritical = "critical"
	SeverityWarning  = "warning"

	CheckPerCurrencyZeroSum     = "per_currency_zero_sum"
	CheckBalanceReplay          = "balance_replay"
	CheckNegativeWalletBalance  = "negative_wallet_balance"
	CheckMissingLedgerPosting   = "missing_ledger_posting"
	CheckAmountCurrencyMismatch = "amount_currency_mismatch"
	CheckOrphanedLedgerPosting  = "orphaned_ledger_posting"
	CheckStuckSaga              = "stuck_saga"
	CheckFXClearingMismatch     = "fx_clearing_mismatch"

	defaultStuckSLA   = 15 * time.Minute
	defaultRunTimeout = 5 * time.Minute
)

// Options configures the reconciliation Runner.
type Options struct {
	StuckSLA   time.Duration
	RunTimeout time.Duration
}

func (o Options) withDefaults() Options {
	if o.StuckSLA <= 0 {
		o.StuckSLA = defaultStuckSLA
	}
	if o.RunTimeout <= 0 {
		o.RunTimeout = defaultRunTimeout
	}
	return o
}

// Discrepancy represents a single financial invariant violation detected during
// a reconciliation run. All monetary fields are in int64 minor units.
type Discrepancy struct {
	ID               uuid.UUID      `json:"id,omitempty"`
	CheckType        string         `json:"check_type"`
	Severity         string         `json:"severity"`
	Currency         string         `json:"currency"`
	ExpectedAmount   int64          `json:"expected_amount"`
	ActualAmount     int64          `json:"actual_amount"`
	DeltaAmount      int64          `json:"delta_amount"`
	EntityID         string         `json:"entity_id"`
	Details          map[string]any `json:"details,omitempty"`
	ResolutionStatus string         `json:"resolution_status,omitempty"`
	CreatedAt        time.Time      `json:"created_at,omitempty"`
}

// Report summarizes a completed or failed reconciliation run.
type Report struct {
	RunID            uuid.UUID     `json:"run_id"`
	WindowStart      time.Time     `json:"window_start"`
	WindowEnd        time.Time     `json:"window_end"`
	StartedAt        time.Time     `json:"started_at"`
	CompletedAt      *time.Time    `json:"completed_at,omitempty"`
	Status           string        `json:"status"`
	CheckedAccounts  int           `json:"checked_accounts"`
	CheckedTransfers int           `json:"checked_transfers"`
	CheckedHolds     int           `json:"checked_holds"`
	DiscrepancyCount int           `json:"discrepancy_count"`
	Discrepancies    []Discrepancy `json:"discrepancies"`
	ErrorMessage     string        `json:"error_message,omitempty"`
}

// DefaultWindow returns the previous UTC calendar day [yesterday 00:00Z, today 00:00Z).
func DefaultWindow(now time.Time) (time.Time, time.Time) {
	utc := now.UTC()
	end := time.Date(utc.Year(), utc.Month(), utc.Day(), 0, 0, 0, 0, time.UTC)
	start := end.Add(-24 * time.Hour)
	return start, end
}
