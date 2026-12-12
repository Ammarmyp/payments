# Episode 7 Plan: Idempotency Keys

Status: planning only. Nothing in this document is implemented yet. Episode 7
starts after Episode 6 (`docs/episode-06-moving-money-safely.md`) is reviewed
and its retro is written.

Course scope for this episode: claiming keys in PostgreSQL, Redis as a fast
path, tests. This plan follows the Episode Brief format and operating rules in
`docs/prompt.md`: no implementation code, recommendations labeled must /
should / nice to have.

## Verification status of the claims in this plan

| Claim type | How it was established |
|---|---|
| What the code and Compose file contain today | Read from the repository at commit `39694c7`. |
| Behavior of `INSERT ... ON CONFLICT`, unique-index waits, aborted transactions | **Predicted from PostgreSQL documentation, not run.** Docker was not running when this was written. |
| Redis behavior (expiry, eviction, persistence) | **Predicted from Redis documentation, not run.** |
| What Episode 6 will have produced | Assumed from its plan. Re-check section 3 against what you actually built. |

## Scope

In scope:

- Client-supplied idempotency keys for the money-moving Wallet operations:
  deposit, and the transfer operation from Episode 6.
- A durable key record in the Wallet database, committed together with the
  ledger effect.
- Detection of a key reused with different parameters.
- Behavior under concurrent duplicates.
- Retention of key records.
- Redis as an optional fast path that can be absent or wrong without affecting
  correctness.
- Tests for all of the above, including Redis failure drills.

Out of scope:

| Topic | Where it belongs |
|---|---|
| Scoping keys by authenticated caller | Episodes 8 and 10. Episode 7 picks a scope that can be extended. |
| Idempotent gRPC commands | Episode 9. Episode 7 keeps the mechanism transport-neutral so it can be reused. |
| Idempotent event consumers, the outbox | Episode 11 |
| Idempotency of the Transfer saga | Episode 12 |
| Leader election for the purge job | Episode 20 |
| Prometheus metrics | Episode 14 |

## 1. Where this lands in the current code

| Location | Today | Pressure from Episode 7 |
|---|---|---|
| `internal/wallet/service.go` `Deposit` | Generates a new Ledger Transaction ID with `uuid.New()` on every call. | Nothing ties two calls together. A retried request is a new deposit. |
| `internal/wallet/handler_api_test.go` `TestDepositRepeatedCreatesDistinctTransactions` | Asserts two identical deposit requests create two Ledger Transactions. | This is the "before" evidence. It stays true for requests that do not share a key and must be restated in those terms. |
| `internal/wallet/handler.go` | Reads only the path and JSON body. No header handling. | The key arrives in a header. Validation and "required or optional" live at the edge. |
| `internal/platform/httpx/error.go` `writeError` | Puts the current request ID inside every error body. | A byte-for-byte replay of a stored error body would carry the first request's ID (finding 4). |
| `internal/platform/apperr/apperr.go` | Class codes only, extended in Episode 6. | Needs stable reasons for: key missing, key malformed, key reused with different parameters, and possibly "still in progress". |
| `internal/platform/postgres/tx.go` `InTx` plus the Episode 6 retry wrapper | One transaction per attempt, whole attempt retried on a proven abort. | The key claim must sit inside that same transaction and survive being retried (finding 3). |
| `db/wallet/migrations` | `transactions` and `entries` are append-only by trigger. | Where the key record lives decides whether it can ever be purged (finding 6). |
| `docker-compose.yml` | Redis 8 with a password and `--appendonly yes`. No volume. | Redis exists but nothing uses it. Its data does not survive container removal; PostgreSQL's does. |
| `go.mod` | pgx and uuid only. | A Redis client is the first new runtime dependency. |
| `cmd/wallet/config.go`, `.env.example` | No Redis address. `REDIS_PASSWORD` is used by Compose only. | New configuration, read through `config.Env` like everything else. |
| `internal/wallet/health.go` | `/readyz` pings PostgreSQL. | Readiness must not start depending on Redis. |
| `cmd/wallet/main.go` | Shutdown order: stop HTTP, then close the pool. No background work. | A purge job is the first background goroutine. It must stop before the pool closes. |
| `Makefile`, tests | `TEST_DATABASE_URL` only. | Redis tests need their own variable and the same "must not silently skip" rule from Episode 6. |

## 2. Findings that shape the plan

### Finding 1: the claim must commit with the effect

This is the whole episode. An idempotency mechanism has two facts to record:
"this key was used" and "this money moved". If they commit separately there is
always a crash window between them:

| Order | Crash between the two commits leaves | A retry then |
|---|---|---|
| Record the key, then move money | Key present, no money moved | Is told "already done" for work that never happened, or waits forever on "in progress". |
| Move money, then record the key | Money moved, key absent | Moves the money again. |

Your Wallet operations are single PostgreSQL transactions, so you can avoid
the window entirely: write the key record in the same transaction as the
Entries. Either both exist or neither does. No "in progress" state, no lease,
no recovery job.

That option disappears once an operation includes a side effect outside the
database (Episode 12 and later). So you should also understand the two-phase
design, even if you do not build it here.

### Finding 2: four designs, one recommendation

| | A. Unique key column on `transactions` | B. Separate key table, written in the effect's transaction | C. Two-phase claim: in progress, then completed, in separate transactions | D. Redis only |
|---|---|---|---|---|
| Atomic with the ledger effect | Yes | Yes | No | No |
| Key can be stuck after a crash | No | No | Yes. Needs a lease and a safe resume rule. | Yes, until TTL |
| Concurrent duplicate | Waits, then conflicts | Waits, then replays | Immediate "in progress" answer | Immediate |
| Can record a final rejection | No | Yes | Yes | Yes |
| Detects reuse with different parameters | Only with extra columns | Yes | Yes | Yes |
| Records can be purged | No. The table is append-only. | Yes | Yes | TTL |
| Handles side effects outside the database | No | No | Yes. That is what it is for. | No |
| Survives loss of Redis | Yes | Yes | Yes | No |

Recommendation: **B for Wallet (must be atomic with the effect).** Learn C well
enough to explain its crash windows, because the Transfer saga will need that
shape. D is rejected: it is neither durable nor atomic with the ledger. A is a
legitimate minimal design and a good rejected alternative for your ADR.

A fifth alternative worth rejecting explicitly: let the client supply the
Ledger Transaction ID and rely on the primary key. It needs no new table, but
it exposes ledger identifiers as a client concern and cannot detect a reused
ID with different parameters without more work.

How concurrent duplicates behave under design B (predicted):

```mermaid
sequenceDiagram
    participant R1 as Request 1, key K
    participant PG as PostgreSQL
    participant R2 as Request 2, key K
    R1->>PG: begin, insert key record K
    R2->>PG: begin, insert key record K
    Note over PG,R2: Request 2 waits on the uncommitted unique entry
    R1->>PG: lock Accounts, check balance, post Entries, attach result to K
    alt Request 1 commits
        R1->>PG: commit
        PG-->>R2: K exists, nothing inserted
        R2->>PG: read the record for K
        Note over R2: Same fingerprint, so replay the stored result
    else Request 1 rolls back
        R1->>PG: rollback
        PG-->>R2: insert succeeds
        Note over R2: Request 2 is now the executor
    end
```

### Finding 3: how you claim matters inside a transaction (predicted)

- A plain insert that hits the unique constraint raises `23505` and aborts the
  transaction. Every later statement fails with `25P02` until rollback. You
  cannot "catch the conflict and read the existing row" in that transaction.
- `INSERT ... ON CONFLICT DO NOTHING` does not abort. Under READ COMMITTED it
  waits for a concurrent uncommitted insert of the same key, then either
  inserts (the other rolled back) or inserts nothing (the other committed). A
  following statement can then read the committed row.
- The claim runs inside the Episode 6 retry wrapper. A deadlock retry rolls
  the claim back with everything else and re-claims on the next attempt. Check
  that this is true of your implementation rather than assuming it.
- The claim adds a lock to the Episode 6 protocol. Decide its position in the
  order (key first, then Accounts in canonical order) and convince yourself it
  cannot create a new cycle.

### Finding 4: store the outcome, not the HTTP response

Caching raw status and body is the well-known approach. It fits this codebase
badly:

- `httpx.writeError` embeds the request ID in the body. A replayed body would
  disagree with the `X-Request-ID` header of the request that received it.
- gRPC arrives in Episode 9. A stored HTTP body means nothing to a gRPC caller.
- The ledger is immutable. A successful result can always be rebuilt from the
  Ledger Transaction ID, and the rebuilt answer can never be out of date.

So the natural record here is semantic: which operation, which outcome, and a
reference to the Ledger Transaction. The handler renders it. This also puts
the mechanism at the Service boundary, where gRPC can reuse it.

### Finding 5: there is no caller identity to scope keys by

Until Episode 10, the Wallet API does not know who is calling. Keys still need
a scope, or two callers who pick the same key string collide: one gets the
other's result (a leak), or gets "reused with different parameters" (which
reveals the key exists).

The Account being acted on is available today and is a reasonable scope
component. Choose something that can be widened to include the caller later
without rewriting stored records.

### Finding 6: `transactions` cannot hold purgeable data

`forbid_ledger_changes` blocks UPDATE and DELETE on `transactions`. A key
stored there lives as long as the ledger, cannot be corrected, and cannot
represent a rejected request (no Ledger Transaction exists for one). That is
the concrete reason design A loses here.

### Finding 7: Redis can disagree with PostgreSQL in both directions

| Situation | Redis | PostgreSQL | Safe if |
|---|---|---|---|
| Redis restarted without its data, evicted a key, or the write after commit failed | Miss | Has the record | A miss always falls through to PostgreSQL. |
| Database reset, migrated down and up, or restored to an earlier point while Redis kept running | Has the record | Does not | Only if a Redis hit is not trusted blindly, or the namespace and TTL make this window negligible. |
| Redis slow or unreachable | No answer | Has the truth | Redis calls have a short timeout and errors fall through. |

The second row is the one people miss. In your setup it is easy to hit by hand:
migrate the wallet database down and up while Redis keeps running, then reuse
a key like `test-1`.

### Finding 8: Redis is not earning its place on performance here

The authoritative lookup is a primary-key read in a database you already hold
a connection to. Redis adds a network hop, a dependency, configuration, and
the failure modes above. In production at this scale I would not add it.

It is in the course, and "a cache that is allowed to be wrong" is a pattern you
will need again. So: build it, behind an interface, last, and measure whether
it helps. Label it in the ADR as a teaching scope decision. If the measurement
says it does not help, that is a finding worth writing down, not a failure.

## 3. Entry gate

| Priority | Item | Why |
|---|---|---|
| **Must** | Episode 6 reviewed and retro written | The claim lives inside its transaction and retry wrapper. |
| **Must** | Episode 6's stable reason codes exist in `apperr` and `httpx` | This episode adds three or four more. |
| **Must** | Episode 6's "outcome unknown" error exists | Episode 7 is what makes it recoverable by the client. |
| **Must** | The required-integration test target exists | Extended here to Redis. |
| **Must** | ADR written and critiqued | Phase 1 ADR backlog item 4: PostgreSQL-first idempotency with optional Redis fast path. |
| **Should** | Glossary entry for the key and its scope | Names leak into the schema. |

## 4. Episode Brief

### 4.1 Problem statement and the invariant at risk

A client sends a deposit or transfer. The response is lost: timeout, dropped
connection, a crash after commit. The client cannot tell "did not happen" from
"happened, answer lost", so it retries. Today the retry moves money again.

Invariant at risk:

> Every operation is safely retryable: for one key in one scope, at most one
> Ledger Transaction is ever committed, however many times the request is sent
> and however the attempts interleave or fail.

Secondary guarantees, weaker and separately stated:

- Stable answers: a retry gets the same result as the original.
- Misuse detection: a key reused for a different request is rejected, not
  silently replayed.

Be precise in the ADR about which of these is the invariant and which are
conveniences. The network gives you at-least-once delivery. Idempotency turns
that into exactly-once effect. It does not give exactly-once delivery.

### 4.2 Concepts to understand first

| Source | Look for |
|---|---|
| Stripe engineering blog, "Designing robust and predictable APIs with idempotency" | The three failure cases of a request, and who is responsible for retrying. |
| Brandur Leach, "Implementing Stripe-like Idempotency Keys in Postgres" | Recovery points. This is design C done properly. Note how much machinery it needs. |
| Amazon Builders' Library, "Making retries safe with idempotent APIs" | Why the same key with different parameters must be an error. Semantic equivalence of responses. |
| IETF HTTPAPI draft, "The Idempotency-Key HTTP Header Field" (check its current status) | Header syntax, and the recommended responses for missing key, reuse with a different payload, and a concurrent request. |
| Stripe API reference, idempotent requests | Key length limits, retention period, which results are saved, the replay indicator header. |
| PostgreSQL docs, `INSERT`, the `ON CONFLICT` clause | What DO NOTHING guarantees under READ COMMITTED, and what it returns. |
| PostgreSQL docs, unique indexes and Transaction Isolation | What an insert does when another transaction has inserted the same key and not yet committed. |
| PostgreSQL docs, error codes `23505` and `25P02`, and `SAVEPOINT` | Why a constraint violation poisons the transaction, and the cost of the savepoint alternative. |
| PostgreSQL docs, `SELECT ... FOR UPDATE SKIP LOCKED` | Batch deletion by several workers without blocking each other. |
| Redis docs: `SET` with `NX` and expiry options, key eviction policies, persistence | What can make a key disappear, and what cannot be made atomic with a PostgreSQL commit. |
| Martin Kleppmann, "How to do distributed locking" | Why a Redis lock is an efficiency tool and not a correctness tool. |
| Go docs: `context.WithoutCancel`, `context.WithTimeout`, `crypto/sha256`, `time.Ticker` | Work that must outlive a canceled request but stay bounded. Deterministic hashing. Background job lifecycle. |

### 4.3 Design questions to answer before coding

Core:

1. Which design from finding 2, and what is the crash window, if any? Walk
   through a crash after every statement of your transaction.
2. Where in the transaction is the key claimed: first or last? What does a
   concurrent duplicate do in each case, and how much work is wasted?
3. What is the lock order now that the key is part of it?
4. What bounds the time a duplicate spends waiting behind the original?

Semantics:

5. What is the scope of a key today, and how does it widen when callers are
   authenticated?
6. What goes into the fingerprint? Raw body bytes or parsed parameters? What
   happens to a retry that differs only in JSON whitespace or field order?
7. Which outcomes are final and recorded, and which are re-evaluated on retry?
   Decide separately for: success, insufficient funds, validation failure,
   Account not found, retries exhausted, outcome unknown, internal error.
8. Is the key required or optional on deposits and transfers? If optional,
   what do you tell a client that omits it and then times out?
9. What does a duplicate see while the original is still running: wait and
   replay, or an immediate "in progress" answer?
10. What exactly is replayed: a stored body, or a result rebuilt from the
    Ledger Transaction? Which fields are allowed to differ between the
    original and the replay?

Lifecycle:

11. How long is a key honored? What happens on a retry after that? Is a record
    that is past its retention but not yet purged still honored, and what does
    the unique constraint do with it?
12. Who purges, how often, in what batch size, and what happens with two
    replicas doing it at once?

Redis:

13. What is Redis allowed to decide? State it as a rule.
14. Is a Redis hit trusted without checking PostgreSQL? If yes, what is the
    worst outcome of a wrong hit, and what limits it?
15. When is Redis written, with which context, and what happens if that write
    fails or the request was already canceled?
16. What are the Redis timeout, the TTL, and the key namespace, and how does
    the TTL relate to the PostgreSQL retention?

Structure:

17. Which layer owns the mechanism so that gRPC can reuse it in Episode 9?
    Which interface does the Service own for the fast path, and what is the
    smallest set of operations it needs?

Rejected alternatives: at least three, with reasons. Candidates are designs A,
C, and D, client-supplied Ledger Transaction IDs, HTTP middleware that caches
raw responses, and a Redis lock as the claim.

### 4.4 Constraints and acceptance criteria

**Must**

- For one scope and key with the same parameters, any number of sequential or
  concurrent requests commit exactly one Ledger Transaction.
- Every one of those requests that receives a final answer receives the same
  outcome and the same Ledger Transaction ID.
- The key record and the ledger effect commit in one PostgreSQL transaction.
- A rolled-back attempt leaves no key record that could block or mislead a
  retry.
- A key reused with different parameters is rejected with its own stable
  code, has no ledger effect, and does not alter the original record.
- Keys are validated at the edge: bounded length, restricted character set.
- Keys in different scopes are independent.
- Transient failures and unknown outcomes are never recorded as final.
- An operation that returned "outcome unknown" in Episode 6 resolves to
  exactly one effect when the client retries with the same key.
- The Episode 6 retry wrapper still works with the claim inside it.
- Correct with Redis absent, unreachable, slow, empty, or holding data
  PostgreSQL does not have.
- Redis is written only after the PostgreSQL commit.
- A Redis error or timeout never fails a request and never changes its
  outcome.
- `/readyz` does not depend on Redis.
- All existing tests stay green.

**Should**

- The mechanism lives at the Service boundary, not in HTTP middleware.
- The key is required on deposits and transfers.
- Retention is defined, uses database time, and is documented with what
  happens after it.
- A purge job exists, is safe with several replicas, and stops before the
  pool closes on shutdown.
- Redis calls have a timeout far below the request deadline.
- Replays are marked with a response header.
- Logs record replay, mismatch, and fast-path hit or miss, with the request
  ID. Keys never become metric labels.

**Nice to have**

- An immediate "in progress" answer instead of waiting.
- A benchmark of PostgreSQL-only against the Redis fast path.
- A key honored on `POST /v1/wallets`. Today a retried create gets a 409
  without the wallet ID, which is its own retry problem.

Key record, fields for discussion (not a schema):

| Field | Question it raises |
|---|---|
| Scope | What it contains today and how it widens later (question 5). |
| Key | Maximum length and character set. Case-sensitive? |
| Operation | Does the same key on deposit and on transfer collide or coexist? |
| Fingerprint | Algorithm, and exactly which inputs (question 6). |
| Outcome | Which outcomes are storable (question 7). |
| Ledger Transaction reference | Present only for success. A foreign key or not, given purging and the append-only ledger? |
| Created at, retained until | Database time. Honored after expiry or not (question 11). |

HTTP contract for discussion:

| Case | Proposal to critique |
|---|---|
| Header | `Idempotency-Key`. Decide whether you accept the bare token most APIs use, the quoted form in the IETF draft, or both. |
| Key missing where required | 400 with a stable code. Nothing recorded. |
| Key malformed | 400 with a stable code. Nothing recorded. |
| First request succeeds | Same response as today. |
| Replay of a success | Same status and same Ledger Transaction ID as the original, plus a replay marker header. New request ID. |
| Same key, different parameters | 422 with a stable code distinct from `invalid_input`. The IETF draft recommends 422. |
| Duplicate while the original runs | Wait then replay, or 409. The IETF draft recommends 409. Your decision (question 9). |
| Request without a key where optional | Today's behavior: every request is a new operation. |

### 4.5 Failure scenarios to reproduce, and proof of the fix

| # | Scenario | How to force it | Evidence the fix holds |
|---|---|---|---|
| F1 | A retry moves money twice | Send the same deposit or transfer twice with no key mechanism. The existing repeated-deposit test already shows it. | Before: two Ledger Transactions. After, with one key: one. |
| F2 | Response lost after commit | Let the operation commit, discard the response, send it again with the same key. | One Ledger Transaction. Second response carries the same ID and the replay marker. |
| F3 | Concurrent duplicates | Many goroutines, one key, released together, repeated with `-count`. | One Ledger Transaction. Every final answer names it. Balance moved once. |
| F4 | Rolled-back original | First attempt is rejected or aborted. Retry with the same key under conditions where it can succeed. | Behavior matches your answer to question 7, and no stale record blocks the retry. |
| F5 | Deadlock retry with the claim inside | Inject one retryable abort after the claim, as in Episode 6 F8. | One key record, one Ledger Transaction, two attempts logged. |
| F6 | Unknown outcome, then client retry | Episode 6 F11, then the same request again with the same key. | Exactly one Ledger Transaction whichever way the first commit went. Test both ways. |
| F7 | Key reused with a different Amount | Same key, different body. | Rejected with the reuse code. Original record and balances unchanged. |
| F8 | Same key string in two scopes | Same key on two different Accounts. | Two independent operations. |
| F9 | Crash windows of the two-phase design | On paper, or in a throwaway prototype of design C: crash after the claim and before the effect, then crash after the effect and before completion. | You can state what a retry does in each case and why design B has neither window. |
| F10 | Retry after retention | Purge the record, send the key again. | The operation runs again. This is documented behavior, not a bug. Decide whether you accept it. |
| F11 | Redis unreachable | Stop the Redis container, or point the client at a closed port. Run the whole idempotency suite. | Every test passes. Latency rises by at most the Redis timeout per request. |
| F12 | Redis slow | Pause Redis clients, or use a fake that delays. | Request time stays bounded by the Redis timeout. Outcome unchanged. |
| F13 | Redis empty after PostgreSQL has the record | Flush Redis between the original and the retry. | Replay still served, from PostgreSQL. |
| F14 | Redis holds a record PostgreSQL does not | Write a fast-path record by hand for a key that was never used. | Whatever your answer to question 14 predicts. Write the prediction first. If the result is a phantom success, say in the ADR why that is acceptable or change the design. |
| F15 | Redis write after commit fails | Fake that fails writes. | Request succeeds. Next retry is served by PostgreSQL. |
| F16 | Purge racing a live request | Purge while requests using old and new keys run. | No request fails. No key younger than the retention is removed. |
| F17 | Shutdown with the purge job running | Send the termination signal mid-batch. | Job stops, then the pool closes. No "pool closed" errors in the log. |

Request handling with the fast path, as a decision flow to implement and test
branch by branch:

```mermaid
flowchart TD
    A[Request with a key] --> B{Key well formed?}
    B -->|No| B1[Reject. Nothing recorded.]
    B -->|Yes| C[Derive scope and fingerprint]
    C --> D{Redis lookup within its timeout}
    D -->|Hit and fingerprint matches| E[Replay the recorded outcome]
    D -->|Miss, error, timeout, or mismatch| F[PostgreSQL path, authoritative]
    F --> G{Key record exists?}
    G -->|Yes, same fingerprint| E
    G -->|Yes, different fingerprint| H[Reject as reuse]
    G -->|No| I[Run the operation and write the record in one transaction]
    I --> J{Committed?}
    J -->|Yes| K[Best-effort Redis write with a TTL]
    K --> L[Return the outcome]
    J -->|No| M[Return the error. No record. No Redis write.]
```

Rules the flow encodes:

- Redis can only ever shorten the path to a replay. It never decides that an
  operation runs, and it never decides that a request is rejected.
- Anything other than a clean hit goes to PostgreSQL.
- "Not in Redis" is never read as "not processed".

### 4.6 Test plan (cases only)

Unit, no database, no Redis:

- Key validation: empty, too long, disallowed characters, boundary lengths.
- Fingerprint: equal for semantically equal requests, different when any
  parameter differs, different across operations, stable across runs.
- Scope derivation.
- Outcome policy: each outcome in question 7 is classified as recorded or not.
- Fast-path logic against an in-memory fake: hit, miss, mismatch, read error,
  read timeout, write error. In every case the authoritative path decides.
- Header parsing in the handler, and each new error code to its HTTP status.

Integration, real PostgreSQL, Redis disabled:

- First request executes and records. Second replays. One Ledger Transaction.
- Replay returns the same Ledger Transaction ID after an unrelated later
  operation has changed the balance.
- Reuse with a different Amount, Currency, or destination.
- Same key on two Accounts. Same key on deposit and on transfer.
- F4, F5, F6.
- Rejected request: behavior per your policy, in both directions.
- Retention: a record past retention, purged and not yet purged.
- Purge: removes only expired records, in batches, and is safe to run twice at
  once.
- Requests without a key still behave as before where the key is optional.

Concurrency, real PostgreSQL, repeated and under `-race`:

- F3 at several goroutine counts.
- Concurrent duplicates where the original is rejected.
- Concurrent requests with one key and different parameters: one executes,
  the others are rejected as reuse, none replays the wrong result.
- Many distinct keys against one hot Account: each executes once. Combines
  with the Episode 6 no-overdraft checks.
- Concurrent duplicates of a transfer racing opposite-direction transfers.
- For each: Ledger Transaction count for the key, balances, outcome counts.

Integration, real PostgreSQL and real Redis:

- Hit after a committed original. Marker present.
- F11 to F15.
- TTL: record gone from Redis after its TTL, still served by PostgreSQL.
- Namespace: two environments or scopes do not see each other's records.

Handler, through the HTTP stack:

- Each row of the HTTP contract table.
- Replay carries a new request ID and the original Ledger Transaction ID.
- `/readyz` is healthy with Redis stopped.

Rules:

- The Redis-enabled suite and the Redis-disabled suite both run in the
  required target. A missing `TEST_DATABASE_URL` or Redis test variable fails
  the run instead of skipping.
- Every test uses fresh random keys and fresh Accounts. The test database and
  Redis are shared with development.
- Use the in-memory fake for logic. Use real Redis only for what a fake cannot
  show: expiry, timeouts, connection failure.

### 4.7 Implementation steps as outcomes

| Stage | Outcome | Exit evidence |
|---|---|---|
| 0 | Entry gate complete. ADR critiqued. Predictions written for F3, F9, F14. | ADR file and glossary entry. |
| 1 | The problem is reproduced at the HTTP level. | F1 and F2 output showing two Ledger Transactions. |
| 2 | Key record written in the operation's transaction. Sequential replay works. PostgreSQL only. | F2 shows one Ledger Transaction and an identical result. |
| 3 | Fingerprint, reuse detection, scope. | F7 and F8 green. |
| 4 | Concurrent duplicates. | F3 green under `-race` with repetition. |
| 5 | Failure windows. | F4, F5, F6 green. F9 written up. |
| 6 | HTTP contract: header, required or optional, new error codes, replay marker. | Handler tests for every contract row. Smoke script updated. |
| 7 | Retention and purge, with clean shutdown. | F10, F16, F17 green. |
| 8 | Fast path behind a Service-owned interface, in-memory fake first, then Redis. | Unit table green. Hit path shown against real Redis. |
| 9 | Redis failure drills. | F11 to F15 green. Evidence table filled in. |
| 10 | Measure, compare with the course, retro. | Benchmark numbers. Retro. Roadmap and risk register updated. |

Stages 2 to 7 are the correctness work and must be complete and reviewed
before Stage 8 starts. If Redis is present before the PostgreSQL path is
proven, a passing test tells you nothing about which of the two made it pass.

Outcome checklist:

- [ ] Design, crash-window walkthrough, and rejected alternatives in the ADR.
- [ ] Glossary entry for the key and its scope.
- [ ] Migration for the key record. Not on an append-only table.
- [ ] Claim, effect, and result in one transaction, inside the retry wrapper.
- [ ] Fingerprint over parsed parameters, with a recorded definition.
- [ ] Outcome policy implemented and tested per outcome.
- [ ] Header validation and the new error reasons.
- [ ] Replay rebuilt from the recorded outcome, marked as a replay.
- [ ] Retention defined. Purge job with bounded batches and clean shutdown.
- [ ] Redis configuration through `config.Env`, documented in `.env.example`
      and `docs/dev-bootstrap.md`.
- [ ] Fast path behind a small interface, with short timeouts.
- [ ] Post-commit Redis write is bounded and does not depend on the request
      still being alive.
- [ ] Readiness unchanged.
- [ ] Both suites required, neither can skip silently.
- [ ] Evidence table filled in.

Evidence table to fill in during Stage 9:

| Run | Redis state | Requests | Distinct keys | Ledger Transactions | Replays | Reuse rejections | Fast-path hits | Errors | Balances as expected |
|---|---|---|---|---|---|---|---|---|---|
| Sequential duplicate | Disabled | | | | | | | | |
| Concurrent duplicates | Disabled | | | | | | | | |
| Concurrent duplicates | Healthy | | | | | | | | |
| Concurrent duplicates | Stopped | | | | | | | | |
| Concurrent duplicates | Slow | | | | | | | | |
| Flushed mid-run | Healthy | | | | | | | | |
| Many keys, hot Account | Healthy | | | | | | | | |

### 4.8 Review checklist for the PR

Blocker:

- Key record and ledger effect can commit separately.
- Redis decides whether an operation runs, or is written before commit.
- A Redis failure fails or changes a request.
- A key can be stuck in a state that blocks retries forever.
- No fingerprint, or a mismatch replays the original result.
- Keys are not scoped.
- A transient failure or unknown outcome is stored as final.
- Unbounded key length or unvalidated key content.
- A replay that returns a different Ledger Transaction ID than the original.
- Tests that pass with PostgreSQL or Redis absent when they claim to cover it.

Major:

- The mechanism is HTTP middleware that caches raw responses.
- The claim sits outside the Episode 6 retry wrapper.
- A duplicate can wait without bound behind the original.
- Readiness depends on Redis.
- Redis calls without a timeout, or using the request deadline as the timeout.
- Redis TTL longer than the PostgreSQL retention.
- The purge job is not stopped before the pool closes, or deletes without a
  batch bound.
- The key record lives on an append-only ledger table.
- Service depends on a Redis client type rather than its own interface.

Minor:

- Fingerprint depends on JSON formatting.
- Keys used as metric labels.
- Replay not distinguishable from an original in the response.
- Retention undocumented.

Nit:

- Header name, limits, TTL, and timeouts as unnamed literals.

### 4.9 Stretch goals

- Build design C for an operation that includes a simulated external call,
  with recovery points. Reproduce both crash windows from finding 1 and show
  how recovery points close them. This is direct preparation for Episode 12.
- Immediate "in progress" answers using a Redis marker with a TTL. Then kill
  the process while a marker is held and observe what clients see until it
  expires. State why that is a liveness cost and not a safety problem.
- Benchmark PostgreSQL-only against the fast path under a duplicate-heavy
  workload. Decide from the numbers whether Redis stays.
- Property test: random interleavings of duplicates, reuse, and distinct keys
  across a few Accounts. Check one Ledger Transaction per key and the Episode
  6 invariants.
- Honor the key on `POST /v1/wallets` so a retried create returns the wallet.
- Write the runbook entry: what to do with the Redis namespace after a
  database restore.

### 4.10 Teach-back questions

1. Why can the client not tell "failed" from "succeeded, response lost"?
2. What is the difference between at-least-once delivery, exactly-once effect,
   and exactly-once delivery? Which one do you provide?
3. Why must the key record commit in the same transaction as the Entries?
4. Describe both crash windows of a two-phase claim and what a retry does in
   each.
5. What does a second insert of the same key do while the first is
   uncommitted? What does it do after the first commits, and after it rolls
   back?
6. Why can you not catch a unique violation and carry on in the same
   transaction?
7. Why does a key need a fingerprint? What goes wrong without one?
8. Why does a key need a scope? What goes wrong without one?
9. Which outcomes did you record as final, and what would change if you had
   chosen the opposite for insufficient funds?
10. What happens when a client retries after the retention period? How long
    must retention be relative to client retry behavior?
11. State the rule for what Redis may decide. Why is a Redis lock not a
    correctness mechanism?
12. Name each way Redis and PostgreSQL can disagree and what your design does
    in each.
13. Why store an outcome and a Ledger Transaction reference instead of the
    HTTP response? What property of the ledger makes that safe?
14. How does this episode change what "unavailable, safe to retry" from
    Episode 6 means?
15. What will have to change when the caller is authenticated, and when the
    same guarantee is needed over gRPC?

## 5. Decisions to confirm before Stage 1

| # | Decision | Recommendation | Label |
|---|---|---|---|
| 1 | Claim design | B: separate key table, written in the operation's transaction | Must be atomic. B is the recommended way to get there. |
| 2 | Where the mechanism lives | Service boundary, transport-neutral | Should |
| 3 | What is stored | Outcome plus Ledger Transaction reference. Not the HTTP body. | Should |
| 4 | Scope today | Operation plus the Account acted on, widened with caller identity in Episode 10 | Must have a scope. This scope is a recommendation. |
| 5 | Fingerprint input | Parsed operation parameters, not raw bytes | Should |
| 6 | Key required on deposits and transfers | Required | Should |
| 7 | Duplicate during the original | Wait, bounded by the Episode 6 deadline, then replay | Should. An immediate 409 is a stretch goal. |
| 8 | Which outcomes are final | Success always. Transient and unknown never. Insufficient funds is your call; defend it. | Must for the first two |
| 9 | Retention | Days, not hours, by database time. Purge job in Stage 7. | Should |
| 10 | Redis | Build it last, behind an interface, as a teaching scope item. Keep or drop based on measurement. | Nice to have in production, in course scope |
| 11 | Trusting a Redis hit | Your call. Whatever you choose, F14 must match your written prediction. | Must decide |
| 12 | Redis client library | Your call. Keep its types out of the Service. | Should |
| 13 | Redis in tests | Same policy as PostgreSQL: a required variable, no silent skip. No testcontainers until Episode 15. | Must |

## 6. Deliverables

- ADR: PostgreSQL-first idempotency with an optional Redis fast path, using
  the next free number in `docs/adr/`.
- Glossary entries for the key and its scope.
- Migration, code, and tests per section 4.7.
- The filled-in evidence table and benchmark numbers.
- Updated `.env.example` and `docs/dev-bootstrap.md` for Redis configuration
  and the test targets.
- Retro: what you learned, what surprised you, what you would change. Include
  the measured answer to "did Redis earn its place".

## 7. What Episode 7 leaves open

| Later work | What carries over |
|---|---|
| Episode 8 and 10 | Scope gains the authenticated caller. Decide then whether stored records need migrating. |
| Episode 9 | Wallet's gRPC commands need the same guarantee. The Service-level mechanism is reused; only the way the key arrives changes. |
| Episode 11 | Consumers need the same idea from the other side: a processed-message record committed with the consumer's effect. |
| Episode 12 | The Transfer service claims its own key together with saga state. Wallet's reserve, commit, and release are each keyed by an operation ID. Design C's recovery points reappear as saga steps. |
| Episode 20 | The purge job becomes one of several background jobs that want a single runner. |

## 8. Next action

Do not start this until the Episode 6 retro exists. Then write the ADR. Begin
with question 1: list every statement in your transaction in order, and for
each one state what a retry sees if the process dies immediately after it.
