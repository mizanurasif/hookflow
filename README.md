# HookFlow

A small, reliable **webhook delivery service** written in Go.

You register the URLs that want to hear about your events. You publish an event once.
HookFlow saves it, answers right away, and delivers it to every URL in the background,
retrying failures with backoff and signing every request.

## Built with

| Part | Choice |
|---|---|
| Language | **Go 1.27** |
| Database | **PostgreSQL 17** (stores the data and also works as the job queue) |
| HTTP router | [`github.com/go-chi/chi/v5`](https://github.com/go-chi/chi) |
| Database driver | [`github.com/jackc/pgx/v5`](https://github.com/jackc/pgx) through Go's standard `database/sql` |
| Everything else | Go standard library: `net/http`, `log/slog` (JSON logs), `crypto/hmac` + `crypto/rand` (signatures, secrets), `sync`, `net/http/httptest` (tests) |
| Demo UI | One plain HTML + JavaScript page (`web/index.html`), no framework |

No message broker, no Redis, no ORM: one Go binary and one PostgreSQL database.

---

## 1. What is HookFlow?

A **webhook** is an HTTP request one system sends to another when something happens:
"order #42 was created", "payment succeeded", and so on.

HookFlow is the part of a system that **sends** those webhooks:

- **Clients register webhooks**: a name and a URL (`https://shop.example/hooks/orders`).
- **Clients publish events**: an event type and a JSON payload (`order.created`, `{"order_id": 42}`).
- **HookFlow delivers** each event to every enabled webhook, keeps a record of every attempt,
  and retries when a receiver is down.

## 2. What problem does it solve?

Sending a webhook looks easy: just `POST` to a URL. In real life it goes wrong in many ways:

| Problem | What happens without HookFlow | What HookFlow does |
|---|---|---|
| **Slow receivers** | Your API waits for each receiver, so your users wait too | Saves the event and answers `202 Accepted` at once; workers send in the background |
| **Receiver is down** | The event is lost | Retries with backoff (1s, 5s, 15s, 30s, 60s) |
| **App crashes mid-send** | The delivery is forgotten | Everything is in PostgreSQL; stuck deliveries are picked up again at startup |
| **Many app instances / workers** | The same webhook is sent twice | Workers claim jobs with `FOR UPDATE SKIP LOCKED`, so each job goes to one worker |
| **"Is this request really from you?"** | Receivers can't tell | Every request is signed with HMAC-SHA256 and a per-webhook secret |
| **"Did it arrive? Why not?"** | No one knows | Every attempt is stored: status code, response, error, duration |
| **Someone registers `http://localhost:5432`** | Your server attacks your own network (SSRF) | Private and internal addresses are rejected |

## 3. How it works

```mermaid
flowchart LR
    C[Client app] -- "1. POST /api/v1/events" --> API

    subgraph HookFlow["HookFlow (one Go binary)"]
        API[HTTP API<br/>chi router]
        W1[Worker 1]
        W2[Worker 2]
        W3[Worker 3]
    end

    API -- "2. one transaction:<br/>event + 1 delivery per enabled webhook" --> DB[(PostgreSQL)]
    API -- "3. 202 Accepted" --> C

    W1 & W2 & W3 -- "4. claim a due delivery<br/>(FOR UPDATE SKIP LOCKED)" --> DB
    W1 & W2 & W3 -- "5. signed POST" --> R[Receivers<br/>customer servers]
    W1 & W2 & W3 -- "6. save attempt + new status<br/>(one transaction)" --> DB
```

Step by step:

1. The client sends `POST /api/v1/events` with an event type and a JSON payload.
2. In **one transaction**, HookFlow saves the event and creates one `pending` delivery for every
   enabled webhook (`INSERT ... SELECT FROM webhooks`). Either both are saved or neither is.
3. The client gets `202 Accepted` right away. HookFlow never calls receivers inside the request.
4. Background workers keep asking the database for a due delivery. One SQL statement picks it,
   locks it, and marks it `processing`. `SKIP LOCKED` means two workers never get the same row.
5. The worker sends a signed `POST` to the webhook URL.
6. The result is saved: a row in `delivery_attempts` plus the delivery's new status, in one transaction.

### Delivery status flow

```mermaid
stateDiagram-v2
    [*] --> pending: event published
    pending --> processing: worker claims it
    processing --> success: 2xx answer
    processing --> pending: retryable failure<br/>(wait 1s, 5s, 15s, 30s, 60s)
    processing --> failed: permanent failure<br/>or attempts used up
    failed --> pending: manual retry
    processing --> pending: app restarted after a crash
    success --> [*]
```

### Layers in the code

```
cmd/api/main.go          wiring: config, database, router, worker pool, graceful shutdown
cmd/receiver/main.go     fake customer server for testing (/ok, /bad, /flaky)
internal/handler         HTTP + JSON only: parse input, validate, map errors to status codes
internal/store           all SQL (PostgresStore) + an in-memory version for tests (MemoryStore)
internal/worker          worker pool, HTTP sender, retry rules, HMAC signing
internal/models          plain structs: Webhook, Event, Delivery, DeliveryAttempt
migrations/001_init.sql  the database schema
web/index.html           demo UI
```

---

## 4. Core functionality

### Webhooks
Register, list, view, enable/disable and delete webhook URLs.
On creation HookFlow generates a random secret (`whsec_...`, from `crypto/rand`).
The secret is shown **only once**, in the create response, and never in any other response.

### Events
`POST /api/v1/events` saves the event and its deliveries in one transaction and answers
`202 Accepted` with how many deliveries were created. Disabled webhooks get no delivery.

### Background delivery with a worker pool
Workers run inside the same binary as the API. PostgreSQL is the queue: a single
statement (a CTE with `SELECT ... FOR UPDATE SKIP LOCKED` + `UPDATE`) claims a job,
so the work is safe even with many workers or many copies of the app.

### Retries with backoff
Workers never `sleep` to wait for a retry. A failed attempt sets the delivery back to `pending`
with a future `next_attempt_at`, and any worker picks it up when it is due.

| Receiver answer | Result |
|---|---|
| `2xx` | `success` |
| `5xx`, `408`, timeout, connection error | retry after 1s, 5s, 15s, 30s, 60s |
| `429 Too Many Requests` | retry, honouring the `Retry-After` header |
| other `4xx`, `3xx` (redirects are not followed) | `failed` at once (retrying won't help) |
| attempts reach `max_attempts` (5) | `failed` |

### Delivery history
Every attempt is stored in `delivery_attempts`: attempt number, status code, the first 4 KB of the
response, the error, the duration and the time. `GET /api/v1/deliveries/{id}` shows them all.

### Manual retry
`POST /api/v1/deliveries/{id}/retry` puts a `failed` delivery back in the queue with one more attempt
allowed. Retrying a delivery that is not `failed` returns `409 Conflict`.

## 5. Other functionality

### Signed requests (HMAC-SHA256)
Every delivery carries these headers:

| Header | Value |
|---|---|
| `X-HookFlow-Event` | the event type, e.g. `order.created` |
| `X-HookFlow-Delivery` | the delivery ID (receivers can use it to drop duplicates) |
| `X-HookFlow-Timestamp` | Unix time of the send |
| `X-HookFlow-Signature` | `sha256=` + hex(HMAC-SHA256(secret, timestamp + "." + body)) |

The receiver computes the same HMAC with its secret and compares with `hmac.Equal`.
If they match, the request really came from HookFlow and the body was not changed.

### SSRF protection
Webhook URLs that resolve to loopback (`127.0.0.1`, `localhost`), private (`10.x`, `192.168.x`, ...),
link-local (`169.254.x`, where cloud metadata lives) or unspecified (`0.0.0.0`) addresses are rejected
with `400`. For local development, set `ALLOW_PRIVATE_URLS=true`.

### Safe limits
- Request bodies are capped at **1 MB**.
- Only the first **4 KB** of a receiver's response is read.
- The HTTP client has a **10 second timeout**, so a slow receiver can't block a worker forever.
- Redirects are **not followed**.

### Crash recovery and graceful shutdown
- **At startup**, deliveries left in `processing` by a crash are put back to `pending`.
  Delivery is **at-least-once**: a receiver may see the same delivery twice, so it should
  de-duplicate by `X-HookFlow-Delivery`.
- **On Ctrl+C / SIGTERM** (`signal.NotifyContext`), workers stop taking new jobs but finish the one they
  are sending (`context.WithoutCancel`). A `sync.WaitGroup` waits for them, then the HTTP server
  shuts down.

### Structured JSON logs
Logs use `log/slog` with the JSON handler. Every worker log line includes `delivery_id`, `event_id`,
`webhook_id` and `attempt`, so you can follow one delivery through the logs.

```json
{"time":"...","level":"INFO","msg":"delivery attempt","worker":2,"delivery_id":"3f2a...","event_id":"9c1e...","webhook_id":"7b4d...","attempt":1,"status_code":200,"result":"success","duration_ms":12}
```

### Health check
`GET /health` checks the database too: `200 {"status":"ok"}` or `503` when the database is unreachable.

### Demo UI and test receiver
- `http://localhost:8080/` shows webhooks, events, deliveries (live, every 2s) and each delivery's attempts,
  with buttons to add receivers, send events, enable/disable webhooks and retry failed deliveries.
- `cmd/receiver` is a fake customer server on `:9000`:
  - `/ok` answers 200 and checks the signature (set `HOOKFLOW_SECRET`)
  - `/bad` answers 400 (a permanent failure)
  - `/flaky` fails twice with 500, then succeeds (shows retries)
  - `GET /received` lists what it got (shown in the UI)

### Tests
- **Unit tests**: retry rules and HMAC signing.
- **HTTP tests** with `httptest`: the sender (2xx, 5xx, `Retry-After`, timeout, redirects, 4 KB limit)
  and the handlers (400, 404, 409, 202, SSRF) using the in-memory store.
- **Integration tests** against a real PostgreSQL: the event transaction, `SKIP LOCKED` (10 workers,
  no delivery claimed twice) and manual retry. They run only when `TEST_DATABASE_URL` is set.

## API

| Method | Path | What it does |
|---|---|---|
| `GET` | `/health` | Service and database status |
| `POST` | `/api/v1/webhooks` | Create a webhook (returns the secret, once) |
| `GET` | `/api/v1/webhooks` | List webhooks |
| `GET` | `/api/v1/webhooks/{id}` | Get one webhook |
| `PATCH` | `/api/v1/webhooks/{id}` | Enable or disable: `{"enabled": false}` |
| `DELETE` | `/api/v1/webhooks/{id}` | Delete a webhook and its deliveries |
| `POST` | `/api/v1/events` | Publish an event → `202 Accepted` |
| `GET` | `/api/v1/events` | List events |
| `GET` | `/api/v1/events/{id}/deliveries` | Deliveries of one event |
| `GET` | `/api/v1/deliveries/{id}` | One delivery with all its attempts |
| `POST` | `/api/v1/deliveries/{id}/retry` | Retry a failed delivery |
