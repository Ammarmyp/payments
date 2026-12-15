-- Idempotency key records (ADR-0004). Separate from append-only ledger tables
-- so records can be purged and final rejections can be stored without a
-- Ledger Transaction.
--
-- Claim inserts a row with outcome NULL inside the money-moving transaction;
-- CompleteIdempotencyKey sets the final outcome before COMMIT. Concurrent
-- duplicates wait on the primary key until the winner commits or rolls back.
-- A committed NULL outcome is a bug (never expected); readers treat only
-- non-NULL outcomes as final.

CREATE TABLE idempotency_keys (
    scope text NOT NULL,
    key text NOT NULL,
    operation text NOT NULL,
    fingerprint text NOT NULL,
    outcome text,
    ledger_transaction_id uuid,
    created_at timestamptz NOT NULL DEFAULT now(),
    retained_until timestamptz NOT NULL,
    PRIMARY KEY (scope, key),
    CONSTRAINT idempotency_keys_outcome_check CHECK (
        outcome IS NULL
        OR outcome IN ('success', 'insufficient_funds')
    ),
    CONSTRAINT idempotency_keys_success_has_tx CHECK (
        outcome IS NULL
        OR (outcome = 'success' AND ledger_transaction_id IS NOT NULL)
        OR (outcome = 'insufficient_funds' AND ledger_transaction_id IS NULL)
    ),
    CONSTRAINT idempotency_keys_key_len CHECK (char_length(key) BETWEEN 1 AND 255),
    CONSTRAINT idempotency_keys_scope_len CHECK (char_length(scope) BETWEEN 1 AND 512)
);

CREATE INDEX idempotency_keys_retained_until_idx ON idempotency_keys (retained_until);
