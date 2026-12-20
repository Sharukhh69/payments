-- name: CreateReconciliationRun :one
INSERT INTO reconciliation_runs (window_start, window_end, status)
VALUES ($1, $2, 'running')
RETURNING id, window_start, window_end, started_at, completed_at, status, checked_accounts, checked_transfers, checked_holds, discrepancy_count, error_message;

-- name: CompleteReconciliationRun :one
UPDATE reconciliation_runs
SET completed_at      = now(),
    status            = $2,
    checked_accounts  = $3,
    checked_transfers = $4,
    checked_holds     = $5,
    discrepancy_count = $6,
    error_message     = $7
WHERE id = $1
RETURNING id, window_start, window_end, started_at, completed_at, status, checked_accounts, checked_transfers, checked_holds, discrepancy_count, error_message;

-- name: GetReconciliationRun :one
SELECT id, window_start, window_end, started_at, completed_at, status, checked_accounts, checked_transfers, checked_holds, discrepancy_count, error_message
FROM reconciliation_runs
WHERE id = $1;

-- name: ListReconciliationRuns :many
SELECT id, window_start, window_end, started_at, completed_at, status, checked_accounts, checked_transfers, checked_holds, discrepancy_count, error_message
FROM reconciliation_runs
ORDER BY started_at DESC, id DESC
LIMIT $1 OFFSET $2;

-- name: InsertReconciliationDiscrepancy :one
INSERT INTO reconciliation_discrepancies (
    run_id, check_type, severity, currency, expected_amount, actual_amount, delta_amount, entity_id, details
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
RETURNING id, run_id, check_type, severity, currency, expected_amount, actual_amount, delta_amount, entity_id, details, resolution_status, created_at;

-- name: ListDiscrepanciesByRun :many
SELECT id, run_id, check_type, severity, currency, expected_amount, actual_amount, delta_amount, entity_id, details, resolution_status, created_at
FROM reconciliation_discrepancies
WHERE run_id = $1
ORDER BY created_at ASC, id ASC;
