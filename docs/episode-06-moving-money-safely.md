# Episode 6 Plan: Moving Money Safely

Status: Stages 0–9 implemented in the working tree (see `docs/episode-06-retro.md`). This document remains the plan and evidence record.

This expands section F of `docs/phase-1-plan.md` into a working plan grounded in
the code as it stands at commit `39694c7`. It follows the Episode Brief format
from `docs/prompt.md` and the operating rules there: no implementation code,
recommendations labeled must / should / nice to have.

Where this document and the Phase 1 brief differ, the difference is called out
in "Findings that change the plan". The Phase 1 acceptance criteria still apply.

## Verification status of the claims in this plan

| Claim type | How it was established |
|---|---|
| What the code does today | Read from the repository. |
| `go test -race` does not work on this machine | Run: fails with `-race requires cgo` (`CGO_ENABLED=0`, no `gcc` on PATH). |
| Integration tests skip without `TEST_DATABASE_URL` | Read: three `t.Skip` sites (`db/wallet/invariants_test.go`, `internal/wallet/store_account_test.go`, `internal/platform/postgres/tx_test.go`). |
| PostgreSQL locking and snapshot behavior | **Predicted from PostgreSQL documentation, not run.** Docker was not running when this was written. Every such claim is marked "predicted" and is something you reproduce in Stage 1 to 4. |

Treat the predictions as hypotheses for the PREDICT step of the working loop.
If an experiment contradicts one, the experiment wins and this plan gets
corrected in the retro.

## Scope

In scope:

- One Wallet operation that moves an Amount between two owned Accounts of the
  same Currency: lock, check, post, in one PostgreSQL transaction.
- Deterministic lock ordering, bounded retries with jitter, bounded waiting.
- Classification of database failures into definitely-aborted, not-retryable,
  and outcome-unknown.
- A temporary HTTP endpoint on Wallet and the error contract it needs.
- Reproductions of double-spend and deadlock, and evidence the fix holds.

Out of scope (do not pull forward):

| Topic | Where it belongs |
|---|---|
| Client-supplied idempotency keys, replaying responses | Episode 7 |
| Who is allowed to move whose money | Episodes 8 and 10 |
| Holds, available balance, the Transfer saga | Episode 12 |
| Cross-Currency movement | Episode 18 |
| Prometheus metrics | Episode 14 (log-based evidence is enough here) |
| testcontainers | Episode 15 |

Known gap to state in the ADR: until Episodes 8 to 10, anyone who can reach the
Wallet API can move funds out of any Account. The endpoint added here is a
learning surface. Episode 12 replaces it as the public entry point.

## 1. Where this lands in the current code

| Location | Today | Pressure from Episode 6 |
|---|---|---|
| `internal/wallet/store_post.go` `PostLedgerTransaction` | Inserts one `transactions` row and N `entries` rows inside `postgres.InTx`. No locks, no balance decision. Exported. | Must not become the money-out path. A second, deeper operation owns lock, check, post. Decide what happens to the exported primitive. |
| `internal/wallet/service.go` `Deposit` | Reads the Account and the Settlement Account outside any transaction, then posts. | Decide whether Deposit joins the lock protocol (see finding 2). |
| `internal/wallet/service.go` `Service` | Holds a concrete `*Store`. | Introduce one consumer-owned interface around the deep operation, not around every Store method. |
| `internal/platform/postgres/tx.go` `InTx` | Commits in a `defer`, wraps commit failure as `postgres: commit: %w`, rolls back with the caller's context. | Deferred triggers and commit-time failures surface from here. Retry must wrap the whole `InTx` call. Commit-time errors need classification. |
| `db/wallet/queries/accounts.sql` | `GetAccount`, `GetAccountBalance` (via the `account_balances` view). No locking query. | Needs a locking read with a canonical order, and a balance read issued after the lock. |
| `db/wallet/migrations/000001_init_ledger.up.sql` | `entries (account_id, currency)` has a composite foreign key to `accounts (id, currency)`. Balance trigger is deferred to COMMIT. | The foreign key takes a row lock on `accounts` for every Entry insert (finding 2). |
| `internal/platform/apperr/apperr.go` | Codes: `invalid_argument`, `not_found`, `failed_precondition`, `conflict`, `internal`. | No way to say "insufficient funds", "try again later", or "outcome unknown" (finding 6). |
| `internal/platform/httpx/error.go` `statusFor` | `FailedPrecondition` maps to HTTP 412. | 412 is for conditional request headers. Wrong home for a business rejection. |
| `cmd/wallet/main.go` | `ReadHeaderTimeout` only. No handler deadline, no `lock_timeout`, pool `MaxConns` 10. | A transfer waiting on a row lock waits indefinitely and holds a pooled connection while it does (finding 5). |
| `Makefile` `test` | `go test ./...` once, no race flag, no repetition. | Concurrency evidence needs a required-integration target, `-race`, and `-count`. |
| `GLOSSARY.md` | Ledger Transaction: "Avoid: Transfer (that is a different service)". | The episode needs a name for this operation (finding 7). |

## 2. Findings that change the plan

These come from reading your schema and code. They are why this plan is not the
generic "naive transfer, then deadlock, then lock ordering" script.

### Finding 1: the naive transfer here will double-spend, not deadlock (predicted)

Your balances are derived (`account_balances` view) and no code path updates an
`accounts` row. A naive transfer (read balance, then insert Entries) takes no
conflicting row locks, so two opposite transfers have nothing to deadlock on.
What you get instead is the lost-update anomaly: both read the same balance,
both post.

The course outline's "naive transfer -> deadlocks" step most likely assumes a
stored balance column that each transfer updates. That is a different schema.

Consequence for staging: the deadlock only appears after you add explicit locks
in request order. So the sequence for you is:

1. No locks: prove double-spend.
2. Lock source then destination: double-spend gone, deadlock introduced.
3. Lock in canonical order: deadlock gone.
4. Retries: defense for the cases ordering does not cover.

### Finding 2: your foreign key makes lock strength a real decision (predicted)

Every `INSERT INTO entries` checks the composite foreign key by taking
`FOR KEY SHARE` on the referenced `accounts` row. `FOR KEY SHARE` conflicts with
`FOR UPDATE` and with nothing weaker.

| If transfers lock Accounts with | Effect on a concurrent Deposit to the same Account |
|---|---|
| `FOR UPDATE` | Deposit's Entry insert blocks until the transfer ends, and a transfer blocks behind an in-flight Deposit. |
| `FOR NO KEY UPDATE` | Deposits do not block. Transfers still exclude each other. |

Both are correct for the no-overdraft invariant if every debiting operation
takes the lock. They differ in contention and in what you have to reason about.
You must choose deliberately and write down why.

Related trap: the Settlement Account is touched by every Deposit in a Currency.
Today those take only shared key locks. If Deposit is ever "fixed" to take an
exclusive lock on Settlement, every deposit in that Currency runs one at a time.

### Finding 3: lock and balance read must be separate statements (predicted)

Under READ COMMITTED each statement gets a fresh snapshot. A statement that
waits for a row lock re-checks the locked row when it wakes, but any other
table it reads in that same statement is still seen through the snapshot taken
before the wait.

So a single statement that locks the Account and also sums its Entries can
return a stale balance. The lock must be acquired by one statement and the
balance computed by a later one.

A second trap worth predicting before you test it: raising the isolation level
to REPEATABLE READ looks safer and is likely worse for this design. The
transaction's snapshot is fixed at its first statement, the Account row was
only locked by the other transaction (never modified), so no serialization
failure is raised, and the balance sum misses the other transaction's Entries.
Write down what you expect before running it.

### Finding 4: `InTx` is where the ambiguity lives

- Your balance and non-empty checks are deferred constraint triggers. They fire
  inside `COMMIT`, so `check_violation` arrives as a commit error. That one is
  a definite abort.
- A commit can also fail because the connection died or the context was
  canceled while `COMMIT` was in flight. Then you do not know whether the
  transaction committed.
- `InTx` wraps both as `postgres: commit: ...` with `%w`. Classification must
  therefore look through the wrap for a PostgreSQL error with a SQLSTATE, and
  treat "commit was sent, no SQLSTATE came back" as outcome-unknown.
- `InTx` rolls back with the caller's context. If that context is already
  canceled the rollback cannot be sent. Phase 1 flagged this as should-do; it
  becomes more visible once requests are canceled while waiting on locks.

You already have the tool that resolves ambiguity: Ledger Transaction IDs are
application-generated before the insert. One ID reused across every attempt of
one logical operation means a later attempt, or a status lookup, can tell
"already committed" from "never happened".

### Finding 5: nothing bounds waiting today

There is no request deadline, no `lock_timeout`, and no statement timeout. A
transfer blocked on a row lock holds one of 10 pooled connections until the
client gives up. `/readyz` pings through the same pool. Enough blocked
transfers on one hot Account will starve balance reads and can fail readiness.

"Retry is bounded by the caller's context" is an empty promise until some
deadline actually exists.

### Finding 6: the error taxonomy cannot express this episode's outcomes

| Outcome | What exists today |
|---|---|
| Insufficient funds | Nothing specific. `failed_precondition` is a class, not a reason, and maps to HTTP 412. |
| Retries exhausted, lock wait timed out | No "unavailable, safe to retry" class. Falls through to 500. |
| Outcome unknown | Falls through to 500, indistinguishable from a bug. |

Phase 1 already listed "error-contract decisions" under Milestone 0. This
episode forces the decision.

### Finding 7: the glossary forbids the obvious name

`GLOSSARY.md` says to avoid "Transfer" for a Ledger Transaction because that
word is reserved for a different service. This plan uses lowercase "transfer"
as the course's word for the operation. Before coding, decide the domain term
for "a Ledger Transaction that moves an Amount from one owned Account to
another" and record it in the glossary. The existing precedent is useful: the
glossary already treats `/v1/wallets` as a resource name rather than a domain
entity.

### Finding 8: the balance read grows with history

The derived balance sums every Entry of the Account. That sum now runs while
the Account lock is held. For an Account with a long history the critical
section gets longer with every Entry. Not a problem to solve now (and a stored
balance would contradict the glossary and ADR-0001), but measure it in the
hot-Account stretch goal and add it to the risk register for Episode 22.

### Finding 9: test evidence has gaps on this machine

- Race detector: unavailable until cgo and a C compiler are set up, or the race
  run happens in a Linux container or WSL.
- Integration tests skip silently when the variable is missing.
- `.env.example` points `TEST_DATABASE_URL` at the development database and no
  test cleans up. Conservation checks must be scoped to Accounts created by the
  test, never "sum the whole table".

## 3. Entry gate

Do these before Stage 1. None of them is done yet: the repository has no
migration after `000002` and no ADR after `0002`.

| Priority | Item | Origin | Why it gates this episode |
|---|---|---|---|
| **Must** | A test target that fails when PostgreSQL tests did not run | Phase 1, Milestone 0 | A skipped concurrency test proves nothing. |
| **Must** | Checked arithmetic or bounded totals in posting validation | Phase 1, Milestone 0 | The transfer adds amounts and compares against a balance. |
| **Must** | Ledger Transaction finalization and Account economic-field immutability | Phase 1, Milestone 0 | Phase 1 decision 1 orders these first. The transfer itself re-checks under lock, but Deposit reads the Account outside a transaction and relies on `currency` and `kind` never changing. |
| **Must** | A working `-race` run (local cgo toolchain, container, or WSL) | New, finding 9 | Half the test plan depends on it. |
| **Must** | ADR for safe Account transfer, written and critiqued | Phase 1 "next action" | Step 2 of the working loop. No build before design. |
| **Must** | Domain term decided and added to `GLOSSARY.md` | New, finding 7 | Names leak into types, routes, and tests. |
| **Should** | Error-contract decision | Phase 1, Milestone 0, and finding 6 | Otherwise it gets improvised inside the handler. |

## 4. Episode Brief

### 4.1 Problem statement and the invariant at risk

Move an Amount from one owned Account to another, exactly once per logical
operation, with no observable intermediate state, while other requests touch
the same Accounts.

Invariants:

> I1. Conservation: for every committed transfer, debits equal credits in the
> Currency. Already enforced by PostgreSQL at COMMIT.
>
> I2. No overdraft: no owned Account's balance is negative after any committed
> transfer. **Not enforced by anything today.**
>
> I3. One logical operation produces at most one Ledger Transaction, including
> across internal retries.

I1 is why balanced double-entry feels safe. I2 is the one at risk: two
transactions can each be balanced and together overdraw an Account.

### 4.2 Concepts to understand first

Read these; do not rely on summaries. The "look for" column is what to extract.

| Source | Look for |
|---|---|
| PostgreSQL docs, Explicit Locking, row-level locks | The conflict table for the four row lock modes. Which mode a foreign-key check takes. |
| PostgreSQL docs, Explicit Locking, deadlocks | How detection works, what `deadlock_timeout` controls, which transaction is aborted. |
| PostgreSQL docs, Transaction Isolation, Read Committed | The paragraph on what a statement sees after waiting for a row lock. |
| PostgreSQL docs, Transaction Isolation, Repeatable Read and Serializable | When `40001` is raised and when it is not. |
| PostgreSQL docs, `SELECT`, the locking clause | The caveat about `ORDER BY` combined with a locking clause. |
| PostgreSQL docs, Appendix A error codes | `40P01`, `40001`, `55P03`, `57014`, `23505`, `23514`, `25P02`. |
| PostgreSQL docs, `lock_timeout`, `statement_timeout`, `log_lock_waits` | Scope of each setting and how to set one for a single transaction. |
| PostgreSQL docs, `pg_locks` and `pg_stat_activity` | How to see who waits on whom. |
| pgx v5 docs: `pgconn.PgError`, `pgconn.SafeToRetry`, `pgconn.Timeout`, `pgx.ErrTxCommitRollback` | What each tells you about whether the server acted. |
| AWS Architecture Blog, "Exponential Backoff and Jitter" | Why full jitter beats equal jitter under contention. |
| Amazon Builders' Library, "Timeouts, retries, and backoff with jitter" | Retry budgets and why retries amplify overload. |
| Go docs: `context`, `time.Timer`, `math/rand/v2`, `testing/synctest` | Cancelable waiting, and testing time-dependent code without real sleeps. |

Not yet: sagas, two-phase commit, distributed locks. This episode is one
database transaction.

### 4.3 Design questions to answer before coding

Write your answers in the ADR. I will challenge each with a failure scenario.

Protocol:

1. Which balance is protected, and for which Account Kinds? What does a
   debit-normal Settlement Account going "negative" even mean?
2. Which row lock mode, and why that one given finding 2?
3. What is the canonical lock order? What guarantees the order is the same
   whether it is decided in Go or in SQL? One locking statement or two?
4. In which statement is the balance read, relative to the lock, and at which
   isolation level? Defend the answer against finding 3.
5. Which existing writers must adopt the protocol? State the rule in one
   sentence that a future contributor could apply to a new operation. Does
   Deposit fall under it?
6. What happens to the exported, lock-free `PostLedgerTransaction`? How do you
   stop it from being used to debit an owned Account?

Semantics:

7. Transfer to the same Account: reject or no-op? Why?
8. Destination missing, destination is a System Account, Currency mismatch:
   which error for each, and does the answer reveal whether an Account exists?
9. Is there a maximum Amount? Today `MaxAmount` is documented as a deposit
   limit.

Failure handling:

10. Which errors prove PostgreSQL aborted the transaction? Which prove nothing?
11. After an outcome-unknown commit, what does the caller get, and how can the
    truth be established later?
12. Attempt limit, base delay, cap, jitter strategy. What bounds total time
    when the caller supplied no deadline?
13. Where does the deadline come from: HTTP layer, Service, or database
    setting? What happens to the pooled connection when it fires?

Structure:

14. Which layer owns lock, check, post, and what is the one interface the
    Service depends on? Where does the retry loop live, and which package owns
    SQLSTATE classification?

Rejected alternatives: state at least three and why each loses for this system.
Candidates: application mutex, optimistic balance check without locks,
`SERIALIZABLE` with retries and no explicit locks, advisory locks, a stored
balance column with a CHECK constraint, a deferred trigger that enforces
non-negative balances.

### 4.4 Constraints and acceptance criteria

**Must**

- Lock, existence and Kind checks, Currency check, balance check, and posting
  happen in one PostgreSQL transaction.
- Both Account locks are acquired in one canonical order on every code path.
- The balance used for the decision is read after both locks are held, in a
  later statement.
- Insufficient funds persists nothing: zero `transactions` rows, zero
  `entries` rows for that ID.
- A retry re-runs the whole transaction, only after a definite abort that is
  classified retryable.
- Attempts and total elapsed time are bounded even with no caller deadline.
- Backoff uses jitter and stops immediately when the context ends.
- All attempts of one logical operation use one Ledger Transaction ID.
- Outcome-unknown is reported as such and never triggers a blind re-execution
  with a new ID.
- No request can wait on a lock without bound.
- Existing deposit behavior and all current tests stay green.

**Should**

- The Service does not compose "get balance, then post". It calls one deep
  operation.
- Classification, delay calculation, and the retry loop are each testable
  without a database.
- Every attempt logs attempt number, SQLSTATE if any, and outcome, with the
  request ID and the Ledger Transaction ID. No Amounts beyond what the access
  log already implies, no Owner IDs.
- `FailedPrecondition` no longer maps to HTTP 412.
- Rollback uses a short cleanup context instead of the request context.

**Nice to have**

- Lock wait time recorded separately from total duration.
- A hot-Account benchmark with the numbers written down.

API contract for discussion (shape only; you decide and defend it):

| Aspect | Proposal to critique |
|---|---|
| Route | `POST /v1/wallets/{id}/transfers`, consistent with `/deposits` |
| Body | destination wallet ID, Amount in minor units, Currency |
| Success | 201 with the Ledger Transaction ID, the Amount, and the Currency |
| Source missing, System Account, or malformed ID | 404, same as every other `/v1/wallets/{id}` route |
| Invalid Amount, Currency mismatch, same Account | 422 `invalid_input` with fields, same as Deposit |
| Destination missing or not an owned Account | Your decision (question 8) |
| Insufficient funds | Stable reason code, distinct from validation. Status is your decision. |
| Retries exhausted or lock wait timed out | "Unavailable, safe to retry later" class. New in `apperr`. |
| Outcome unknown | Distinct from both of the above. Your decision. |

### 4.5 Failure scenarios to reproduce, and proof of the fix

Each scenario has a prediction to write down first, a way to force it, and the
evidence that closes it.

| # | Scenario | How to force it | Evidence the fix holds |
|---|---|---|---|
| F1 | Double-spend with no locks | Two explicit sessions, in the style of `db/wallet/invariants_test.go`: both read the balance of an Account holding 100, then both post a debit of 80. No timing luck needed. | Before: balance is -60. After the protocol: exactly one succeeds, balance is 20. |
| F2 | Stale balance from a single lock-and-sum statement | Session 1 holds the lock and posts. Session 2 runs the combined statement and waits. Session 1 commits. | Session 2's result shows the stale balance. With separate statements it shows the new one. |
| F3 | REPEATABLE READ makes it worse | Lock protocol at REPEATABLE READ. Session 2 requests the lock while Session 1 holds it. Session 1 posts and commits. Session 2 then reads the balance and posts. | Record what actually happens against your prediction. |
| F4 | Deadlock from request-order locking | Session 1 locks A. Session 2 locks B. Session 1 requests B. Session 2 requests A. | One session receives `40P01`. Capture `pg_locks` while both wait. |
| F5 | Canonical order removes that deadlock | Many goroutines doing A to B and B to A, released together, repeated with `-count`. | Zero `40P01` across all runs. Total across A and B unchanged. |
| F6 | Mid-operation failure | Fail after the debit Entry is inserted and before the credit. | No rows for that Ledger Transaction ID. |
| F7 | Cancellation while waiting for a lock | Hold the lock from a second session, cancel the transfer's context. | Returns promptly, nothing persisted, pool connection count returns to baseline. |
| F8 | Retryable abort then success | Inject one `40P01` or `40001` on the first attempt. | One Ledger Transaction, one ID, attempt count 2 in the log. |
| F9 | Retry exhaustion | Inject a retryable abort on every attempt. | Fixed number of attempts, the "unavailable" error, original cause still reachable with `errors.As`. |
| F10 | Non-retryable database error | Force a foreign-key or check violation. | Exactly one attempt. |
| F11 | Outcome unknown | Fail the commit with a non-PostgreSQL error after the work succeeded. | Reported as unknown. No second Ledger Transaction is ever created for that operation. |
| F12 | Lock pile-up on a hot Account | More concurrent transfers from one Account than the pool has connections, with one session holding the lock. | Waiting is bounded, balance reads on other Accounts still answer, `/readyz` stays healthy. |
| F13 | Deposit racing a transfer on the same Account | Concurrent deposits and transfers, repeated. | Never negative. No deadlock. Matches your answer to question 2. |

```mermaid
sequenceDiagram
    participant S1 as Session 1, A to B
    participant PG as PostgreSQL
    participant S2 as Session 2, B to A
    S1->>PG: lock Account A, granted
    S2->>PG: lock Account B, granted
    S1->>PG: lock Account B, waits on Session 2
    S2->>PG: lock Account A, waits on Session 1
    Note over PG: deadlock_timeout elapses, cycle found
    PG-->>S2: 40P01, transaction aborted
    PG-->>S1: lock on B granted
```

Notes on forcing these:

- The default `deadlock_timeout` is one second, so each provoked deadlock costs
  about a second. Which session is aborted depends on timing. Assert on "one
  of them got `40P01` and the other finished", not on which.
- After canonical ordering, the retry path is nearly unreachable in normal
  operation. That is exactly why F8 to F11 need injected faults. Recovery code
  that only runs in production incidents is the code that fails then.

How an attempt's error is classified (this is the decision tree to implement
and to test row by row):

```mermaid
flowchart TD
    E[Attempt returned an error] --> O{Raised by our own rule checks?}
    O -->|Yes| O1[Rolled back. Return the domain error. No retry.]
    O -->|No| D{PostgreSQL error with a SQLSTATE?}
    D -->|Yes| C{Retryable class, 40P01 or 40001?}
    C -->|Yes| R[Definitely aborted. Retry the whole transaction if budget remains.]
    C -->|No| N[Definitely aborted. No retry. Map to a domain or internal error.]
    D -->|No| P{Had COMMIT been sent?}
    P -->|No| X[Not committed. Report unavailable. Retrying is a policy choice.]
    P -->|Yes| U[Outcome unknown. Never re-execute under a new ID.]
```

### 4.6 Test plan (cases only)

Unit, no database:

- Amount zero, negative, above the maximum.
- Same source and destination. Nil IDs.
- Canonical ordering: both input orders produce the same lock order.
- Checked arithmetic at the boundaries.
- Classification table: each SQLSTATE in 4.2, a wrapped PostgreSQL error, a
  commit-wrapped PostgreSQL error, a plain network error before commit, a
  plain error at commit, `context.Canceled`, `context.DeadlineExceeded`.
- Delay calculation: within bounds for every attempt, capped, never negative.
- Retry loop: stops at the attempt limit, stops when the context ends during
  backoff, does not sleep after the final attempt, preserves the last cause.
- Error mapping: each new domain error to its HTTP status and stable code.

Integration, real PostgreSQL:

- Success: exact balances on both sides, one Ledger Transaction, two Entries.
- Transfer of the entire balance leaves exactly zero.
- One minor unit more than the balance is rejected and persists nothing.
- Missing source, missing destination, System Account on either side.
- Currency mismatch between the Accounts, and between request and Accounts.
- F6, F7, F8, F10, F11 from the table above.
- All attempts of a retried operation carry one Ledger Transaction ID.
- Deposits still work, and still do not require a balance.

Concurrency, real PostgreSQL, run repeatedly:

- F1 as a documented reproduction of the unsafe protocol.
- F4 as a documented reproduction of unordered locking.
- Two overspending transfers from one Account: exactly one succeeds.
- N transfers of 1 from an Account holding fewer than N: successes equal the
  starting balance, the rest are insufficient funds, final balance is zero.
- Opposite-direction storm between two Accounts (F5).
- Ring of three or more Accounts, each sending to the next.
- Hot Account fan-out and fan-in.
- F13.
- For every one of these: totals before and after, per Currency, scoped to the
  Accounts the test created, plus counts of each outcome.

Handler, through the HTTP stack, in the style of `handler_api_test.go`:

- 201 shape, and that it leaks no ledger internals.
- Each row of the API contract table.
- Balance and Entries endpoints reflect the transfer on both wallets.

Rules for the concurrency tests:

- Release all goroutines from a shared barrier; do not rely on `go` statement
  order.
- Run with `-race` and with `-count` above 1.
- Fresh Accounts per test. Never assert on global table counts.
- A test that needs a second session holding a lock uses its own connection,
  not the pool under test.

### 4.7 Implementation steps as outcomes

Each stage ends with evidence you can show. Do not start a stage before the
previous one's evidence exists.

| Stage | Outcome | Exit evidence |
|---|---|---|
| 0 | Entry gate complete. ADR critiqued. Predictions for F1 to F4 written down. | ADR file, glossary entry, a test command that cannot pass with PostgreSQL absent, a passing `-race` run. |
| 1 | The unsafe protocol is reproduced. | F1 test output showing the negative balance. |
| 2 | Lock, then check, then post exists as one deep operation, locking in request order. | F1 now yields exactly one success. F2 and F3 outcomes recorded. |
| 3 | The deadlock is reproduced. | F4 output with `40P01` and a `pg_locks` capture. |
| 4 | Canonical lock order on every path. | F5 across repeated runs with zero deadlocks and conserved totals. |
| 5 | Classification and bounded, jittered, cancelable retry around the whole transaction. | Unit table green. F8, F9, F10 green. |
| 6 | Waiting is bounded and outcome-unknown is handled. | F7, F11, F12 green. |
| 7 | HTTP endpoint and error contract. | Handler tests for every contract row. `scripts/smoke-wallet.sh` extended. |
| 8 | Break-it session. | Evidence table below filled in. |
| 9 | Compare with the course, then retro. | Retro written. Roadmap and risk register updated. |

Outcome checklist:

- [ ] Design and rejected alternatives written in the ADR.
- [ ] Domain term recorded in the glossary.
- [ ] Required-integration and race targets exist and are documented in
      `docs/dev-bootstrap.md`.
- [ ] A locking Account read exists with a defined order.
- [ ] One operation owns lock, validate, balance check, post.
- [ ] The Service depends on one small interface for it.
- [ ] Checked arithmetic.
- [ ] SQLSTATE classification with a narrow retryable set.
- [ ] Retry around the entire attempt, one Ledger Transaction ID throughout.
- [ ] A deadline exists for every transfer, whatever the caller sent.
- [ ] Outcome-unknown has its own error and its own test.
- [ ] New `apperr` classes and HTTP mappings, with tests in `httpx`.
- [ ] Attempt logging with request ID and Ledger Transaction ID.
- [ ] Concurrency suite green under `-race` with repetition.
- [ ] Evidence table filled in.

Evidence table filled in during Stage 8 (`go test ./internal/wallet -run BreakIt -v`):

| Run | Workers | Operations | Succeeded | Insufficient funds | Retried | `40P01` seen | Unknown | Total before | Total after | Any negative balance |
|---|---|---|---|---|---|---|---|---|---|---|
| Overspend | 40 | 40 | 20 | 20 | 0 | 0 | 0 | 20 | 20 | false |
| Opposite storm | 40 | 40 | 40 | 0 | 0 | 0 | 0 | 1000 | 1000 | false |
| Ring | 30 | 30 | 30 | 0 | 0 | 0 | 0 | 900 | 900 | false |
| Hot Account | 20 | 20 | 20 | 0 | 0 | 0 | 0 | 100 | 100 | false |
| Deposits vs transfers | 40 | 40 (20 pay + 20 dep) | 20 pay + 20 dep | 0 | 0 | 0 | 0 | 50 | 150 | false |

### 4.8 Review checklist for the PR

Blocker:

- Balance read outside the locking transaction, or in the same statement as
  the lock.
- Any path that locks in a different order.
- Retry on an error that is not a proven abort.
- Re-execution after outcome-unknown under a new Ledger Transaction ID.
- A wait that ignores the context, including the backoff sleep.
- A transfer that can wait without bound.
- Any persisted row after a rejected transfer.
- Tests that pass with PostgreSQL absent.
- An exported path that can debit an owned Account without the lock.

Major:

- The retry loop swallows the root cause.
- The same rule checked in both Service and Store with different results.
- Classification by error message text or by a broad SQLSTATE class.
- No log or counter for attempts.
- A concurrency test that runs once, or depends on sleeps for ordering.
- Lock mode chosen without a recorded reason.
- Isolation level changed without a test that shows why.

Minor:

- Glossary drift in names.
- Transport concepts (status codes, header names) inside the Store.
- Interface wider than the Service needs.
- Tests asserting SQL text instead of outcomes.

Nit:

- Magic numbers for attempts and delays without named constants or config.

### 4.9 Stretch goals

- Compare explicit row locks with `SERIALIZABLE` and no explicit locks, under
  the same workload. Record abort rate and throughput.
- Hot-Account benchmark at increasing Entry counts, to measure finding 8.
- Property test: random transfer sequences among a few Accounts, checking
  conservation and no negative balance after each run.
- Can no-overdraft be a PostgreSQL-enforced invariant in the spirit of
  ADR-0001? Sketch a deferred trigger that does it. Then find the race in the
  sketch, and what it would have to lock, and in what order.
- Use `testing/synctest` for the retry loop so no test sleeps for real.
- Turn on `log_lock_waits` locally and read what the server logs in F12.

### 4.10 Teach-back questions

1. Why does a balanced Ledger Transaction not prevent double-spend?
2. Why does the naive transfer in this schema not deadlock, when the course's
   does?
3. What exactly does a row lock on `accounts` protect, given that transfers
   never modify that row?
4. Why must the balance be read in a later statement than the lock?
5. What happens to this design at REPEATABLE READ, and why is no error raised?
6. Which lock mode did you choose, and what would the other have cost?
7. Why does canonical ordering prevent this deadlock class, and which deadlock
   classes does it not prevent?
8. Why must a retry re-run the whole transaction rather than the failed
   statement?
9. Which errors prove an abort? Why is a commit failure different?
10. How does one Ledger Transaction ID across attempts make an unknown outcome
    resolvable?
11. Why does an in-process mutex fail with two replicas?
12. What bounds a transfer's total time, and what happens to the connection
    when the bound is hit?
13. Does Deposit need the lock? Under what future change would the answer
    flip?
14. How will holds in Episode 12 change which balance is protected?
15. What evidence shows no money was created or destroyed?

## 5. Decisions to confirm before Stage 1

| # | Decision | Recommendation | Label |
|---|---|---|---|
| 1 | Domain term for this operation (finding 7) | Decide in the glossary first. Keep `/transfers` as a route name either way. | Must decide |
| 2 | Lock mode | `FOR NO KEY UPDATE`, unless you find a reason deposits must wait | Should |
| 3 | Isolation level | Stay at READ COMMITTED with explicit locks | Must |
| 4 | Lock order | Account ID order, decided in one place | Must |
| 5 | Deposit and the lock protocol | Deposit stays lock-free. Write the rule: any operation that reduces an owned Account's balance takes the lock. | Should |
| 6 | Same-Account transfer | Reject (Phase 1 decision 4) | Should |
| 7 | Retryable set | `40P01` and `40001` only (Phase 1 decision 6) | Must |
| 8 | Source of the deadline | A per-operation deadline that applies even when the caller sends none, plus a database lock wait bound | Must |
| 9 | Insufficient funds contract | New stable reason code. Stop using 412. 409 versus 422 is your call. | Must for the code, should for the status |
| 10 | Where retry and classification live | Classification beside `InTx` in `internal/platform/postgres`. Backoff as a pure function. Wallet composes them. | Should |
| 11 | Race detector on this machine | Either install a C toolchain and enable cgo, or run race tests in a Linux container | Must pick one |
| 12 | Metrics | Structured logs only for now. No Prometheus until Episode 14. | Should |

## 6. Deliverables

- ADR: safe Account transfer (Phase 1 suggested
  `docs/adr/0003-safe-account-transfer.md`; use the next free number if
  Milestone 0 ADRs take 0003 and 0004).
- Glossary entry for the operation, and for "insufficient funds" if you name
  it as a domain concept.
- Code and tests per section 4.7.
- The filled-in evidence table.
- Updated `docs/dev-bootstrap.md` for the new test targets.
- Retro: what you learned, what surprised you, what you would change.

## 7. What Episode 6 leaves open for Episode 7

- A client that times out and retries the HTTP request creates a second
  transfer. One Ledger Transaction ID per logical operation only covers
  retries inside one request.
- Outcome-unknown has no client-driven resolution yet. Episode 7 gives the
  client a key to retry with.
- The "unavailable, safe to retry" error is only truly safe once Episode 7
  lands. Say so in the ADR.

## 8. Next action

Write the ADR answering the fourteen design questions in 4.3, with at least
three rejected alternatives, and write down your predictions for F1 to F4.
Start with question 4: in which statement is the balance read, relative to the
lock, and why.
