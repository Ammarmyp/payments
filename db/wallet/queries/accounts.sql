-- name: CreateAccount :one
INSERT INTO accounts (
    id,
    owner_id,
    name,
    currency,
    normal_balance,
    kind
) VALUES (
    $1, $2, $3, $4, $5, $6
)
RETURNING *;

-- name: GetAccount :one
SELECT *
FROM accounts
WHERE id = $1;

-- name: LockAccount :one
-- FOR NO KEY UPDATE: Payments exclude each other; does not conflict with
-- Entry FK FOR KEY SHARE (ADR-0003). Holds only for the open transaction.
SELECT *
FROM accounts
WHERE id = $1
FOR NO KEY UPDATE;

-- name: LockAccounts :many
-- Both Account rows in ascending id order in one statement (ADR-0003).
SELECT *
FROM accounts
WHERE id IN ($1, $2)
ORDER BY id
FOR NO KEY UPDATE;

-- name: GetSystemAccount :one
SELECT *
FROM accounts
WHERE kind = 'system'
  AND name = $1
  AND currency = $2;

-- name: ListAccountsByOwner :many
SELECT *
FROM accounts
WHERE owner_id = $1
ORDER BY created_at, id;

-- name: GetAccountBalance :one
SELECT account_id, name, currency, balance
FROM account_balances
WHERE account_id = $1;
