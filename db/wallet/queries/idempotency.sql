-- name: ClaimIdempotencyKey :one
INSERT INTO idempotency_keys (
    scope,
    key,
    operation,
    fingerprint,
    retained_until
) VALUES (
    $1, $2, $3, $4, now() + (sqlc.arg(retention_interval)::text)::interval
)
ON CONFLICT (scope, key) DO NOTHING
RETURNING scope, key, operation, fingerprint, outcome, ledger_transaction_id, created_at, retained_until;

-- name: GetIdempotencyKey :one
SELECT scope, key, operation, fingerprint, outcome, ledger_transaction_id, created_at, retained_until
FROM idempotency_keys
WHERE scope = $1 AND key = $2;

-- name: CompleteIdempotencyKey :one
UPDATE idempotency_keys
SET outcome = $3,
    ledger_transaction_id = $4
WHERE scope = $1 AND key = $2 AND outcome IS NULL
RETURNING scope, key, operation, fingerprint, outcome, ledger_transaction_id, created_at, retained_until;

-- name: PurgeExpiredIdempotencyKeys :many
DELETE FROM idempotency_keys
WHERE ctid IN (
    SELECT ctid
    FROM idempotency_keys
    WHERE retained_until < now()
    ORDER BY retained_until
    FOR UPDATE SKIP LOCKED
    LIMIT $1
)
RETURNING scope, key;
