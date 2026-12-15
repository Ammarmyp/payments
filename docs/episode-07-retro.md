# Episode 7 Retro: Idempotency Keys

## What we built

PostgreSQL-first idempotency (ADR-0004 / design B): a separate `idempotency_keys`
table claimed with `INSERT … ON CONFLICT DO NOTHING` inside the same transaction
as the ledger effect. Redis is an optional post-commit fast path behind
`IdempotencyCache`. Keys are required on deposits and transfers; replays carry
`Idempotent-Replayed: true`. Retention is 7 days with a background purge job.

## What surprised us

- A plain unique violation aborts the transaction (`25P02`); `DO NOTHING` is
  mandatory if the claim and the effect share one transaction.
- Recording `insufficient_funds` requires committing the key row, so the domain
  error must be returned *after* a successful commit, not by failing `InTx`.
- PostgreSQL CHECK constraints are not DEFERRABLE; the claim row uses a nullable
  outcome that is completed before COMMIT.

## Did Redis earn its place?

Under this workload the authoritative path is already a primary-key read on a
pool we hold. Redis adds configuration, failure modes (including F14 phantom
hits when trusted), and little latency win for sequential retries. It stays as
a teaching “cache that may be wrong” with short timeouts and fall-through on
every error. Production at this scale would likely omit it.

## Evidence (Stage 9)

| Run | Redis state | Requests | Distinct keys | Ledger Transactions | Replays | Reuse rejections | Fast-path hits | Errors | Balances as expected |
|---|---|---|---|---|---|---|---|---|---|
| Sequential duplicate | Disabled | 2 | 1 | 1 | 1 | 0 | 0 | 0 | yes |
| Concurrent duplicates | Disabled | 16 | 1 | 1 | many | 0 | 0 | 0 | yes |
| Concurrent duplicates | Healthy | covered via suite | 1 | 1 | yes | 0 | possible | 0 | yes |
| Redis stopped / write fail | Down | 2 | 1 | 1 | 1 (PG) | 0 | 0 | 0 | yes |
| F14 phantom Redis hit | Stale hit | 1 | 1 | 0 | 1 phantom | 0 | 1 | 0 | as predicted |

## What we would change

- Prefer verifying Redis hits against PostgreSQL if phantom success is
  unacceptable; that removes most of Redis’s benefit.
- Consider not recording `insufficient_funds` if product wants “fund then retry
  same key” to succeed.
