# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project

HookFlow is a webhook delivery service and a Go learning/portfolio project. Clients register webhook URLs and publish events. HookFlow saves each event, returns `202 Accepted`, and background workers POST the payload to every enabled webhook, retrying failures with backoff.

**Status:** early. Only `cmd/api/main.go` exists (chi router + `/health`), along with the full schema in `migrations/001_init.sql`. `HOOKFLOW_GUIDE.md` is the phase-by-phase build plan and target design: follow it for structure, names and behavior. The owner is learning Go, so explain in simple English and keep the code idiomatic and small (no large frameworks, no extra infrastructure).

## Commands

```bash
docker compose up -d db          # Postgres 17 on localhost:5432 (user/pass/db: hookflow); Docker Desktop must be running
docker compose down -v           # wipe the DB volume; required after editing migrations (see below)
go run ./cmd/api                 # API on :8080; env: PORT, DATABASE_URL (defaults match docker-compose)
go build ./... && go vet ./...
go test ./...
go test ./internal/service -run TestRetryDelay -v   # single test
```

- Windows/PowerShell: use `curl.exe`, not `curl`. `go test -race` needs CGO + gcc on Windows; otherwise run it in a container: `docker run --rm -v ${PWD}:/app -w /app golang:1.27 go test -race ./...`
- Migrations have no migration tool yet. `migrations/` is mounted into `/docker-entrypoint-initdb.d` and runs **only when the volume is empty**, so schema changes need `docker compose down -v`.
- Planned integration tests read `TEST_DATABASE_URL` and should `t.Skip` when it is unset, so `go test ./...` passes without a DB.

## Architecture (target, per HOOKFLOW_GUIDE.md)

Modular monolith: one binary runs both the HTTP API and the worker pool, and PostgreSQL is the only dependency (it also serves as the job queue).

- Layers under `internal/`: `handler` (HTTP/JSON only) → `service` (rules, validation, retry decisions, HMAC signing) → `repository` (all SQL, `database/sql` with the pgx stdlib driver, `$n` placeholders). `worker` holds the pool and HTTP sender. Wiring happens in `cmd/api/main.go` through constructor injection, with no globals.
- `POST /events` inserts the event and one `deliveries` row per enabled webhook **in a single transaction** (`INSERT ... SELECT` from `webhooks`). It never calls receivers.
- Workers claim work with a single statement: a CTE that does `SELECT ... FOR UPDATE SKIP LOCKED`, then an `UPDATE` setting `status='processing'` and `attempts+1`, joined to the event and webhook. Never split the select and update into separate unlocked queries, because that causes duplicate sends.
- Retries never sleep in a worker. A failure sets `status='pending'` and `next_attempt_at = now + delay`, and each attempt is appended to `delivery_attempts`. The attempt row and the delivery update are written in one transaction.
- Retry rules: 2xx means success. 5xx, 408, 429 (honor `Retry-After`), timeouts and connection errors are retried. Other 4xx and 3xx (redirects are not followed) fail permanently. The schedule is 1s, 5s, 15s, 30s, 60s, indexed by the 1-based failed attempt. When `attempts >= max_attempts`, the delivery becomes `failed`.
- Statuses are exactly `pending | processing | success | failed` (enforced by a DB `CHECK`). Manual retry only applies to `failed` (otherwise 409) and sets `max_attempts = attempts + 1`.
- Delivery is at-least-once. Deliveries stuck in `processing` after a crash are reset to `pending` at startup. Shutdown uses `signal.NotifyContext`: workers stop claiming but finish the current job (`context.WithoutCancel`), and `sync.WaitGroup` waits for them.
- Security: the per-webhook secret is generated server-side with `crypto/rand` and returned only in the create response (`json:"-"` elsewhere). Requests carry `X-HookFlow-Signature: sha256=HMAC(secret, timestamp + "." + body)`. Webhook URLs pointing at private IPs are rejected unless `ALLOW_PRIVATE_URLS=true` (local dev). Request bodies are capped at 1 MB, response bodies are read up to 4 KB, and the HTTP client has a timeout.
- Logging uses `log/slog` with the JSON handler. Worker logs always include `delivery_id`, `event_id`, `webhook_id` and `attempt`.
