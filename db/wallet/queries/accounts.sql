-- name: CreateAccount :one
INSERT INTO accounts (owner_id, name, currency, normal_balance)
VALUES ($1, $2, $3, $4)
RETURNING id, owner_id, name, currency, normal_balance, created_at;

-- name: GetAccount :one
SELECT id, owner_id, name, currency, normal_balance, created_at
FROM accounts
WHERE id = $1;

-- name: ListAccountsByOwner :many
SELECT id, owner_id, name, currency, normal_balance, created_at
FROM accounts
WHERE owner_id = $1
ORDER BY created_at ASC, id ASC;

-- name: GetAccountBalance :one
SELECT account_id, name, currency, balance
FROM account_balances
WHERE account_id = $1;
