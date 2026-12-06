-- name: CreateTransaction :one
INSERT INTO transactions (description)
VALUES ($1)
RETURNING id, description, created_at;

-- name: CreateEntry :one
INSERT INTO entries (transaction_id, account_id, direction, amount, currency)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, transaction_id, account_id, direction, amount, currency, created_at;

-- name: ListEntriesByAccount :many
SELECT id, transaction_id, account_id, direction, amount, currency, created_at
FROM entries
WHERE account_id = $1 AND id < $2
ORDER BY id DESC
LIMIT $3;
