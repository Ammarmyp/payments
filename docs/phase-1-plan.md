# Payments Platform Phase 1 Plan

## Assumptions and verification

Assumptions:

- The repository remains a monorepo with one Go module initially.
- Each stateful service owns a separate PostgreSQL database.
- Wallet remains the sole ledger authority.
- Delivery correctness takes priority over independently deployable complexity.
- USD and ETB currently use two decimal minor units; authoritative ISO currency
  metadata will be introduced before FX.

Verification:

- `go test ./...` passed, but database tests likely skipped because
  `TEST_DATABASE_URL` was not exported to that command.
- `go vet ./...` passed.
- Full bootstrap was blocked because Docker Desktop was not running.

## A. Codebase audit

### Solid

| Priority | Finding |
|---|---|
| Must preserve | PostgreSQL enforces non-empty, per-currency balanced Ledger Transactions and append-only `transactions` and `entries`. This is the right last line of defense. |
| Must preserve | Balances are derived, not writable state. |
| Must preserve | Currency-account matching is enforced by a composite foreign key. |
| Must preserve | Account ownership/kind and uniqueness are database constraints, not only Go checks. |
| Should preserve | Handler → Service → Store → sqlc → PostgreSQL layering is clear and consistent. |
| Should preserve | HTTP DTOs do not expose internal Account or Settlement data. |
| Should preserve | Configuration is collected at startup; request IDs, structured logs, recovery, readiness, and graceful shutdown already exist. |
| Should preserve | Tests favor externally visible behavior and real PostgreSQL rather than mocking sqlc. |
| Nice to have | Keyset pagination, strict JSON decoding, bounded request bodies, UTC responses, and context propagation are already good defaults. |

### Weaknesses and pre-Episode-6 work

| Priority | Finding and required action |
|---|---|
| **Must do** | The database does not prevent adding new Entries to an already committed Ledger Transaction. Append-only rows are not the same as immutable transaction composition. Decide and enforce transaction finalization before claiming full ledger immutability. |
| **Must do** | Economically significant Account fields remain mutable: `currency`, `normal_balance`, `kind`, and `owner_id`. Changing `normal_balance` rewrites historical balance meaning. Make these immutable after creation; model future closure separately. |
| **Must do** | `PostLedgerTransaction` has no account locking or sufficient-funds decision. This is expected before Episode 6, but it means the primitive must not become a general money-out API. Episode 6 needs one deep atomic operation that locks, checks, and posts. |
| **Must do** | Integration tests can silently skip under plain `go test ./...`. Add separate unit and required-integration targets so CI cannot report green without exercising PostgreSQL. |
| **Must do** | Balance validation accumulates `int64` totals without overflow checking. PostgreSQL may still reject an invalid post, but Go classification becomes unreliable. Add checked arithmetic or bound every Entry and transaction total. |
| **Should do** | PostgreSQL error mapping treats most `23514` failures as “unbalanced.” Map by named constraint or explicit database error detail instead of broad SQLSTATE/message matching. |
| **Should do** | Consolidate database configuration. `postgres.ConfigFromEnv` supports many settings, while `cmd/wallet` only loads max connections through a second path. |
| **Should do** | Replace `os.Exit` in the HTTP goroutine with an error channel so server failure still runs orderly cleanup. |
| **Should do** | Rollback currently uses the possibly canceled request context. Use a short cleanup context for rollback paths. |
| **Should do** | `Service` directly depends on concrete `*Store`. During Episode 6, introduce a consumer-owned interface around a deep operation—not interfaces around every CRUD method. |
| **Should do** | Error semantics are inconsistent: `ValidationError` becomes HTTP 422 while `apperr.InvalidArgument` becomes 400. Choose one contract before adding gRPC. |
| **Should do** | Panic recovery may try to write JSON after a handler has partially committed a response. Track committed state and only log when recovery can no longer safely replace the response. |
| **Should do** | The row-level deferred balance trigger rescans a transaction once per inserted Entry. This is acceptable for two-line movements, but potentially quadratic for large postings. Benchmark before FX/reconciliation workloads. |
| **Should do** | `000002_wallets.down.sql` deletes seeded Settlement Accounts and therefore fails once Entries reference them. Treat applied ledger migrations as immutable and avoid destructive down-migrations on populated environments. |
| **Nice to have** | Move externally exposed UUID creation to UUIDv7 for index locality. Keep Entry IDs as `bigint`. |
| **Nice to have** | Add HTTP idle/write timeouts and explicit maximum header size before exposing the service publicly. |

Do not refactor package layout before Episode 6. The current bounded-context
package is small and coherent.

## B. Target architecture

### Service ownership

| Service | Owns | Must never do |
|---|---|---|
| API Gateway | Public HTTP, auth enforcement, ownership checks, limits, CORS, request translation | Store business data or write service databases |
| Auth | Identities, credentials, sessions, refresh-token families, signing metadata | Own balances or authorize by querying Wallet tables |
| Wallet | Accounts, Entries, Ledger Transactions, holds, available-balance rules | Store users, orchestrate transfers, send email |
| Transfer | Transfer aggregate, saga state, idempotency, orchestration outbox | Insert Wallet Entries directly |
| Risk | Rules, screening decisions, manual-review cases | Mutate ledger state |
| Notification | Templates and delivery attempts | Treat notifications as authoritative business state |
| Webhook | Endpoints, signing secrets, delivery attempts, SSRF policy | Synchronously block committed money movement |
| Reconciliation/Reporting | Reconciliation runs, discrepancies, read projections, statements | Repair ledger history by update/delete |

### Communication rules

- **HTTP:** client → Gateway only.
- **gRPC:** Gateway → Auth/Wallet/Transfer; Transfer → Wallet/Risk.
- **NATS JetStream:** committed facts to Notification, Webhook, Reporting, and
  projections.
- Commands requiring an immediate authoritative answer are synchronous. Facts
  consumed independently are asynchronous.
- Wallet events are emitted through a transactional outbox; never PostgreSQL
  commit plus direct NATS publish.

```mermaid
flowchart LR
    Client -->|HTTPS| Gateway
    Gateway -->|gRPC| Auth
    Gateway -->|gRPC| Wallet
    Gateway -->|gRPC| Transfer

    Transfer -->|reserve / commit / release| Wallet
    Transfer -->|screen| Risk

    Auth --> AuthDB[(Auth DB)]
    Wallet --> WalletDB[(Wallet DB)]
    Transfer --> TransferDB[(Transfer DB)]
    Risk --> RiskDB[(Risk DB)]

    WalletDB --> WalletRelay[Outbox relay]
    TransferDB --> TransferRelay[Outbox relay]
    WalletRelay --> NATS[(NATS JetStream)]
    TransferRelay --> NATS

    NATS --> Notification
    NATS --> Webhook
    NATS --> Reporting

    Notification --> NotificationDB[(Notification DB)]
    Webhook --> WebhookDB[(Webhook DB)]
    Reporting --> ReportingDB[(Reporting DB)]
```

### Transfer consistency

```mermaid
sequenceDiagram
    participant C as Client
    participant G as Gateway
    participant T as Transfer
    participant R as Risk
    participant W as Wallet
    participant N as NATS

    C->>G: POST transfer + idempotency key
    G->>T: CreateTransfer
    T->>T: Claim key and create pending saga
    T->>R: Screen transfer

    alt Rejected or manual review
        R-->>T: Reject / review
        T->>T: Persist terminal/review state + outbox
        T-->>G: Rejected / pending review
    else Approved
        R-->>T: Approve
        T->>W: Reserve source funds
        alt Insufficient funds
            W-->>T: Rejected
            T->>T: Persist failed + outbox
            T-->>G: Insufficient funds
        else Hold created
            W-->>T: Hold ID
            T->>W: Commit hold to destination
            alt Commit succeeds
                W-->>T: Ledger transaction ID
                T->>T: Persist completed + outbox
                T-->>G: Completed
                T-->>N: TransferCompleted via relay
            else Timeout or definite failure
                T->>W: Query operation state
                alt Not committed
                    T->>W: Release hold
                    T->>T: Persist failed/compensated
                else Already committed
                    T->>T: Persist completed
                else Outcome unknown
                    T->>T: Persist reconciliation_required
                end
            end
        end
    end
```

### Consistency boundaries

- Wallet transaction: **strong consistency** in one PostgreSQL transaction.
- Idempotency claim + Transfer state + Transfer outbox: **strong consistency**
  in the Transfer database.
- Transfer across services: **orchestrated saga with compensation**.
- Notifications, webhooks, and reporting: **eventual consistency with
  at-least-once delivery**.
- No cross-database transactions and no shared tables.

### Repository strategy

Keep one Go module until independent release cadence becomes painful:

```text
cmd/{gateway,auth,wallet,transfer,...}
internal/
  platform/       # transport-neutral plumbing only
  auth/
  wallet/
  transfer/
  risk/
api/proto/
db/<service>/{migrations,queries}
deploy/
docs/adr/
```

Shared code may include logging, tracing, configuration parsing, PostgreSQL
connection setup, middleware, retry primitives, generated protobuf types, and
test harnesses.

Do not share domain models, service repositories, business validation, database
rows, or “common” money-transfer logic. Duplication is cheaper than coupling
bounded contexts.

## C. Dependency-ordered roadmap

### Milestone 0 — Freeze the foundation

Work:

1. Ledger transaction finalization.
2. Account economic-field immutability.
3. Required PostgreSQL test target.
4. Error-contract and checked-arithmetic decisions.

Definition of done:

- Direct SQL cannot mutate historical meaning or extend a finalized transaction.
- CI fails if PostgreSQL integration tests do not run.
- Existing API tests remain green.

### Milestone 1 — Correct money movement

Order: **6 → 7**, with testing and metrics introduced immediately.

- Episode 6: atomic transfers, deterministic locks, bounded retries.
- Episode 7: durable idempotency; Redis only as an optimization.
- Parallel: retry metrics and concurrency test harness.

Definition of done:

- Concurrent withdrawals cannot overdraw an Account.
- Opposite transfers complete without unresolved deadlocks.
- Repeating one idempotency key produces one economic movement.
- Sum of balances across the tested closed system is conserved.

### Milestone 2 — Identity and edge

Order: **8 → 9 → 10**.

- Auth establishes identity and token semantics.
- gRPC establishes internal contracts.
- Gateway can then enforce ownership rather than trusting `owner_id`.

Definition of done:

- A client cannot select another Owner in a request body.
- Refresh-token reuse revokes the token family.
- Deadlines, request IDs, trace context, and typed errors cross HTTP→gRPC.
- Unauthorized resource probing has the intended 404/403 behavior.

### Milestone 3 — Observable asynchronous consistency

Recommended order: **observability foundations from 14 → 11 → 12 → 13**.

This changes the course order: instrument asynchronous hops before debugging
sagas.

- Transactional outbox and JetStream.
- Transfer saga and Wallet holds.
- Notification retries and DLQ.
- Complete traces, metrics, and dashboards.

Definition of done:

- A crash after database commit but before publish loses no event.
- Duplicate events create no duplicate side effect.
- A stuck saga is queryable, measurable, and recoverable.
- One trace links gateway, gRPC, outbox, NATS, and consumer work.

### Milestone 4 — External and financial product features

Order: **17 → 18 → 19 → 20**.

- Webhooks reuse the outbox/delivery machinery.
- FX extends the already-decided Money model.
- Risk becomes a saga decision point.
- Reconciliation validates the resulting ecosystem.

Reporting projections can develop beside webhook delivery after event contracts
stabilize.

Definition of done:

- Webhook retries preserve payload/signature identity and block SSRF.
- Every FX posting states rate, source, rounding rule, and residual treatment.
- Risk decisions are auditable and replay-safe.
- Reconciliation detects injected missing, extra, and mismatched records.

### Milestone 5 — Release hardening and performance

Continuous parts of **15/16/21** start earlier; concentrated order:
**15 → 16 → 21 → 22**.

Definition of done:

- Unit, integration, contract, end-to-end, race, and load suites have separate
  gates.
- Distroless images run as non-root with readiness/liveness.
- Secret scanning, least-privilege roles, audit logging, and attack scenarios
  pass.
- Load-test claims include workload, latency percentiles, errors, saturation,
  and profiles.

### Milestone 6 — Orchestration and resilience

Order: **23 → 24**.

Definition of done:

- Helm deployment supports autoscaling without violating database connection
  budgets.
- Forced process death, NATS outage, network delay, duplicate delivery, and
  PostgreSQL failover lose or create no money.
- Every injected fault has an alert and recovery runbook.

## D. Cross-cutting decisions

| Concern | Decision | Introduce |
|---|---|---|
| Errors | Domain errors remain transport-neutral; stable reason codes plus safe message and optional fields. HTTP/gRPC maintain explicit mappings. | Before Episode 6 cleanup; finalized in Episode 9 |
| Context | `context.Context` first; no request-scoped `Background`; deadlines propagate. Request ID and W3C trace context are separate. | Already begun; enforce in Episodes 6 and 9 |
| Config | Immutable per-binary config built once at startup; shared typed parser; collect all errors; secrets via environment/secret mounts. | Consolidate before Episode 8 |
| Logging | Structured `slog`; service/version/env/request_id/trace_id/operation IDs; never credentials, tokens, full payloads, or sensitive PII. | Already begun; enrich continuously |
| Money | `int64` minor units plus validated currency metadata. Checked arithmetic. FX rates use exact decimal/rational representation and explicit rounding. | Minor-unit rules before Episode 6; rate model in Episode 18 |
| IDs | UUIDv7 for new externally visible aggregate IDs; existing opaque Owner IDs accepted unchanged; Entry sequence remains `bigint`. | Before schema proliferation |
| Migrations | Applied migrations immutable; expand/migrate/contract; backward-compatible with old and new binaries; one service owns each migration directory. | Immediately |
| API versioning | `/v1` for public HTTP; protobuf packages versioned `...v1`; additive changes within a version. | Existing HTTP; formalize in Episode 9 |
| Pagination | Opaque, versioned keyset cursors containing sort key and tie-breaker; reject tampering or malformed versions. | Improve current cursor when API stabilizes |
| Time | Store `timestamptz`, emit UTC RFC3339, use database time for persisted ordering, and monotonic durations for timeouts. Never use wall clocks for correctness. | Immediately |
| Tests | Unit for pure policy; PostgreSQL integration for transactions; protobuf contract tests; end-to-end for journeys; race/load/chaos as separate evidence. | Begin required integration gate before Episode 6 |

### ADR backlog

Each ADR should contain context, alternatives, decision, and consequences:

1. Finalized immutable Ledger Transactions.
2. Immutable Account economic identity.
3. Lock-owned atomic Wallet operations.
4. PostgreSQL-first idempotency with optional Redis fast path.
5. Database-per-service and no cross-database writes.
6. Orchestrated Transfer saga with Wallet-owned holds.
7. Transactional outbox and at-least-once consumers.
8. Minor-unit Money and exact FX rounding.
9. UUIDv7 aggregate identifiers.
10. Transport-neutral error taxonomy.
11. Backward-compatible migration policy.
12. Public HTTP, internal gRPC, asynchronous facts.

## E. Risk register

| Risk | First material point | Detection |
|---|---|---|
| Lost-update/double-spend | Episode 6 (mitigated: Payment lock protocol + BreakIt suite) | Concurrent Payment tests; negative owned-balance assertion; evidence table in episode-06 |
| Deadlock/retry storm | Episode 6 (mitigated for Account-ID order; retries remain for residual) | SQLSTATE `40P01` zero under canonical order; attempt logs; lock_timeout → unavailable |
| Duplicate request | Episode 7 | Idempotency conflict/replay metrics; duplicate economic-effect test |
| Ambiguous commit outcome | Episodes 6–7 (Episode 6 reports `outcome_unknown`; Episode 7 resolves via key) | `apperr.OutcomeUnknown`; same Ledger Transaction ID; status lookup still owed |
| Dual-write event loss | Episode 11 | Outbox age/backlog; kill process between commit and publish |
| Poison/duplicate messages | Episodes 11–13 | Redelivery count, DLQ depth, idempotent consumer tests |
| Stuck or invalid saga state | Episode 12 | State-age alert, transition audit, repair command |
| Signing/token/key leakage | Episodes 8/17/21 | Secret scanning, audit logs, rotation drill |
| SSRF via webhooks | Episode 17 | DNS/IP policy tests, redirect tests, blocked-attempt metric |
| Hot Account/lock contention | Episodes 6/22 (Episode 6: bounded by lock_timeout + deadline; Finding 8 balance-sum cost deferred) | F12 pile-up test; attempt logs with SQLSTATE 55P03; measure Entry-history cost in Episode 22 |
| Pool exhaustion | Episodes 9/22/23 | Acquire-duration and acquired/idle/max metrics; F7/F12 assert pool returns connections |
| Reconciliation drift | Episode 20 | Scheduled invariant checks and discrepancy alerts |

## F. Episode 6 brief — Moving money safely

### 1. Problem and invariant

A transfer must debit one owned Account and credit another exactly once,
atomically, without allowing concurrent requests to spend the same starting
balance.

Invariant at risk:

> For every committed transfer, total value per Currency is conserved, and no
> protected Account’s available balance becomes negative.

Balanced Entries alone do not prevent double-spend. Two transactions can both
read the same balance before either commits.

### 2. Concepts to study first

Read or search these primary topics:

- PostgreSQL documentation: **Explicit Locking**, especially row-level locks
  and deadlocks.
- PostgreSQL documentation: **Transaction Isolation** and serialization
  failures.
- PostgreSQL documentation: `SELECT ... FOR UPDATE`.
- PostgreSQL error codes: `40P01`, `40001`, `23505`, and `57014`.
- pgx v5 transaction and `pgconn.PgError` documentation.
- Go `context` cancellation/deadline documentation.
- AWS Architecture Blog: **Exponential Backoff and Jitter**.
- PostgreSQL `pg_locks`, `pg_stat_activity`, `log_lock_waits`, and
  `deadlock_timeout`.

Do not start by reading generic distributed-transactions material; Episode 6 is
one database transaction.

### 3. Design questions to answer before coding

1. What exact Account balance is protected: ledger balance or available balance?
2. Which layer owns the atomic “lock, verify, post” operation, and why?
3. What rows are locked, and what canonical ordering is used?
4. Is transfer-to-self rejected or treated as a no-op?
5. What proves both Accounts have the same Currency?
6. Which database errors are retryable, and which are definitely not?
7. How do you distinguish a definitely aborted transaction from an ambiguous
   commit?
8. What maximum attempts, delay cap, jitter strategy, and context behavior will
   you use?

Also state at least two rejected designs—for example application mutexes,
balance-read-then-post, serializable-only, advisory locks, or stored balance
counters.

### 4. Constraints and acceptance criteria

**Must do**

- One PostgreSQL transaction locks both Accounts in deterministic ID order.
- Existence, kind, Currency, balance, and posting decisions happen after locks
  are held.
- Insufficient funds commits no Transaction or Entries.
- Same-Currency debits equal credits.
- Retry the whole transaction only after a definitely aborted retryable error.
- Retry count and elapsed time are bounded by policy and caller context.
- Backoff includes jitter and is context-cancelable.
- Internal retries reuse one logical operation/transaction ID.
- Unknown commit outcome is not blindly retried.
- Existing deposits and ledger invariants remain correct.

**Should do**

- Transfer is a deep Store operation; Service does not compose “get balance then
  post.”
- SQLSTATE classification and delay generation are independently testable.
- Logs and metrics expose attempts and terminal outcome without logging
  sensitive payloads.

**Nice to have**

- Lock-wait timeout separate from request deadline.
- Benchmark a hot Account.

Episode 6 does not provide HTTP-request idempotency. That is Episode 7.

### 5. Failure scenarios to reproduce

1. **Double-spend:** balance 100; two concurrent transfers of 80. Exactly one
   succeeds.
2. **Opposite lock order:** A→B and B→A, with each session paused after its
   first lock. Prove the naïve implementation yields `40P01`.
3. **Fixed lock order:** repeat opposite transfers hundreds or thousands of
   times. No unresolved deadlock; totals remain conserved.
4. **Injected failure after debit Entry:** the entire transaction rolls back.
5. **Context cancellation while waiting for a lock:** operation returns
   promptly and persists nothing.
6. **Forced retryable abort:** the first attempt receives `40P01`/`40001`, and a
   later attempt succeeds exactly once.
7. **Retry exhaustion:** deterministic terminal error and retry metric.
8. **Non-retryable FK/check error:** zero retries.
9. **Ambiguous commit simulation:** operation reports
   unknown/reconciliation-required rather than issuing another movement.

### 6. Test cases

Unit:

- Zero, negative, and excessive amount.
- Nil or same source and destination.
- Currency mismatch.
- Checked arithmetic overflow.
- Retryable SQLSTATE classification.
- Attempt limit.
- Jitter bounds.
- Cancellation during backoff.
- Wrapped error preservation.

Integration:

- Successful transfer and exact final balances.
- Exact-balance transfer.
- Insufficient funds with no rows persisted.
- Missing/System Account behavior.
- Currency mismatch.
- Atomic rollback after mid-operation failure.
- Two concurrent overspending attempts.
- Opposite-direction transfers.
- Many transfers sharing one hot Account.
- Context cancellation during row-lock wait.
- One logical ID across retry attempts.
- Conservation query across all involved Accounts.

Concurrency/race:

- `go test -race ./...`.
- Repeated goroutine workload using unique fixture Accounts.
- Run concurrency tests with count/repetition, not one lucky execution.
- Record pre/post total per Currency and successful/failed operation counts.

### 7. Implementation outcomes checklist

- [ ] Write the Episode 6 design and rejected alternatives.
- [ ] Add an ADR for deterministic Account locking and atomic transfer.
- [ ] Define transfer semantics and errors at the Service boundary.
- [ ] Add SQL that locks Accounts in canonical order.
- [ ] Add one Store operation owning lock → validate → balance check → post.
- [ ] Add checked arithmetic.
- [ ] Add narrow SQLSTATE classification.
- [ ] Add bounded, cancelable jittered retry around the entire transaction
      attempt.
- [ ] Instrument attempts, lock/retry outcomes, and duration.
- [ ] Add deterministic concurrency integration tests.
- [ ] Run required PostgreSQL tests repeatedly and with the race detector.
- [ ] Demonstrate conservation and no-overdraft evidence.

### 8. PR review checklist

Blockers:

- Balance read outside the locking transaction.
- Different lock orders on different code paths.
- Retrying ambiguous or non-retryable errors.
- Sleeping without observing context.
- Partial posting or possible negative protected balance.
- Tests that can pass without PostgreSQL.

Major:

- Retry loop hides the root cause.
- Business rules are duplicated between Service and Store.
- Broad PostgreSQL-code mapping.
- No metrics for retries or lock waits.
- Concurrency test is nondeterministic or only runs once.

Minor:

- Domain naming drift.
- Transport concerns in the Store.
- Unbounded descriptions or weak error messages.
- Tests asserting SQL implementation rather than outcomes.

### 9. Stretch goals

- Compare deterministic row locks with `SERIALIZABLE`.
- Add lock-wait and retry histograms.
- Run a hot-Account benchmark.
- Inspect `pg_locks` during the forced deadlock.
- Property-test conservation across generated transfer sequences.

### 10. Teach-back questions

1. Why does balanced double-entry bookkeeping not prevent double-spend?
2. What does `FOR UPDATE` protect, and what does it not protect?
3. Why must every writer follow the same locking protocol?
4. Why does deterministic lock ordering prevent this deadlock class?
5. Why must a retry rerun the entire transaction?
6. Which failures prove PostgreSQL aborted the transaction?
7. Why is commit ambiguity different from a deadlock?
8. Why does an application mutex fail with multiple replicas?
9. How would holds change ledger balance versus available balance?
10. What test evidence proves “money was not created or destroyed”?

## Decisions to confirm

1. Enforce transaction finalization and Account-field immutability before
   Episode 6.
2. Use UUIDv7 for new aggregate identifiers.
3. Treat protected Wallet Accounts as unable to go below zero.
4. Reject same-Account transfers.
5. Use deterministic row locking, not application or advisory locks.
6. Retry only definitely aborted `40P01`/`40001` attempts.
7. Make PostgreSQL integration tests mandatory in a distinct CI target.
8. Move observability foundations ahead of the outbox/saga milestones.
9. Keep one Go module until deployment independence creates a demonstrated
   need.

## Next action

Write `docs/adr/0003-safe-account-transfer.md` with the proposed transaction
boundary, lock order, retry policy, insufficient-funds semantics, and at least
two rejected alternatives. Do not implement Episode 6 yet.
