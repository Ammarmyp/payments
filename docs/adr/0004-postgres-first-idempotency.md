# PostgreSQL-first idempotency with optional Redis fast path

Client retries after a lost response must not move money twice. Wallet records an Idempotency Key together with the ledger effect in one PostgreSQL transaction (design B): either both commit or neither does. Redis is an optional post-commit cache that may only shorten the path to a replay; it never decides that an operation runs or that a request is rejected. A Redis hit is trusted for replay (fingerprint must match); a forged or stale Redis entry without a matching PostgreSQL row can yield a phantom success until TTL expiry—acceptable here only as a teaching trade-off bounded by short TTL, a namespaced key prefix, and Redis not being client-writable.

## Protocol

**Claim.** Inside the money-moving transaction: `INSERT … ON CONFLICT DO NOTHING` on `(scope, key)`, then either execute and attach the outcome, or read the committed row and replay or reject reuse. A plain unique violation would abort the transaction (`23505` → `25P02`); `DO NOTHING` does not. Concurrent duplicates wait on the uncommitted unique entry, then replay after the winner commits (or become the executor if the winner rolls back).

**Lock order.** Claim the key row first, then Accounts in ascending ID order (ADR-0003). The key lock cannot form a new cycle with Account locks: every path that claims acquires the key before Accounts.

**What is stored.** Operation, fingerprint of parsed parameters, outcome (`success` or `insufficient_funds`), and Ledger Transaction ID when success. Not the HTTP body: bodies embed request IDs and are useless for gRPC. Replays rebuild the response from the recorded outcome.

**Scope.** Today: operation name plus the Account acted on (deposit: credited Account; payment: source Account). Episode 10 widens with caller identity without rewriting stored rows if the scope string gains a suffix.

**Fingerprint.** SHA-256 over a canonical encoding of parsed parameters (not raw JSON bytes), so whitespace and key order do not change the fingerprint.

**Outcomes.** Success and `insufficient_funds` are final and recorded. Transient failures, outcome-unknown, validation errors, and not-found are never recorded. After funding an Account, a client that previously got `insufficient_funds` must use a new key.

**HTTP.** `Idempotency-Key` required on deposits and transfers. Missing or malformed → 400. Reuse with different parameters → 422 `idempotency_key_reused`. Replay → same Ledger Transaction ID and `Idempotent-Replayed: true`. Concurrent duplicates wait within the Episode 6 deadline, then replay.

**Retention.** Honored for 7 days by database time. Past retention, a purge job deletes in bounded batches with `FOR UPDATE SKIP LOCKED`. A retry after purge runs again (documented).

**Redis.** Written only after PostgreSQL commit, with a timeout far below the request deadline, using a context that outlives request cancel but stays bounded. Errors and timeouts fall through. `/readyz` does not ping Redis. TTL ≤ PostgreSQL retention.

## Predictions

| # | Prediction |
|---|---|
| **F3** | N concurrent deposits, one key: one Ledger Transaction; every final answer names it; balance moves once. |
| **F9** | Design C crash after claim before effect: retry sees in-progress or stuck claim. Crash after effect before complete: retry may double-apply unless recovery reads the effect. Design B has neither window. |
| **F14** | Redis holds a success record PostgreSQL lacks: trusted hit returns phantom success. Mitigated by TTL/namespace; PostgreSQL remains source of truth on miss. |

## Rejected alternatives

1. **Unique key on `transactions` (A).** Append-only; cannot purge; cannot record a final rejection without a Ledger Transaction.
2. **Two-phase claim (C).** Needed when side effects leave the database (Episode 12); crash windows and lease recovery are unnecessary while Wallet is one PostgreSQL transaction.
3. **Redis only (D).** Not durable, not atomic with the ledger.
4. **Client-supplied Ledger Transaction ID.** Exposes ledger IDs as a client concern; reuse with different parameters needs extra columns anyway.
5. **HTTP middleware caching raw responses.** Request ID in error bodies; gRPC cannot reuse; mechanism belongs at the Service boundary.
6. **Redis lock as the claim.** Efficiency only; not a correctness mechanism (Kleppmann).
