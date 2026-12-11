-- name: CreateHold :one
INSERT INTO holds (id, wallet_id, amount, currency, status, hold_tx_id)
VALUES ($1, $2, $3, $4, 'held', $5)
RETURNING id, wallet_id, amount, currency, status, hold_tx_id, to_wallet_id, settle_tx_id, created_at, settled_at;

-- name: GetHold :one
SELECT id, wallet_id, amount, currency, status, hold_tx_id, to_wallet_id, settle_tx_id, created_at, settled_at
FROM holds
WHERE id = $1;

-- name: LockHold :one
SELECT id, wallet_id, amount, currency, status, hold_tx_id, to_wallet_id, settle_tx_id, created_at, settled_at
FROM holds
WHERE id = $1
FOR UPDATE;

-- name: SettleHold :one
UPDATE holds
SET status = $2,
    to_wallet_id = $3,
    settle_tx_id = $4,
    settled_at = now()
WHERE id = $1
RETURNING id, wallet_id, amount, currency, status, hold_tx_id, to_wallet_id, settle_tx_id, created_at, settled_at;
