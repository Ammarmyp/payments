# Local bootstrap

How to bring the stack up after opening the IDE (or after a reboot), then develop and test.

## First time only

1. Copy env file:

   ```powershell
   cp .env.example .env
   ```

2. Confirm Docker Desktop is running.

3. Install CLI tools if missing: `docker`, `migrate` ([golang-migrate](https://github.com/golang-migrate/migrate)), `sqlc`, Go.

## Every reopen

```powershell
make bootstrap
```

That starts Postgres/Redis/NATS (`docker compose up -d --wait`) and applies Wallet migrations from `DATABASE_URL` in `.env`.

Then in separate terminals:

```powershell
make run-wallet          # listens on :8081 — needs DATABASE_URL
make test                # no-Docker smoke; Postgres suites skip
make test-integration    # needs Postgres + TEST_DATABASE_URL
```

Smoke the process: `GET http://localhost:8081/healthz` and `GET http://localhost:8081/readyz`.

## Make targets

| Target | What it does |
|--------|----------------|
| `make bootstrap` | `up` + `migrate-up` |
| `make up` | Start compose services and wait for health |
| `make down` | Stop compose services |
| `make migrate-up` | Apply migrations for `SERVICE` (default `wallet`) |
| `make migrate-down` | Roll back one migration |
| `make migrate-version` | Print migration version |
| `make migrate-new name=...` | Create a new migration pair |
| `make sqlc` | Regenerate Wallet sqlc from migrations + queries |
| `make run-wallet` | Build `bin/wallet` (git `VERSION` ldflags) then run it |
| `make test` | Clears `REQUIRE_DB` and `TEST_DATABASE_URL`, then `go test ./...` so Postgres suites skip |
| `make test-integration` | Requires `TEST_DATABASE_URL` in `.env`, sets `REQUIRE_DB=1`, then `go test ./...` |

## Env vars (`.env`)

| Variable | Used by |
|----------|---------|
| `POSTGRES_*`, `REDIS_PASSWORD` | Docker Compose |
| `APP_ENV` | Wallet process (`development`/`production`, default `development`) |
| `WALLET_HTTP_ADDR` | Wallet process (default `:8081`) |
| `WALLET_SHUTDOWN_TIMEOUT` | Wallet process (default `10s`) |
| `DATABASE_URL` | Wallet process, Wallet migrations |
| `DATABASE_MAX_CONNS` | Wallet process (default `10`, range 1–100) |
| `LOG_LEVEL` | Wallet process (`debug`/`info`/`warn`/`error`, default `info`) |
| `LOG_FORMAT` | Wallet process (`text` or `json`; default `text` in development, `json` in production) |
| `TEST_DATABASE_URL` | Integration tests (`make test-integration`) |
| `TEST_REDIS_URL` | Redis idempotency tests (`make test-integration`); e.g. `redis://:payments@localhost:6379/0` |
| `REDIS_ADDR` | Wallet process optional idempotency fast path (empty disables Redis) |
| `REDIS_PASSWORD` / `REDIS_DB` | Redis auth for Compose and the Wallet client |
| `WALLET_IDEMPOTENCY_PURGE_INTERVAL` / `WALLET_IDEMPOTENCY_PURGE_BATCH` | Background purge of expired idempotency keys |
| `REQUIRE_DB` | Set to `1` by `make test-integration` / CI so a missing `TEST_DATABASE_URL` fails instead of skips. Do not put this in `.env`. |
| `REQUIRE_REDIS` | Set with `REQUIRE_DB` by `make test-integration` so a missing `TEST_REDIS_URL` fails instead of skips. |

Do not put real secrets in `.env.example`. `.env` is gitignored.

## Notes

- Init script `deploy/postgres/01-create-database.sql` creates `wallet`, `auth`, and `transfer` databases on first volume create only.
- Redis starts with compose. Wallet uses it only as an optional idempotency fast path when `REDIS_ADDR` is set; `/readyz` does not depend on Redis. NATS is not required for Wallet yet.
- Other services: `make migrate-up SERVICE=auth` (builds DB URL from `POSTGRES_USER` / `POSTGRES_PASSWORD`).
- After changing Wallet migrations or sqlc query files: `make sqlc` (sqlc validates queries against `db/wallet/migrations` `*.up.sql`).
- New migrations: use `make migrate-new name=...` so names stay zero-padded and sqlc order matches golang-migrate.
