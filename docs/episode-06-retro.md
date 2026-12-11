# Episode 6 retro: Moving money safely

## What we built

Wallet Payments: lock both owned Accounts in ascending ID order (`FOR NO KEY UPDATE`), read Account Balance in a later statement, post debit/credit in one PostgreSQL transaction, retry only `40P01`/`40001` under one Ledger Transaction ID, bound waits with per-Payment deadline (5s) and `lock_timeout` (1s), and expose `POST /v1/wallets/{id}/transfers` with `insufficient_funds`, `unavailable`, and `outcome_unknown`.

## Compared with the course outline

| Course step | This schema |
|---|---|
| Naive transfer deadlocks | Naive path **double-spends** (no conflicting row updates). Deadlock appears only after request-order locking (Stages 1→3). |
| Stored balance + update | We keep derived Account Balance (ADR-0001 / glossary). Lock protects the *decision*, not a writable balance column. |
| `FOR UPDATE` | We chose `FOR NO KEY UPDATE` so Deposit FK `FOR KEY SHARE` does not serialize behind Payments (ADR-0003 / F13 green). |
| Isolation bump to fix races | READ COMMITTED + separate lock then balance statements; REPEATABLE READ would likely keep a stale sum without `40001` (Finding 3). |

## What surprised us

- Commit-time deferred triggers mean classification must treat `CommitError` wrapping a SQLSTATE as a definite abort, and commit failure *without* SQLSTATE as outcome-unknown.
- `export_test.go` hooks are invisible to other packages; F11 needed `postgres.SetBeforeCommitHook` in the production package.
- Cancel-while-waiting can surface as `context.Canceled` or as `unavailable` depending on where the wait breaks; both must leave zero rows for the Payment ID.

## What we would change

- Emit a structured “retried” counter in BreakIt evidence (today “Retried” stays 0 because faults are injected only in unit/integration hooks, not the storm).
- Consider mapping destination validation field names to `destination_wallet_id` in the HTTP layer so clients never see `destination_account_id`.
- Episode 7 must make `unavailable` truly safe for client replay; say so on the wire (Retry-After or docs) once keys exist.

## Roadmap / risk register

Updated in `docs/phase-1-plan.md` §E: double-spend and deadlock rows marked mitigated for Episode 6; ambiguous commit and hot-Account rows note remaining Episode 7/22 work. Finding 8 (balance sum under lock grows with history) stays on the Episode 22 risk line.

## Exit evidence

- Stages 6–8 tests green under `make test-integration`.
- Evidence table filled in `docs/episode-06-moving-money-safely.md` §4.7.
- ADR-0003 and glossary Payment term already in place from earlier stages.
