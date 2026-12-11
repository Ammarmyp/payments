# Safe Payment under Account locks

Wallet Payments (glossary: Amount from one owned Account to another as one Ledger Transaction) must enforce no overdraft while concurrent writers touch the same Accounts. Conservation is already enforced by PostgreSQL at COMMIT (ADR-0001); overdraft is not. We take explicit row locks on both Accounts in canonical ID order, read Account Balance only after both locks are held, post in the same database transaction, and retry that whole transaction only for a narrow, proven-abort SQLSTATE set. Until Episodes 8–10 anyone who can reach Wallet can Payment any Account—this path is a learning surface; Episode 12’s Transfer saga becomes the public money-out entry. “Unavailable, safe to retry” is only fully safe for client retries once Episode 7 idempotency lands.

## Protocol

**Protected balance.** Only the derived Account Balance of owned Accounts (credit-normal liabilities). A Payment may not leave the source owned Account below zero. Settlement is debit-normal cash (ADR-0002); a “negative” Settlement is not customer overdraft and is not protected by this protocol. Episode 12 will switch the protected quantity to available balance once holds exist.

**Lock mode.** `SELECT … FOR NO KEY UPDATE` on both Account rows. Payments must exclude each other (this mode conflicts with itself and with `FOR UPDATE`). Entry inserts take `FOR KEY SHARE` on `accounts` for the composite foreign key; that mode does not conflict with `FOR NO KEY UPDATE`, so concurrent Deposits are not serialized behind Payments and Payments are not serialized behind Deposit FK checks. `FOR UPDATE` would be correct for overdraft but would couple every Payment to every Deposit on the same Account for no invariant gain.

**Lock order.** Ascending Account ID. Source vs destination never decides order. Both IDs are sorted once, then both rows are locked in that order in a single locking statement (`WHERE id IN (…) ORDER BY id … FOR NO KEY UPDATE`) so every code path shares one order and there is no gap between acquiring the first and second lock under a different policy.

**Balance after lock.** Isolation stays **READ COMMITTED**. After both locks are held, Account Balance is read in a **later, separate statement** (existence, kind, Currency, and the overdraft check use that read). A single statement that locks and sums Entries can return a stale sum: under READ COMMITTED a waited lock re-checks the locked Account row, but other tables in that same statement keep the pre-wait snapshot (Episode 6 finding 3). REPEATABLE READ / SERIALIZABLE without redesign is rejected for this path: the transaction snapshot is fixed early, concurrent Payments change Entries not the locked Account row, so the balance sum can stay stale and no serialization failure is raised.

**Who locks.** Rule: any operation that reduces an owned Account’s Account Balance must run this lock → check → post protocol on every owned Account it debits. **Deposit stays lock-free**: it credits owned Accounts and debits Settlement; it does not reduce an owned balance. If a future writer reduces Settlement under a constraint that needs mutual exclusion, that writer adopts an explicit Settlement lock policy separately—do not silently put `FOR UPDATE` on Settlement for every Deposit.

**Lock-free post primitive.** The existing lock-free Ledger Transaction post remains valid for Deposit (and any writer that does not debit an owned Account). It must not be the money-out path: callers must not “read balance, then post” to move value out of an owned Account. Only the Payment deep operation may debit an owned Account.

## Semantics

**Same Account.** Reject as invalid input. A no-op success would mint a confusing success shape, burn a Ledger Transaction ID, and muddy later idempotency. There is no economic Payment to self.

**Missing / wrong kind / Currency.** Source missing, source not an owned Account, destination missing, or destination not an owned Account → not-found (same class as other owned-Account lookups; do not distinguish “missing” from “system” to the client). Request Currency or Account Currency mismatch, non-positive Amount, Amount above the cap, or same source and destination → validation error with fields. Checks that need row truth run after locks; cheap request-shape checks may run before.

**Amount cap.** Reuse the existing single-operation `MaxAmount` bound for Payments (typo ceiling), same idea as Deposit. The cap is not a substitute for the locked balance check.

**Insufficient funds.** After locks and balance read, if source Account Balance is strictly less than the Amount, abort the transaction and return a `RuleError` with stable code `insufficient_funds`. Persist nothing for that Ledger Transaction ID (no `transactions` row, no `entries`).

## Failure handling

**Definitely aborted, retryable.** Only SQLSTATE `40P01` (deadlock_detected) and `40001` (serialization_failure). Retry means re-run the **entire** lock → check → post transaction. Every attempt of one logical Payment uses the **same** application-generated Ledger Transaction ID.

**Definitely aborted, not retryable.** Any other PostgreSQL SQLSTATE (including `23505`, `23514`, `23503`, `55P03` lock_not_available, `57014` query_canceled, `25P02` in_failed_sql_transaction). Map to the matching domain or internal error; do not retry. Own rule failures (`insufficient_funds`, validation) are not retries.

**Outcome unknown.** If COMMIT was sent and the failure carries no SQLSTATE that proves abort (connection death, ambiguous network/context failure at commit), report a distinct outcome-unknown application error. **Never** re-execute that Payment under a new Ledger Transaction ID. Resolve later by reading whether that ID exists in the ledger (present → committed; absent → did not persist).

**Not committed, before COMMIT.** Context canceled or deadline exceeded while waiting (or other non-SQLSTATE failure before commit) → nothing persisted; surface unavailable (or the cancellation). Retrying inside the same request is a policy choice only while attempt budget and deadline remain; client-level replay safety waits for Episode 7.

**Retry budget.** Maximum **5** attempts. Full jitter: sleep `random(0, min(cap, base × 2^attempt))` with **base 20ms**, **cap 500ms**. Stop when attempts are exhausted, when the operation context is done (including during backoff; no sleep after the final attempt), or on any non-retryable outcome. Preserve the last cause for `errors.As`.

**Deadlines.** The Service always installs a per-Payment deadline when the caller’s context has none or outlives the policy maximum (policy maximum: **5s**). Each attempt also sets a transaction-scoped PostgreSQL `lock_timeout` (**1s**) so a blocked lock wait cannot hold a pool connection without bound. When the deadline fires, the context cancels, the waiting statement aborts, the transaction rolls back (prefer a short cleanup context for rollback if the request context is already done), and the connection returns to the pool. `lock_timeout` (`55P03`) is definite abort → unavailable, not a blind retry storm; remaining attempts may retry only if classified retryable and budget remains—`55P03` is not in the retryable set, so the Payment ends as unavailable.

## Structure

One deep Wallet operation owns lock, existence/kind/Currency checks, balance check, and post in a single PostgreSQL transaction. The Service depends on one narrow consumer-owned interface for that operation and does not compose “get balance then post.” SQLSTATE classification lives beside `InTx` in `internal/platform/postgres`. Backoff delay is a pure function. Wallet composes classification + backoff + the deep operation in the retry loop. Attempt logs carry attempt number, SQLSTATE if any, terminal outcome, request ID, and Ledger Transaction ID—not Amounts beyond ordinary access-log implications, not Owner IDs.

## Rejected alternatives

1. **In-process mutex keyed by Account.** Fails as soon as two Wallet replicas run; locks must live where the data lives.
2. **Optimistic read balance then post, no Account row locks.** With derived balances and no `accounts` row update, concurrent Payments take no conflicting locks and both commit → double-spend (F1). This is the unsafe protocol we reproduce first.
3. **SERIALIZABLE (or REPEATABLE READ) with no explicit locks.** Entries written by a concurrent Payment do not update the Account row; SSI / the repeatable snapshot need not abort the loser, so overdraft can still commit. Explicit locks at READ COMMITTED are the primary control; raising isolation is not a substitute.
4. **Session advisory locks.** Easy to order wrong, invisible to the Entry foreign-key lock story, and easy for a new writer to forget. Prefer locks on the Account rows every Entry insert already touches.
5. **Stored balance column with a CHECK.** Contradicts glossary Account Balance (derived) and invites drift from Entries; ADR-0001 keeps correctness in ledger constraints, not a second writable truth.
6. **Deferred trigger alone for non-negative owned balances.** At COMMIT, without holding the same Account locks in one order, two transactions can still each pass on a stale view; a correct trigger still needs the locking protocol underneath.

## Predictions (F1–F4)

Write these down before Stage 1 experiments; if a run contradicts a prediction, the run wins and this ADR is amended.

| # | Prediction |
|---|---|
| **F1** | Two sessions, Account balance 100, each posts an 80 debit with no Account locks: both commit; derived balance **-60**. After this protocol: exactly one Payment succeeds; balance **20**; the other ends `insufficient_funds` with no rows for its ID. |
| **F2** | Session 1 holds the Account lock and posts a Payment; Session 2 runs a **single** statement that locks and sums Entries and waits. After Session 1 commits, Session 2’s sum is the **pre-wait** balance (stale). With lock in one statement and sum in a **later** statement, Session 2’s sum matches the post-commit balance. |
| **F3** | Same lock protocol at **REPEATABLE READ**: Session 2 waits for the lock while Session 1 posts and commits; Session 2 then reads balance and posts. Session 2 sees a **stale** balance from its fixed snapshot and can overdraw; **no** `40001`, because the Account row was locked but not updated as the write conflict signal. |
| **F4** | Session 1 locks A then waits for B; Session 2 locks B then waits for A (request order): after `deadlock_timeout`, **one** session aborts with **`40P01`**; the other can proceed. `pg_locks` while both wait shows the cycle. |

## Consequences

Implementers must not guess lock mode (`FOR NO KEY UPDATE`) or the retryable set (`40P01`, `40001` only). Canonical order is Account ID ascending in one locking statement; balance is a post-lock statement at READ COMMITTED; Deposit remains lock-free under the “reduces owned balance” rule; insufficient funds is `RuleError` / `insufficient_funds` with no persisted ledger rows. HTTP shapes and Store APIs are left to the Episode 6 implementation stages.
