-- name: CreateTransfer :one
INSERT INTO transfers (
    user_id, idempotency_key, from_wallet_id, to_wallet_id,
    amount, currency, target_amount, target_currency, fx_rate, fx_rate_micros, quoted_at, state
)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, 'pending')
ON CONFLICT (user_id, idempotency_key) DO NOTHING
RETURNING id, user_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, state, failure_reason, attempts, next_attempt_at, version, created_at, updated_at, target_amount, target_currency, fx_rate, fx_rate_micros, quoted_at;

-- name: GetTransferByID :one
SELECT id, user_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, state, failure_reason, attempts, next_attempt_at, version, created_at, updated_at, target_amount, target_currency, fx_rate, fx_rate_micros, quoted_at
FROM transfers
WHERE id = $1;

-- name: GetTransferByKey :one
SELECT id, user_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, state, failure_reason, attempts, next_attempt_at, version, created_at, updated_at, target_amount, target_currency, fx_rate, fx_rate_micros, quoted_at
FROM transfers
WHERE user_id = $1 AND idempotency_key = $2;

-- name: ClaimTransfers :many
UPDATE transfers
SET next_attempt_at = $1,
    attempts = attempts + 1,
    updated_at = now()
WHERE id IN (
    SELECT t.id
    FROM transfers t
    WHERE t.state IN ('pending', 'funds_held', 'compensating')
      AND t.next_attempt_at <= now()
    ORDER BY t.next_attempt_at ASC
    LIMIT $2
    FOR UPDATE SKIP LOCKED
)
RETURNING id, user_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, state, failure_reason, attempts, next_attempt_at, version, created_at, updated_at, target_amount, target_currency, fx_rate, fx_rate_micros, quoted_at;

-- name: AdvanceTransfer :one
UPDATE transfers
SET state = $4,
    failure_reason = $5,
    next_attempt_at = $6,
    version = version + 1,
    updated_at = now()
WHERE id = $1 AND state = $2 AND version = $3
RETURNING id, user_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, state, failure_reason, attempts, next_attempt_at, version, created_at, updated_at, target_amount, target_currency, fx_rate, fx_rate_micros, quoted_at;

-- name: RetryTransfer :one
UPDATE transfers
SET next_attempt_at = $3,
    version = version + 1,
    updated_at = now()
WHERE id = $1 AND version = $2
RETURNING id, user_id, idempotency_key, from_wallet_id, to_wallet_id, amount, currency, state, failure_reason, attempts, next_attempt_at, version, created_at, updated_at, target_amount, target_currency, fx_rate, fx_rate_micros, quoted_at;

-- name: InsertStep :exec
INSERT INTO transfer_steps (transfer_id, from_state, to_state, reason)
VALUES ($1, $2, $3, $4);
