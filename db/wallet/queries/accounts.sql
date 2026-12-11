-- name: CreateAccount :one
INSERT INTO accounts (kind, owner_id, name, currency, normal_balance)
VALUES ($1, $2, $3, $4, $5)
RETURNING id, owner_id, name, currency, normal_balance, created_at, kind, frozen;

-- name: GetAccount :one
SELECT id, owner_id, name, currency, normal_balance, created_at, kind, frozen
FROM accounts
WHERE id = $1;

-- name: ListAccountsByOwner :many
SELECT id, owner_id, name, currency, normal_balance, created_at, kind, frozen
FROM accounts
WHERE owner_id = $1
ORDER BY created_at ASC, id ASC;

-- name: GetSystemAccount :one
SELECT id, owner_id, name, currency, normal_balance, created_at, kind, frozen
FROM accounts
WHERE kind = 'system' AND name = $1 AND currency = $2;

-- name: GetAccountBalance :one
SELECT account_id, name, currency, balance
FROM account_balances
WHERE account_id = $1;

-- name: LockAccount :one
SELECT id FROM accounts WHERE id = $1 FOR UPDATE;
