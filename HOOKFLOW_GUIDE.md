# HookFlow — Complete Beginner Guide (Read This First)

This file explains the whole project in simple words and gives you a step-by-step plan.
Follow the phases in order. Each phase says **what to build**, gives **starter code**, and tells you
**how to check it works**.

> Tip: Don't copy everything at once. Build one phase, run it, test it, then go to the next.
> Type the code yourself (don't paste blindly). That is how you learn Go.

---

## Table of Contents

1. [What is HookFlow? (simple explanation)](#1-what-is-hookflow-simple-explanation)
2. [Words you must know](#2-words-you-must-know)
3. [One full example, start to finish](#3-one-full-example-start-to-finish)
4. [The database tables explained](#4-the-database-tables-explained)
5. [Delivery status flow](#5-delivery-status-flow)
6. [Folder structure and what each part does](#6-folder-structure-and-what-each-part-does)
7. [The 20-hour plan](#7-the-20-hour-plan)
8. [Phase 0 — Setup](#phase-0--setup-1-hour)
9. [Phase 1 — Config, database, health check](#phase-1--config-database-health-check-15-hours)
10. [Phase 2 — Migrations (create tables)](#phase-2--migrations-create-tables-05-hour)
11. [Phase 3 — Webhook CRUD](#phase-3--webhook-crud-3-hours)
12. [Phase 4 — Events and creating deliveries](#phase-4--events-and-creating-deliveries-2-hours)
13. [Phase 5 — Worker pool (the most important part)](#phase-5--worker-pool-3-hours)
14. [Phase 6 — Sending webhooks and retry logic](#phase-6--sending-webhooks-and-retry-logic-25-hours)
15. [Phase 7 — Delivery API and manual retry](#phase-7--delivery-api-and-manual-retry-15-hours)
16. [Phase 8 — Security](#phase-8--security-15-hours)
17. [Phase 9 — Tests](#phase-9--tests-25-hours)
18. [Phase 10 — Docker, Makefile, README](#phase-10--docker-makefile-readme-1-hour)
19. [Test receiver (fake customer server)](#test-receiver-fake-customer-server)
20. [How to call the API (GoLand .http file)](#how-to-call-the-api)
21. [Common mistakes](#common-mistakes)
22. [What to say in an interview](#what-to-say-in-an-interview)
23. [Final checklist](#final-checklist)

---

## 1. What is HookFlow? (simple explanation)

Think of HookFlow as a **courier company for messages**.

- A shop (your client app) says: *"An order was created. Please tell everyone who is interested."*
- HookFlow **writes the message down** (saves it in PostgreSQL) so it is never lost.
- HookFlow immediately says to the shop: *"OK, I got it"* (HTTP `202 Accepted`). The shop does not wait.
- In the background, **couriers (workers)** take the message and deliver it (HTTP `POST`) to every
  registered address (webhook URL).
- If the door is closed (server down, error 500, timeout), the courier **does not wait at the door**.
  HookFlow writes *"try again in 5 seconds"* and the courier goes to deliver other messages.
- After 5 failed tries, HookFlow marks the delivery **failed**. A human can press **retry** later.
- Every try is written in a **logbook** (`delivery_attempts` table) so you can see what happened.

That's the whole project. Everything else is details.

### Why is this a good portfolio project?

Because it is **not just CRUD**. It shows you can handle:

| Problem | How HookFlow handles it |
|---|---|
| Receiver is down | Retry later with backoff |
| Request hangs forever | HTTP client timeout |
| App crashes | Everything is saved in PostgreSQL first |
| Many events at once | Worker pool (many goroutines) |
| Two workers grab the same job | `FOR UPDATE SKIP LOCKED` in PostgreSQL |
| Someone fakes a webhook | HMAC signature |

---

## 2. Words you must know

| Word | Meaning |
|---|---|
| **Webhook** | A URL that wants to receive notifications. Example: `https://shop.com/hooks/orders` |
| **Event** | Something that happened. Example: `order.created` with some JSON data |
| **Delivery** | "Send event X to webhook Y". One event + 3 webhooks = 3 deliveries |
| **Attempt** | One try of a delivery. A delivery can have 1–5 attempts |
| **Worker** | A goroutine that picks a delivery and sends it |
| **Worker pool** | Many workers running at the same time |
| **Retry** | Try again after failure |
| **Backoff** | Wait longer after each failure: 1s → 5s → 15s → 30s → 60s |
| **Claim** | A worker "takes" a delivery so no other worker takes it |
| **Async** | The API returns immediately; the real work happens later in the background |
| **Idempotent** | Doing it twice has the same effect as once (receivers should handle duplicates) |

---

## 3. One full example, start to finish

**Step 1 — Register a webhook**

```
POST /api/v1/webhooks
{ "name": "Order service", "url": "http://localhost:9000/flaky" }
```
HookFlow saves it in the `webhooks` table and generates a secret like `whsec_8f3a...`.

**Step 2 — Create an event**

```
POST /api/v1/events
{ "event_type": "order.created", "payload": { "order_id": "ORD-1001", "amount": 99.99 } }
```

HookFlow, inside **one database transaction**:
1. Inserts a row into `events`.
2. Inserts one row into `deliveries` for **each enabled webhook** (status = `pending`).
3. Returns `202 Accepted` with `"deliveries_created": 1`.

The API is done. It did **not** call the receiver.

**Step 3 — A worker picks it up** (running in the background all the time)

Worker 2 runs a SQL query that finds a `pending` delivery whose `next_attempt_at <= NOW()`,
locks it, sets status = `processing`, and adds 1 to `attempts`.

**Step 4 — Worker sends the HTTP request**

```
POST http://localhost:9000/flaky
X-HookFlow-Event: order.created
X-HookFlow-Signature: sha256=ab12...
{ "order_id": "ORD-1001", "amount": 99.99 }
```

**Step 5 — Receiver returns 500 (it is broken right now)**

Worker:
- Writes a row in `delivery_attempts` (attempt 1, status 500, took 12ms).
- Updates the delivery: status = `pending`, `next_attempt_at` = now + 1 second.
- Goes to the next job. **It does not sleep.**

**Step 6 — 1 second later**, some worker (maybe a different one) picks it again. Attempt 2.
Receiver returns 200. Delivery status = `success`. Done!

---

## 4. The database tables explained

```
webhooks  1 ──────< deliveries >────── 1  events
                        │
                        1
                        │
                        ^
                 delivery_attempts
```

- One **event** has many **deliveries** (one per webhook).
- One **webhook** has many **deliveries** (one per event).
- One **delivery** has many **attempts**.

### Example data after the story above

**webhooks**
| id | name | url | enabled |
|---|---|---|---|
| w-1 | Order service | http://localhost:9000/flaky | true |

**events**
| id | event_type | payload |
|---|---|---|
| e-1 | order.created | {"order_id":"ORD-1001","amount":99.99} |

**deliveries**
| id | event_id | webhook_id | status | attempts | max_attempts | last_status_code |
|---|---|---|---|---|---|---|
| d-1 | e-1 | w-1 | success | 2 | 5 | 200 |

**delivery_attempts**
| delivery_id | attempt_number | status_code | duration_ms | error |
|---|---|---|---|---|
| d-1 | 1 | 500 | 12 | |
| d-1 | 2 | 200 | 9 | |

---

## 5. Delivery status flow

```
                 ┌──────────────── retry scheduled (next_attempt_at = now + delay) ───┐
                 │                                                                     │
                 ▼                                                                     │
 (created) ──► pending ──(worker claims)──► processing ──► 2xx ─────────────────► success
                 ▲                              │
                 │                              ├──► 5xx / 408 / 429 / timeout ──► (attempts < max?) ─yes─┘
                 │                              │                                         │
                 │                              │                                         no
                 │                              │                                         ▼
                 │                              └──► other 4xx (permanent) ──────────► failed
                 │                                                                        │
                 └─────────────────── POST /deliveries/{id}/retry (manual) ◄──────────────┘
```

Only 4 statuses: `pending`, `processing`, `success`, `failed`.

---

## 6. Folder structure and what each part does

```
hookflow/
├── cmd/
│   ├── api/main.go            ← starts everything (HTTP server + worker pool)
│   └── receiver/main.go       ← fake customer server for testing (see later)
├── internal/                  ← "internal" means other Go projects cannot import it
│   ├── config/config.go       ← reads env variables (PORT, DATABASE_URL, ...)
│   ├── database/postgres.go   ← opens the DB connection pool
│   ├── models/                ← plain structs: Webhook, Event, Delivery, Attempt
│   ├── repository/            ← ONLY SQL lives here
│   ├── service/               ← business rules (validation, retry rules, signing)
│   ├── handler/               ← HTTP: read JSON, call service, write JSON
│   ├── worker/                ← background worker pool + sender
│   └── router/router.go       ← connects URLs to handlers
├── migrations/                ← .sql files that create tables
├── Dockerfile
├── docker-compose.yml
├── Makefile
├── requests.http              ← API calls you can click in GoLand
├── .env.example
├── .gitignore
└── README.md
```

### The golden rule of layers

```
HTTP request
   │
   ▼
Handler      → "Is the JSON valid? Is the id a UUID?"  (knows HTTP, does NOT know SQL)
   │
   ▼
Service      → "Is the URL allowed? Generate a secret." (knows rules, does NOT know HTTP)
   │
   ▼
Repository   → "INSERT INTO webhooks ..."               (knows SQL, does NOT know rules)
   │
   ▼
PostgreSQL
```

If you find SQL inside a handler, or `http.ResponseWriter` inside a repository — you broke the rule.

---

## 7. The 20-hour plan

| Phase | What | Hours | Done? |
|---|---|---|---|
| 0 | Setup project, Docker Postgres | 1 | ☐ |
| 1 | Config, DB connection, `/health` | 1.5 | ☐ |
| 2 | Migrations (tables) | 0.5 | ☐ |
| 3 | Webhook CRUD | 3 | ☐ |
| 4 | Events + create deliveries | 2 | ☐ |
| 5 | Worker pool + claim with SKIP LOCKED | 3 | ☐ |
| 6 | HTTP sender + retry logic | 2.5 | ☐ |
| 7 | Delivery API + manual retry | 1.5 | ☐ |
| 8 | Security (signature, URL check, size limit) | 1.5 | ☐ |
| 9 | Tests | 2.5 | ☐ |
| 10 | Dockerfile, Makefile, README | 1 | ☐ |
| | **Total** | **20** | |

Write small tests **while** you build (especially Phase 6). Phase 9 is for the bigger tests.

---

## Phase 0 — Setup (1 hour)

### 0.1 Create the project folder

Your current folder `F:\MizanurAsif\Projects\Go` is the GoLand demo project. Create HookFlow as its
own folder and **open it as a new project in GoLand** (File → Open → `hookflow`).

```powershell
cd F:\MizanurAsif\Projects\Go
mkdir hookflow
cd hookflow
go mod init github.com/YOUR_GITHUB_USERNAME/hookflow
```

Replace `YOUR_GITHUB_USERNAME` with your real GitHub name. All imports will start with this.

### 0.2 Create folders

```powershell
mkdir cmd\api, cmd\receiver, internal\config, internal\database, internal\models, internal\repository, internal\service, internal\handler, internal\worker, internal\router, migrations
```

### 0.3 Install libraries

```powershell
go get github.com/go-chi/chi/v5
go get github.com/jackc/pgx/v5
go get github.com/google/uuid
```

| Library | Why |
|---|---|
| `chi` | Router: `/webhooks/{id}` style URLs |
| `pgx` | PostgreSQL driver (we use it through `database/sql`) |
| `uuid` | Generate and parse UUIDs |

Everything else (`net/http`, `log/slog`, `database/sql`, `crypto/hmac`, `testing`) is in the standard library.

### 0.4 Start PostgreSQL with Docker

Create `docker-compose.yml` (we will add the API service later in Phase 10):

```yaml
services:
  db:
    image: postgres:17
    environment:
      POSTGRES_USER: hookflow
      POSTGRES_PASSWORD: hookflow
      POSTGRES_DB: hookflow
    ports:
      - "5432:5432"
    volumes:
      - pgdata:/var/lib/postgresql/data
      - ./migrations:/docker-entrypoint-initdb.d   # runs our .sql files on first start
    healthcheck:
      test: ["CMD-SHELL", "pg_isready -U hookflow"]
      interval: 2s
      timeout: 3s
      retries: 15

volumes:
  pgdata:
```

Don't start it yet — first write the migrations in Phase 2 (or start it and reset later).

### 0.5 `.gitignore` and `.env.example`

`.gitignore`:
```
.env
/bin/
*.exe
.idea/
coverage.out
```

`.env.example`:
```
PORT=8080
DATABASE_URL=postgres://hookflow:hookflow@localhost:5432/hookflow?sslmode=disable
WORKER_COUNT=5
HTTP_TIMEOUT=10s
POLL_INTERVAL=1s
MAX_ATTEMPTS=5
ALLOW_PRIVATE_URLS=true
```

### 0.6 Git

```powershell
git init
git add .
git commit -m "Initial project structure"
```

✅ **Done when:** `go build ./...` runs without errors (it does nothing yet, that's fine).

---

## Phase 1 — Config, database, health check (1.5 hours)

### 1.1 `internal/config/config.go`

Reads settings from environment variables, with defaults so it works without a `.env` file.

```go
package config

import (
	"os"
	"strconv"
	"time"
)

type Config struct {
	Port             string
	DatabaseURL      string
	WorkerCount      int
	HTTPTimeout      time.Duration
	PollInterval     time.Duration
	MaxAttempts      int
	AllowPrivateURLs bool // true only for local development
}

func Load() Config {
	return Config{
		Port:             getEnv("PORT", "8080"),
		DatabaseURL:      getEnv("DATABASE_URL", "postgres://hookflow:hookflow@localhost:5432/hookflow?sslmode=disable"),
		WorkerCount:      getEnvInt("WORKER_COUNT", 5),
		HTTPTimeout:      getEnvDuration("HTTP_TIMEOUT", 10*time.Second),
		PollInterval:     getEnvDuration("POLL_INTERVAL", time.Second),
		MaxAttempts:      getEnvInt("MAX_ATTEMPTS", 5),
		AllowPrivateURLs: getEnv("ALLOW_PRIVATE_URLS", "false") == "true",
	}
}

func getEnv(key, fallback string) string {
	if v, ok := os.LookupEnv(key); ok {
		return v
	}
	return fallback
}

func getEnvInt(key string, fallback int) int {
	if v, err := strconv.Atoi(os.Getenv(key)); err == nil {
		return v
	}
	return fallback
}

func getEnvDuration(key string, fallback time.Duration) time.Duration {
	if v, err := time.ParseDuration(os.Getenv(key)); err == nil {
		return v
	}
	return fallback
}
```

### 1.2 `internal/database/postgres.go`

```go
package database

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	_ "github.com/jackc/pgx/v5/stdlib" // registers the "pgx" driver for database/sql
)

func Connect(ctx context.Context, url string) (*sql.DB, error) {
	db, err := sql.Open("pgx", url)
	if err != nil {
		return nil, fmt.Errorf("open db: %w", err)
	}

	// sql.DB is a POOL of connections, not one connection.
	db.SetMaxOpenConns(20)
	db.SetMaxIdleConns(10)
	db.SetConnMaxLifetime(30 * time.Minute)

	// sql.Open does not actually connect. Ping does.
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("ping db: %w", err)
	}
	return db, nil
}
```

> **Learn:** `%w` wraps an error so callers can use `errors.Is` / `errors.As` on it later.

### 1.3 JSON helpers — `internal/handler/json.go`

You will use these in every handler.

```go
package handler

import (
	"encoding/json"
	"net/http"
)

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(data)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// readJSON limits body size to 1 MB and rejects unknown fields.
func readJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	return dec.Decode(dst)
}
```

### 1.4 Health handler — `internal/handler/health_handler.go`

```go
package handler

import (
	"context"
	"database/sql"
	"net/http"
	"time"
)

func Health(db *sql.DB) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()

		if err := db.PingContext(ctx); err != nil {
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{
				"status": "degraded", "database": "disconnected",
			})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "database": "connected"})
	}
}
```

### 1.5 Router — `internal/router/router.go` (first version)

```go
package router

import (
	"database/sql"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/handler"
)

func New(db *sql.DB) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID)
	r.Use(middleware.Recoverer) // a panic in a handler won't crash the server
	r.Use(middleware.Timeout(30 * time.Second))

	r.Get("/health", handler.Health(db))

	r.Route("/api/v1", func(r chi.Router) {
		// Phase 3, 4, 7 routes go here
	})
	return r
}
```

### 1.6 `cmd/api/main.go` (first version)

```go
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/config"
	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/database"
	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/router"
)

func main() {
	logger := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	slog.SetDefault(logger)

	cfg := config.Load()

	// ctx is cancelled when you press Ctrl+C (or Docker sends SIGTERM).
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	db, err := database.Connect(ctx, cfg.DatabaseURL)
	if err != nil {
		logger.Error("database connection failed", "error", err)
		os.Exit(1)
	}
	defer db.Close()

	srv := &http.Server{
		Addr:              ":" + cfg.Port,
		Handler:           router.New(db),
		ReadHeaderTimeout: 5 * time.Second,
	}

	go func() {
		logger.Info("http server starting", "port", cfg.Port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("http server failed", "error", err)
			stop()
		}
	}()

	<-ctx.Done() // wait here until Ctrl+C
	logger.Info("shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx) // finish in-flight requests, then stop
	logger.Info("stopped")
}
```

✅ **Done when:**
```powershell
docker compose up -d db
go run ./cmd/api
# in another terminal:
curl.exe http://localhost:8080/health
# {"database":"connected","status":"ok"}
```
> Windows note: in PowerShell use `curl.exe`, not `curl` (`curl` is an alias for something else).

---

## Phase 2 — Migrations (create tables) (0.5 hour)

Create these 4 files in `migrations/`. PostgreSQL runs them **in alphabetical order** on first start.

I improved the original schema a little:
- `ON DELETE CASCADE` — so deleting a webhook doesn't crash with a foreign-key error.
- `CHECK` on status — the database rejects typos like `'sucess'`.
- Extra indexes for the queries we actually run.

**`001_create_webhooks.sql`**
```sql
CREATE TABLE webhooks (
    id         UUID PRIMARY KEY,
    name       TEXT NOT NULL,
    url        TEXT NOT NULL,
    secret     TEXT NOT NULL,
    enabled    BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```

**`002_create_events.sql`**
```sql
CREATE TABLE events (
    id         UUID PRIMARY KEY,
    event_type TEXT NOT NULL,
    payload    JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
```

**`003_create_deliveries.sql`**
```sql
CREATE TABLE deliveries (
    id               UUID PRIMARY KEY,
    event_id         UUID NOT NULL REFERENCES events(id) ON DELETE CASCADE,
    webhook_id       UUID NOT NULL REFERENCES webhooks(id) ON DELETE CASCADE,
    status           TEXT NOT NULL DEFAULT 'pending'
                     CHECK (status IN ('pending', 'processing', 'success', 'failed')),
    attempts         INT NOT NULL DEFAULT 0,
    max_attempts     INT NOT NULL DEFAULT 5,
    next_attempt_at  TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    last_status_code INT,
    last_error       TEXT,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    UNIQUE (event_id, webhook_id)
);

CREATE INDEX idx_deliveries_pending ON deliveries (status, next_attempt_at);
CREATE INDEX idx_deliveries_event   ON deliveries (event_id);
```

**`004_create_delivery_attempts.sql`**
```sql
CREATE TABLE delivery_attempts (
    id             UUID PRIMARY KEY,
    delivery_id    UUID NOT NULL REFERENCES deliveries(id) ON DELETE CASCADE,
    attempt_number INT NOT NULL,
    status_code    INT,
    response_body  TEXT,
    error          TEXT,
    duration_ms    BIGINT,
    attempted_at   TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE INDEX idx_attempts_delivery ON delivery_attempts (delivery_id);
```

### Run them

```powershell
docker compose down -v      # -v deletes the old volume so the scripts run again
docker compose up -d db
docker compose exec db psql -U hookflow -c "\dt"
```

> **Important:** `docker-entrypoint-initdb.d` only runs when the database is **empty**.
> If you change a migration, run `docker compose down -v` again (this deletes all data).
> Later improvement: use the `golang-migrate` tool for real up/down migrations.

✅ **Done when:** `\dt` shows 4 tables.

---

## Phase 3 — Webhook CRUD (3 hours)

This phase teaches you the **handler → service → repository** pattern. After this, Phase 4 and 7 are the same pattern again.

### 3.1 Models — `internal/models/webhook.go`

```go
package models

import (
	"time"

	"github.com/google/uuid"
)

type Webhook struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Secret    string    `json:"-"` // "-" = never put in JSON output
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}
```

Also create `event.go`, `delivery.go`, `attempt.go` now (you need them later):

```go
// internal/models/event.go
package models

import (
	"encoding/json"
	"time"

	"github.com/google/uuid"
)

type Event struct {
	ID        uuid.UUID       `json:"id"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"` // keep JSON as raw bytes, don't parse it
	CreatedAt time.Time       `json:"created_at"`
}
```

```go
// internal/models/delivery.go
package models

import (
	"time"

	"github.com/google/uuid"
)

const (
	StatusPending    = "pending"
	StatusProcessing = "processing"
	StatusSuccess    = "success"
	StatusFailed     = "failed"
)

type Delivery struct {
	ID             uuid.UUID `json:"id"`
	EventID        uuid.UUID `json:"event_id"`
	WebhookID      uuid.UUID `json:"webhook_id"`
	Status         string    `json:"status"`
	Attempts       int       `json:"attempts"`
	MaxAttempts    int       `json:"max_attempts"`
	NextAttemptAt  time.Time `json:"next_attempt_at"`
	LastStatusCode *int      `json:"last_status_code"` // pointer = can be NULL
	LastError      *string   `json:"last_error"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// DeliveryJob is everything a worker needs to send one delivery.
type DeliveryJob struct {
	DeliveryID  uuid.UUID
	EventID     uuid.UUID
	WebhookID   uuid.UUID
	Attempt     int // already incremented: first try = 1
	MaxAttempts int
	EventType   string
	Payload     []byte
	URL         string
	Secret      string
}
```

```go
// internal/models/attempt.go
package models

import (
	"time"

	"github.com/google/uuid"
)

type DeliveryAttempt struct {
	ID            uuid.UUID `json:"id"`
	DeliveryID    uuid.UUID `json:"delivery_id"`
	AttemptNumber int       `json:"attempt_number"`
	StatusCode    *int      `json:"status_code"`
	ResponseBody  *string   `json:"response_body"`
	Error         *string   `json:"error"`
	DurationMs    int64     `json:"duration_ms"`
	AttemptedAt   time.Time `json:"attempted_at"`
}
```

> **Learn:** Use a pointer (`*int`, `*string`) when a DB column can be `NULL`. In JSON it becomes `null`.

### 3.2 Repository — `internal/repository/webhook_repository.go`

```go
package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/models"
)

var ErrNotFound = errors.New("not found")

type WebhookRepository struct {
	db *sql.DB
}

func NewWebhookRepository(db *sql.DB) *WebhookRepository {
	return &WebhookRepository{db: db}
}

func (r *WebhookRepository) Create(ctx context.Context, w *models.Webhook) error {
	const q = `
		INSERT INTO webhooks (id, name, url, secret, enabled)
		VALUES ($1, $2, $3, $4, $5)
		RETURNING created_at, updated_at`
	err := r.db.QueryRowContext(ctx, q, w.ID, w.Name, w.URL, w.Secret, w.Enabled).
		Scan(&w.CreatedAt, &w.UpdatedAt)
	if err != nil {
		return fmt.Errorf("insert webhook: %w", err)
	}
	return nil
}

func (r *WebhookRepository) GetByID(ctx context.Context, id uuid.UUID) (*models.Webhook, error) {
	const q = `
		SELECT id, name, url, secret, enabled, created_at, updated_at
		FROM webhooks WHERE id = $1`
	var w models.Webhook
	err := r.db.QueryRowContext(ctx, q, id).
		Scan(&w.ID, &w.Name, &w.URL, &w.Secret, &w.Enabled, &w.CreatedAt, &w.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get webhook: %w", err)
	}
	return &w, nil
}

func (r *WebhookRepository) List(ctx context.Context) ([]models.Webhook, error) {
	const q = `
		SELECT id, name, url, secret, enabled, created_at, updated_at
		FROM webhooks ORDER BY created_at DESC`
	rows, err := r.db.QueryContext(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("list webhooks: %w", err)
	}
	defer rows.Close() // ALWAYS close rows, or you leak connections

	webhooks := []models.Webhook{} // empty slice → JSON [] instead of null
	for rows.Next() {
		var w models.Webhook
		if err := rows.Scan(&w.ID, &w.Name, &w.URL, &w.Secret, &w.Enabled, &w.CreatedAt, &w.UpdatedAt); err != nil {
			return nil, fmt.Errorf("scan webhook: %w", err)
		}
		webhooks = append(webhooks, w)
	}
	return webhooks, rows.Err() // ALWAYS check rows.Err()
}

func (r *WebhookRepository) Update(ctx context.Context, w *models.Webhook) error {
	const q = `
		UPDATE webhooks SET name = $2, url = $3, enabled = $4, updated_at = NOW()
		WHERE id = $1
		RETURNING updated_at`
	err := r.db.QueryRowContext(ctx, q, w.ID, w.Name, w.URL, w.Enabled).Scan(&w.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func (r *WebhookRepository) Delete(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `DELETE FROM webhooks WHERE id = $1`, id)
	if err != nil {
		return fmt.Errorf("delete webhook: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}
```

> **Learn:** Always use `$1, $2` placeholders. **Never** build SQL with `fmt.Sprintf` + user input (SQL injection).

### 3.3 Service — `internal/service/webhook_service.go`

```go
package service

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/models"
	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/repository"
)

var ErrValidation = errors.New("validation error")

type WebhookService struct {
	repo             *repository.WebhookRepository
	allowPrivateURLs bool
}

func NewWebhookService(repo *repository.WebhookRepository, allowPrivateURLs bool) *WebhookService {
	return &WebhookService{repo: repo, allowPrivateURLs: allowPrivateURLs}
}

func (s *WebhookService) Create(ctx context.Context, name, rawURL string) (*models.Webhook, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrValidation)
	}
	if err := ValidateWebhookURL(rawURL, s.allowPrivateURLs); err != nil {
		return nil, err
	}

	secret, err := generateSecret()
	if err != nil {
		return nil, err
	}

	w := &models.Webhook{
		ID:      uuid.New(),
		Name:    name,
		URL:     rawURL,
		Secret:  secret,
		Enabled: true,
	}
	if err := s.repo.Create(ctx, w); err != nil {
		return nil, err
	}
	return w, nil
}

func (s *WebhookService) Get(ctx context.Context, id uuid.UUID) (*models.Webhook, error) {
	return s.repo.GetByID(ctx, id)
}

func (s *WebhookService) List(ctx context.Context) ([]models.Webhook, error) {
	return s.repo.List(ctx)
}

func (s *WebhookService) Update(ctx context.Context, id uuid.UUID, name, rawURL string, enabled bool) (*models.Webhook, error) {
	w, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrValidation)
	}
	if err := ValidateWebhookURL(rawURL, s.allowPrivateURLs); err != nil {
		return nil, err
	}
	w.Name, w.URL, w.Enabled = name, rawURL, enabled
	if err := s.repo.Update(ctx, w); err != nil {
		return nil, err
	}
	return w, nil
}

func (s *WebhookService) Delete(ctx context.Context, id uuid.UUID) error {
	return s.repo.Delete(ctx, id)
}

// The secret is generated on the SERVER, never taken from the user.
func generateSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil { // crypto/rand, NOT math/rand
		return "", err
	}
	return "whsec_" + hex.EncodeToString(b), nil
}
```

`ValidateWebhookURL` is written in Phase 8. For now, create a simple version in
`internal/service/validation.go`:

```go
package service

import (
	"fmt"
	"net/url"
)

func ValidateWebhookURL(raw string, allowPrivate bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%w: url is invalid", ErrValidation)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: url must start with http:// or https://", ErrValidation)
	}
	return nil
}
```

### 3.4 Error mapping — add to `internal/handler/json.go`

One place that turns service errors into HTTP status codes:

```go
// add imports: "errors", "log/slog", repository and service packages

func handleServiceError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrValidation):
		writeError(w, http.StatusBadRequest, err.Error())
	case errors.Is(err, repository.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, service.ErrConflict):
		writeError(w, http.StatusConflict, err.Error())
	default:
		slog.Error("internal error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal server error") // never leak DB errors
	}
}
```

(Add `var ErrConflict = errors.New("conflict")` next to `ErrValidation` — used in Phase 7.)

### 3.5 Handler — `internal/handler/webhook_handler.go`

```go
package handler

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/service"
)

type WebhookHandler struct {
	svc *service.WebhookService
}

func NewWebhookHandler(svc *service.WebhookService) *WebhookHandler {
	return &WebhookHandler{svc: svc}
}

type webhookRequest struct {
	Name    string `json:"name"`
	URL     string `json:"url"`
	Enabled *bool  `json:"enabled"` // pointer so we know if it was sent
}

// Only the create response includes the secret. The receiver needs it to verify signatures.
type createWebhookResponse struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Secret    string    `json:"secret"`
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
}

func (h *WebhookHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req webhookRequest
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	hook, err := h.svc.Create(r.Context(), req.Name, req.URL)
	if err != nil {
		handleServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, createWebhookResponse{
		ID: hook.ID, Name: hook.Name, URL: hook.URL, Secret: hook.Secret,
		Enabled: hook.Enabled, CreatedAt: hook.CreatedAt,
	})
}

func (h *WebhookHandler) List(w http.ResponseWriter, r *http.Request) {
	hooks, err := h.svc.List(r.Context())
	if err != nil {
		handleServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, hooks)
}

func (h *WebhookHandler) Get(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	hook, err := h.svc.Get(r.Context(), id)
	if err != nil {
		handleServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, hook)
}

func (h *WebhookHandler) Update(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	var req webhookRequest
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	hook, err := h.svc.Update(r.Context(), id, req.Name, req.URL, enabled)
	if err != nil {
		handleServiceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, hook)
}

func (h *WebhookHandler) Delete(w http.ResponseWriter, r *http.Request) {
	id, ok := parseID(w, r)
	if !ok {
		return
	}
	if err := h.svc.Delete(r.Context(), id); err != nil {
		handleServiceError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent) // 204
}

// parseID reads {id} from the URL. Put it in json.go so every handler can use it.
func parseID(w http.ResponseWriter, r *http.Request) (uuid.UUID, bool) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid id")
		return uuid.Nil, false
	}
	return id, true
}
```

### 3.6 Wire it up

In `router.go`, change `New` to accept handlers:

```go
func New(db *sql.DB, wh *handler.WebhookHandler) http.Handler {
	// ... middleware, /health ...
	r.Route("/api/v1", func(r chi.Router) {
		r.Route("/webhooks", func(r chi.Router) {
			r.Post("/", wh.Create)
			r.Get("/", wh.List)
			r.Get("/{id}", wh.Get)
			r.Put("/{id}", wh.Update)
			r.Delete("/{id}", wh.Delete)
		})
	})
	return r
}
```

In `main.go`, after connecting to the DB (this is called **dependency injection** — you build
objects and pass them in, instead of using global variables):

```go
webhookRepo := repository.NewWebhookRepository(db)
webhookSvc := service.NewWebhookService(webhookRepo, cfg.AllowPrivateURLs)
webhookHandler := handler.NewWebhookHandler(webhookSvc)

srv := &http.Server{
	Addr:    ":" + cfg.Port,
	Handler: router.New(db, webhookHandler),
	// ...
}
```

✅ **Done when:** you can create, list, get, update, and delete webhooks (use `requests.http` below).
Also check: invalid UUID → 400, unknown UUID → 404, empty name → 400.

---

## Phase 4 — Events and creating deliveries (2 hours)

Same pattern as Phase 3. The interesting part is the **transaction**.

### 4.1 Why a transaction?

Creating an event = 2 steps: insert event + insert deliveries.
If the app crashes between them, you have an event with no deliveries — it is lost silently.
A transaction means: **both happen, or neither happens.**

### 4.2 Repository — `internal/repository/event_repository.go`

```go
package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/models"
)

type EventRepository struct {
	db *sql.DB
}

func NewEventRepository(db *sql.DB) *EventRepository {
	return &EventRepository{db: db}
}

// CreateWithDeliveries inserts the event and one delivery per enabled webhook, atomically.
// Returns how many deliveries were created.
func (r *EventRepository) CreateWithDeliveries(ctx context.Context, e *models.Event, maxAttempts int) (int, error) {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback() // does nothing if Commit already succeeded

	err = tx.QueryRowContext(ctx,
		`INSERT INTO events (id, event_type, payload) VALUES ($1, $2, $3) RETURNING created_at`,
		e.ID, e.EventType, string(e.Payload),
	).Scan(&e.CreatedAt)
	if err != nil {
		return 0, fmt.Errorf("insert event: %w", err)
	}

	// One INSERT ... SELECT creates a delivery for every enabled webhook.
	res, err := tx.ExecContext(ctx, `
		INSERT INTO deliveries (id, event_id, webhook_id, max_attempts)
		SELECT gen_random_uuid(), $1, id, $2
		FROM webhooks
		WHERE enabled = TRUE`,
		e.ID, maxAttempts,
	)
	if err != nil {
		return 0, fmt.Errorf("insert deliveries: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}

	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit: %w", err)
	}
	return int(n), nil
}

func (r *EventRepository) GetByID(ctx context.Context, id uuid.UUID) (*models.Event, error) {
	var e models.Event
	var payload []byte
	err := r.db.QueryRowContext(ctx,
		`SELECT id, event_type, payload, created_at FROM events WHERE id = $1`, id,
	).Scan(&e.ID, &e.EventType, &payload, &e.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("get event: %w", err)
	}
	e.Payload = payload
	return &e, nil
}

// List: write it yourself, like WebhookRepository.List.
// Add LIMIT/OFFSET: SELECT ... ORDER BY created_at DESC LIMIT $1 OFFSET $2
```

> **Learn:** Scan JSONB into a `[]byte` variable first, then assign to `json.RawMessage`.

### 4.3 Service — `internal/service/event_service.go`

```go
type EventService struct {
	repo        *repository.EventRepository
	maxAttempts int
}

func (s *EventService) Create(ctx context.Context, eventType string, payload json.RawMessage) (*models.Event, int, error) {
	eventType = strings.TrimSpace(eventType)
	if eventType == "" {
		return nil, 0, fmt.Errorf("%w: event_type is required", ErrValidation)
	}
	if len(payload) == 0 || !json.Valid(payload) {
		return nil, 0, fmt.Errorf("%w: payload must be valid JSON", ErrValidation)
	}

	e := &models.Event{ID: uuid.New(), EventType: eventType, Payload: payload}
	n, err := s.repo.CreateWithDeliveries(ctx, e, s.maxAttempts)
	if err != nil {
		return nil, 0, err
	}
	slog.Info("event created", "event_id", e.ID, "event_type", e.EventType, "deliveries", n)
	return e, n, nil
}
```

### 4.4 Handler — `POST /events` returns **202**

```go
type createEventRequest struct {
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

func (h *EventHandler) Create(w http.ResponseWriter, r *http.Request) {
	var req createEventRequest
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
		return
	}
	e, n, err := h.svc.Create(r.Context(), req.EventType, req.Payload)
	if err != nil {
		handleServiceError(w, err)
		return
	}
	// 202 Accepted = "I saved it, I will process it later"
	writeJSON(w, http.StatusAccepted, map[string]any{
		"id":                 e.ID,
		"event_type":         e.EventType,
		"status":             "accepted",
		"deliveries_created": n,
	})
}
```

Also write: `GET /events`, `GET /events/{id}`, `GET /events/{id}/deliveries`
(the last one: `SELECT ... FROM deliveries WHERE event_id = $1` — put it in `DeliveryRepository`).

✅ **Done when:** creating an event returns 202, and
`docker compose exec db psql -U hookflow -c "select status, attempts from deliveries"` shows `pending` rows.
Nothing sends them yet — that's Phase 5.

---

## Phase 5 — Worker pool (3 hours)

**This is the heart of the project and the best interview topic.** Go slow here.

### 5.1 The problem

You start 5 workers (goroutines). All 5 ask the DB: *"give me a pending delivery"*.
Without protection, **all 5 get the same row** and the customer receives the webhook 5 times.

### 5.2 The solution: `FOR UPDATE SKIP LOCKED`

- `FOR UPDATE` → "lock this row, it's mine".
- `SKIP LOCKED` → "if a row is already locked by someone else, **skip it** and give me the next one"
  (instead of waiting).

We do the **select and the update in one SQL statement**. One statement is automatically one
transaction, so it is atomic. We also join the event and webhook to get everything in one query.

### 5.3 `internal/repository/delivery_repository.go` — Claim

```go
package repository

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/models"
)

type DeliveryRepository struct {
	db *sql.DB
}

func NewDeliveryRepository(db *sql.DB) *DeliveryRepository {
	return &DeliveryRepository{db: db}
}

const claimQuery = `
WITH next AS (
    SELECT id
    FROM deliveries
    WHERE status = 'pending' AND next_attempt_at <= NOW()
    ORDER BY next_attempt_at
    LIMIT 1
    FOR UPDATE SKIP LOCKED
),
claimed AS (
    UPDATE deliveries d
    SET status = 'processing', attempts = d.attempts + 1, updated_at = NOW()
    FROM next
    WHERE d.id = next.id
    RETURNING d.id, d.event_id, d.webhook_id, d.attempts, d.max_attempts
)
SELECT c.id, c.event_id, c.webhook_id, c.attempts, c.max_attempts,
       e.event_type, e.payload, w.url, w.secret
FROM claimed c
JOIN events   e ON e.id = c.event_id
JOIN webhooks w ON w.id = c.webhook_id`

// ClaimNext returns (nil, nil) when there is no work.
func (r *DeliveryRepository) ClaimNext(ctx context.Context) (*models.DeliveryJob, error) {
	var j models.DeliveryJob
	err := r.db.QueryRowContext(ctx, claimQuery).Scan(
		&j.DeliveryID, &j.EventID, &j.WebhookID, &j.Attempt, &j.MaxAttempts,
		&j.EventType, &j.Payload, &j.URL, &j.Secret,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("claim delivery: %w", err)
	}
	return &j, nil
}
```

### 5.4 Saving the result — same file

After sending, save the attempt **and** update the delivery in one transaction.

```go
type AttemptResult struct {
	DeliveryID    uuid.UUID
	AttemptNumber int
	StatusCode    *int   // nil if no HTTP response (timeout, connection refused)
	ResponseBody  string
	Error         string
	DurationMs    int64
	NewStatus     string    // success, pending (retry), failed
	NextAttemptAt time.Time // only matters when NewStatus == pending
}

func (r *DeliveryRepository) SaveResult(ctx context.Context, res AttemptResult) error {
	tx, err := r.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	_, err = tx.ExecContext(ctx, `
		INSERT INTO delivery_attempts
			(id, delivery_id, attempt_number, status_code, response_body, error, duration_ms)
		VALUES ($1, $2, $3, $4, NULLIF($5, ''), NULLIF($6, ''), $7)`,
		uuid.New(), res.DeliveryID, res.AttemptNumber, res.StatusCode,
		res.ResponseBody, res.Error, res.DurationMs,
	)
	if err != nil {
		return fmt.Errorf("insert attempt: %w", err)
	}

	_, err = tx.ExecContext(ctx, `
		UPDATE deliveries
		SET status = $2, last_status_code = $3, last_error = NULLIF($4, ''),
		    next_attempt_at = $5, updated_at = NOW()
		WHERE id = $1`,
		res.DeliveryID, res.NewStatus, res.StatusCode, res.Error, res.NextAttemptAt,
	)
	if err != nil {
		return fmt.Errorf("update delivery: %w", err)
	}
	return tx.Commit()
}

// RecoverStuck: if the app crashed while a delivery was "processing", it stays stuck forever.
// Call this once at startup to put those back to "pending".
func (r *DeliveryRepository) RecoverStuck(ctx context.Context, olderThan time.Duration) (int64, error) {
	res, err := r.db.ExecContext(ctx, `
		UPDATE deliveries
		SET status = 'pending', next_attempt_at = NOW(), updated_at = NOW()
		WHERE status = 'processing' AND updated_at < NOW() - make_interval(secs => $1)`,
		olderThan.Seconds(),
	)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
```

### 5.5 The pool — `internal/worker/pool.go`

```go
package worker

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/repository"
)

type Pool struct {
	workerCount  int
	pollInterval time.Duration
	repo         *repository.DeliveryRepository
	processor    *DeliveryProcessor
	logger       *slog.Logger
}

func NewPool(count int, poll time.Duration, repo *repository.DeliveryRepository,
	processor *DeliveryProcessor, logger *slog.Logger) *Pool {
	return &Pool{workerCount: count, pollInterval: poll, repo: repo, processor: processor, logger: logger}
}

// Start blocks until ctx is cancelled AND all workers have finished their current job.
func (p *Pool) Start(ctx context.Context) {
	var wg sync.WaitGroup
	for i := 1; i <= p.workerCount; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			p.runWorker(ctx, id)
		}(i)
	}
	wg.Wait()
	p.logger.Info("all workers stopped")
}

func (p *Pool) runWorker(ctx context.Context, id int) {
	log := p.logger.With("worker_id", id)
	log.Info("worker started")

	for {
		if ctx.Err() != nil { // shutdown requested
			log.Info("worker stopping")
			return
		}

		job, err := p.repo.ClaimNext(ctx)
		if err != nil {
			if ctx.Err() == nil {
				log.Error("claim failed", "error", err)
			}
			sleep(ctx, p.pollInterval)
			continue
		}
		if job == nil { // no work right now
			sleep(ctx, p.pollInterval)
			continue
		}

		// Once we claimed a job, finish it even if shutdown starts.
		// WithoutCancel keeps the values but ignores cancellation.
		p.processor.Process(context.WithoutCancel(ctx), job)
	}
}

// sleep waits for d, but wakes up immediately on shutdown.
func sleep(ctx context.Context, d time.Duration) {
	select {
	case <-ctx.Done():
	case <-time.After(d):
	}
}
```

> **Learn:**
> - `go func(){...}()` starts a goroutine.
> - `sync.WaitGroup` = a counter. `Add(1)` when starting, `Done()` when finished, `Wait()` blocks until 0.
> - `select` waits on several channels and runs whichever is ready first.
> - `ctx.Done()` is a channel that closes on shutdown.

### 5.6 Start the pool in `main.go`

```go
deliveryRepo := repository.NewDeliveryRepository(db)

if n, err := deliveryRepo.RecoverStuck(ctx, 5*time.Minute); err == nil && n > 0 {
	logger.Warn("recovered stuck deliveries", "count", n)
}

sender := worker.NewSender(cfg.HTTPTimeout)
processor := worker.NewDeliveryProcessor(deliveryRepo, sender, service.DefaultRetrySchedule, logger)
pool := worker.NewPool(cfg.WorkerCount, cfg.PollInterval, deliveryRepo, processor, logger)

workersDone := make(chan struct{})
go func() {
	pool.Start(ctx)
	close(workersDone)
}()

// ... start http server, wait for <-ctx.Done(), srv.Shutdown(...) ...

<-workersDone // wait for workers to finish their current job
logger.Info("stopped")
```

✅ **Done when:** (after Phase 6) pending deliveries turn into `success`. Logs show different `worker_id`s.

---

## Phase 6 — Sending webhooks and retry logic (2.5 hours)

### 6.1 Retry rules — `internal/service/retry_service.go`

Pure functions, no DB, no HTTP → **very easy to test**. Write the test right after.

```go
package service

import "time"

var DefaultRetrySchedule = []time.Duration{
	1 * time.Second,
	5 * time.Second,
	15 * time.Second,
	30 * time.Second,
	60 * time.Second,
}

type Decision int

const (
	DecisionSuccess Decision = iota
	DecisionRetry
	DecisionGiveUp
)

// Decide looks at the result of ONE attempt.
// err != nil means we never got an HTTP response (timeout, connection refused, DNS error).
func Decide(statusCode int, err error) Decision {
	if err != nil {
		return DecisionRetry
	}
	switch {
	case statusCode >= 200 && statusCode <= 299:
		return DecisionSuccess
	case statusCode == 408 || statusCode == 429:
		return DecisionRetry
	case statusCode >= 500:
		return DecisionRetry
	default: // other 4xx, and 3xx (we don't follow redirects)
		return DecisionGiveUp
	}
}

// RetryDelay: failedAttempt is 1-based. First failure (1) → schedule[0] = 1s.
// After the end of the schedule, keep using the last value.
func RetryDelay(failedAttempt int, schedule []time.Duration) time.Duration {
	i := failedAttempt - 1
	if i < 0 {
		i = 0
	}
	if i >= len(schedule) {
		i = len(schedule) - 1
	}
	return schedule[i]
}
```

| Attempt # that failed | Wait before next try |
|---|---|
| 1 | 1s |
| 2 | 5s |
| 3 | 15s |
| 4 | 30s |
| 5 (= max_attempts) | no retry → `failed` |

### 6.2 Signing — `internal/service/signature.go`

```go
package service

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// Sign returns "sha256=<hex>" of HMAC(secret, timestamp + "." + body).
// Including the timestamp stops attackers from replaying old requests.
func Sign(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp))
	mac.Write([]byte("."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

// Verify is what the RECEIVER does. hmac.Equal compares in constant time (safe against timing attacks).
func Verify(secret, timestamp string, body []byte, signature string) bool {
	expected := Sign(secret, timestamp, body)
	return hmac.Equal([]byte(expected), []byte(signature))
}
```

### 6.3 Sender — `internal/worker/sender.go`

```go
package worker

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/models"
	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/service"
)

type Sender struct {
	client *http.Client
}

func NewSender(timeout time.Duration) *Sender {
	return &Sender{
		client: &http.Client{
			Timeout: timeout, // whole request must finish in this time
			// Don't follow redirects (security: a redirect could point to an internal server).
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
}

type SendResult struct {
	StatusCode int
	Body       string
	Duration   time.Duration
	RetryAfter time.Duration
	Err        error
}

func (s *Sender) Send(ctx context.Context, job *models.DeliveryJob) SendResult {
	ts := strconv.FormatInt(time.Now().Unix(), 10)

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, job.URL, bytes.NewReader(job.Payload))
	if err != nil {
		return SendResult{Err: err}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "HookFlow/1.0")
	req.Header.Set("X-HookFlow-Event", job.EventType)
	req.Header.Set("X-HookFlow-Event-ID", job.EventID.String())
	req.Header.Set("X-HookFlow-Delivery-ID", job.DeliveryID.String())
	req.Header.Set("X-HookFlow-Timestamp", ts)
	req.Header.Set("X-HookFlow-Signature", service.Sign(job.Secret, ts, job.Payload))

	start := time.Now()
	resp, err := s.client.Do(req)
	dur := time.Since(start)
	if err != nil {
		return SendResult{Duration: dur, Err: err}
	}
	defer resp.Body.Close()

	// Read at most 4 KB of the response. A huge response must not eat our memory.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))

	return SendResult{
		StatusCode: resp.StatusCode,
		Body:       string(body),
		Duration:   dur,
		RetryAfter: parseRetryAfter(resp.Header.Get("Retry-After")),
	}
}

// parseRetryAfter handles the "seconds" form, e.g. "Retry-After: 30". Capped at 5 minutes.
func parseRetryAfter(v string) time.Duration {
	secs, err := strconv.Atoi(v)
	if err != nil || secs <= 0 {
		return 0
	}
	d := time.Duration(secs) * time.Second
	if d > 5*time.Minute {
		d = 5 * time.Minute
	}
	return d
}
```

### 6.4 Processor — `internal/worker/delivery_worker.go`

Connects everything: send → decide → save.

```go
package worker

import (
	"context"
	"log/slog"
	"strconv"
	"time"

	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/models"
	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/repository"
	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/service"
)

type DeliveryProcessor struct {
	repo     *repository.DeliveryRepository
	sender   *Sender
	schedule []time.Duration
	logger   *slog.Logger
}

func NewDeliveryProcessor(repo *repository.DeliveryRepository, sender *Sender,
	schedule []time.Duration, logger *slog.Logger) *DeliveryProcessor {
	return &DeliveryProcessor{repo: repo, sender: sender, schedule: schedule, logger: logger}
}

func (p *DeliveryProcessor) Process(ctx context.Context, job *models.DeliveryJob) {
	log := p.logger.With(
		"delivery_id", job.DeliveryID,
		"event_id", job.EventID,
		"webhook_id", job.WebhookID,
		"attempt", job.Attempt,
	)

	res := p.sender.Send(ctx, job)

	result := repository.AttemptResult{
		DeliveryID:    job.DeliveryID,
		AttemptNumber: job.Attempt,
		ResponseBody:  res.Body,
		DurationMs:    res.Duration.Milliseconds(),
		NextAttemptAt: time.Now(),
	}
	if res.Err != nil {
		result.Error = res.Err.Error()
	} else {
		code := res.StatusCode
		result.StatusCode = &code
		if code < 200 || code > 299 {
			result.Error = "unexpected status " + strconv.Itoa(code)
		}
	}

	switch service.Decide(res.StatusCode, res.Err) {
	case service.DecisionSuccess:
		result.NewStatus = models.StatusSuccess

	case service.DecisionRetry:
		if job.Attempt >= job.MaxAttempts {
			result.NewStatus = models.StatusFailed
			break
		}
		delay := service.RetryDelay(job.Attempt, p.schedule)
		if res.RetryAfter > delay { // honor Retry-After from 429
			delay = res.RetryAfter
		}
		result.NewStatus = models.StatusPending
		result.NextAttemptAt = time.Now().Add(delay)

	case service.DecisionGiveUp:
		result.NewStatus = models.StatusFailed
	}

	if err := p.repo.SaveResult(ctx, result); err != nil {
		log.Error("failed to save attempt result", "error", err)
		return
	}

	log.Info("delivery attempt finished",
		"result", result.NewStatus,
		"status_code", res.StatusCode,
		"duration_ms", result.DurationMs,
		"error", result.Error,
	)
}
```

Your logs will look like this — every line has the IDs, so you can follow one delivery:

```json
{"time":"...","level":"INFO","msg":"delivery attempt finished","worker_id":2,"delivery_id":"7c1...","event_id":"a9e...","attempt":1,"result":"pending","status_code":500,"duration_ms":12}
```

✅ **Done when:** using the [test receiver](#test-receiver-fake-customer-server):
- `/ok` → success after 1 attempt
- `/flaky` → success after 3 attempts (you see attempts 1, 2 fail in logs)
- `/fail` → failed after 5 attempts (takes ~51 seconds: 1+5+15+30)
- `/bad` → failed after 1 attempt (400 is permanent)
- `/slow` → timeout errors, retries

---

## Phase 7 — Delivery API and manual retry (1.5 hours)

### Endpoints

| Method | URL | SQL idea |
|---|---|---|
| GET | `/deliveries?status=failed&limit=50&offset=0` | `WHERE ($1 = '' OR status = $1) ORDER BY created_at DESC LIMIT $2 OFFSET $3` |
| GET | `/deliveries/{id}` | `WHERE id = $1` |
| GET | `/deliveries/{id}/attempts` | `SELECT ... FROM delivery_attempts WHERE delivery_id = $1 ORDER BY attempt_number` |
| POST | `/deliveries/{id}/retry` | see below |

### Manual retry

Only a `failed` delivery can be retried. We give it **one more attempt** and keep the attempt
numbers growing (so history stays clear: attempt 6, 7, ...).

```go
func (r *DeliveryRepository) Retry(ctx context.Context, id uuid.UUID) error {
	res, err := r.db.ExecContext(ctx, `
		UPDATE deliveries
		SET status = 'pending', next_attempt_at = NOW(),
		    max_attempts = attempts + 1, updated_at = NOW()
		WHERE id = $1 AND status = 'failed'`, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Either it doesn't exist (404) or it is not failed (409). Check which:
		if _, err := r.GetByID(ctx, id); err != nil {
			return err // ErrNotFound
		}
		return ErrNotRetryable // define: var ErrNotRetryable = errors.New("only failed deliveries can be retried")
	}
	return nil
}
```

In the service, convert `repository.ErrNotRetryable` to `fmt.Errorf("%w: ...", ErrConflict)` → HTTP **409 Conflict**.
Return **202** on success.

✅ **Done when:** a delivery that failed against `/fail` can be retried; after you change the webhook
URL to `/ok` and retry, it becomes `success`.

---

## Phase 8 — Security (1.5 hours)

Pick these 3. They are small but show you think about security.

### 8.1 HMAC signatures ✅ (already done in Phase 6)

Receivers verify `X-HookFlow-Signature` using the secret they got at webhook creation.
Explain in README how a receiver verifies (show the `Verify` function).

### 8.2 SSRF protection (block internal URLs)

**SSRF** = someone registers `http://169.254.169.254/...` (cloud metadata) or `http://localhost:5432`
and makes **your server** attack your own network. Block private IPs.

Replace `ValidateWebhookURL` in `internal/service/validation.go`:

```go
package service

import (
	"fmt"
	"net"
	"net/url"
)

func ValidateWebhookURL(raw string, allowPrivate bool) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return fmt.Errorf("%w: url is invalid", ErrValidation)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%w: url must use http or https", ErrValidation)
	}
	if allowPrivate { // local development: allow localhost
		return nil
	}

	ips, err := net.LookupIP(u.Hostname())
	if err != nil {
		return fmt.Errorf("%w: cannot resolve host", ErrValidation)
	}
	for _, ip := range ips {
		if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() ||
			ip.IsLinkLocalMulticast() || ip.IsUnspecified() {
			return fmt.Errorf("%w: url points to a private or internal address", ErrValidation)
		}
	}
	return nil
}
```

> **Limitation (mention in README):** DNS can change after registration ("DNS rebinding"). The full
> fix is checking the IP at connect time with a custom `net.Dialer` `Control` function. Good "future work" item.

Set `ALLOW_PRIVATE_URLS=true` while developing with the local test receiver.

### 8.3 Limits

- Request body max 1 MB → already done in `readJSON` with `http.MaxBytesReader`.
- Response body read max 4 KB → already done in the sender with `io.LimitReader`.
- HTTP client timeout → already done.
- Never return the webhook secret except on create → done with `json:"-"`.

✅ **Done when:** with `ALLOW_PRIVATE_URLS=false`, creating a webhook with `http://localhost:9000` returns 400.

---

## Phase 9 — Tests (2.5 hours)

### 9.1 Unit tests — `internal/service/retry_service_test.go`

```go
package service

import (
	"errors"
	"testing"
	"time"
)

func TestDecide(t *testing.T) {
	tests := []struct {
		name   string
		status int
		err    error
		want   Decision
	}{
		{"200 ok", 200, nil, DecisionSuccess},
		{"201 created", 201, nil, DecisionSuccess},
		{"500 server error", 500, nil, DecisionRetry},
		{"503 unavailable", 503, nil, DecisionRetry},
		{"429 too many", 429, nil, DecisionRetry},
		{"408 timeout", 408, nil, DecisionRetry},
		{"400 bad request", 400, nil, DecisionGiveUp},
		{"404 not found", 404, nil, DecisionGiveUp},
		{"network error", 0, errors.New("connection refused"), DecisionRetry},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Decide(tt.status, tt.err); got != tt.want {
				t.Errorf("Decide(%d, %v) = %v, want %v", tt.status, tt.err, got, tt.want)
			}
		})
	}
}

func TestRetryDelay(t *testing.T) {
	tests := []struct {
		attempt int
		want    time.Duration
	}{
		{1, 1 * time.Second},
		{2, 5 * time.Second},
		{3, 15 * time.Second},
		{5, 60 * time.Second},
		{99, 60 * time.Second}, // beyond schedule → last value
	}
	for _, tt := range tests {
		if got := RetryDelay(tt.attempt, DefaultRetrySchedule); got != tt.want {
			t.Errorf("RetryDelay(%d) = %v, want %v", tt.attempt, got, tt.want)
		}
	}
}
```

Also write: `TestSignAndVerify`, `TestValidateWebhookURL` (ftp:// → error, empty → error, `http://127.0.0.1` with allowPrivate=false → error).

### 9.2 HTTP tests with `httptest` — `internal/worker/sender_test.go`

`httptest.NewServer` starts a **real HTTP server on a random port** inside your test. Perfect fake receiver.

```go
package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/models"
	"github.com/YOUR_GITHUB_USERNAME/hookflow/internal/service"
)

func newJob(url string) *models.DeliveryJob {
	return &models.DeliveryJob{
		DeliveryID: uuid.New(), EventID: uuid.New(), Attempt: 1, MaxAttempts: 5,
		EventType: "order.created", Payload: []byte(`{"order_id":"1"}`),
		URL: url, Secret: "test-secret",
	}
}

func TestSender_StatusCodes(t *testing.T) {
	cases := []struct {
		status int
		want   service.Decision
	}{
		{200, service.DecisionSuccess},
		{201, service.DecisionSuccess},
		{500, service.DecisionRetry},
		{429, service.DecisionRetry},
		{400, service.DecisionGiveUp},
	}
	for _, c := range cases {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(c.status)
		}))
		res := NewSender(time.Second).Send(context.Background(), newJob(srv.URL))
		srv.Close()

		if got := service.Decide(res.StatusCode, res.Err); got != c.want {
			t.Errorf("status %d: got decision %v, want %v", c.status, got, c.want)
		}
	}
}

func TestSender_Timeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-time.After(2 * time.Second):
		case <-r.Context().Done(): // stop when client gives up
		}
	}))
	defer srv.Close()

	res := NewSender(100 * time.Millisecond).Send(context.Background(), newJob(srv.URL))
	if res.Err == nil {
		t.Fatal("expected timeout error, got nil")
	}
	if service.Decide(res.StatusCode, res.Err) != service.DecisionRetry {
		t.Error("timeout should be retried")
	}
}

func TestSender_Unreachable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close() // now nothing listens on that port

	res := NewSender(time.Second).Send(context.Background(), newJob(url))
	if res.Err == nil {
		t.Fatal("expected connection error")
	}
}

func TestSender_SendsValidSignature(t *testing.T) {
	var ok bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body := make([]byte, r.ContentLength)
		_, _ = r.Body.Read(body)
		ok = service.Verify("test-secret", r.Header.Get("X-HookFlow-Timestamp"), body,
			r.Header.Get("X-HookFlow-Signature"))
	}))
	defer srv.Close()

	NewSender(time.Second).Send(context.Background(), newJob(srv.URL))
	if !ok {
		t.Error("signature did not verify")
	}
}
```

### 9.3 Integration tests (real PostgreSQL)

Put them in `tests/integration/`. Skip them when no test DB is set, so `go test ./...` still works anywhere:

```go
func testDB(t *testing.T) *sql.DB {
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set")
	}
	db, err := database.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	// Clean tables before each test
	_, _ = db.Exec(`TRUNCATE webhooks, events, deliveries, delivery_attempts CASCADE`)
	t.Cleanup(func() { db.Close() })
	return db
}
```

**Tests to write:**

1. **Webhook CRUD** — create, get, update, delete, get → ErrNotFound.
2. **Event creates deliveries** — 2 enabled webhooks + 1 disabled → event creates exactly 2 deliveries.
3. **⭐ Concurrency test (the impressive one):**
   - Create 1 webhook pointing to an `httptest` server that counts requests per `X-HookFlow-Delivery-ID`
     (use a `map[string]int` protected by a `sync.Mutex`).
   - Create 50 events → 50 deliveries.
   - Start a pool with 10 workers, wait until all deliveries are `success` (poll the DB, max 10s).
   - Assert: 50 different delivery IDs, **each received exactly once**.
   - This proves `SKIP LOCKED` works.
4. **Retry history** — receiver returns 500 twice then 200 → 3 rows in `delivery_attempts`.
   (Use a short schedule like `[]time.Duration{10*time.Millisecond}` in tests so they're fast.)
5. **Manual retry** — failed delivery → retry → pending; success delivery → retry → 409.

### 9.4 Run tests

```powershell
go test ./...
go test -cover ./...
go test -race ./...
```

> **Windows note:** `-race` needs CGO and a C compiler (gcc). If it fails on Windows, run it in Docker:
> `docker run --rm -v ${PWD}:/app -w /app golang:1.27 go test -race ./...`
> or let GitHub Actions run it (Linux has it working out of the box).

### 9.5 GitHub Actions (stretch) — `.github/workflows/ci.yml`

```yaml
name: CI
on: [push, pull_request]
jobs:
  test:
    runs-on: ubuntu-latest
    services:
      postgres:
        image: postgres:17
        env:
          POSTGRES_USER: hookflow
          POSTGRES_PASSWORD: hookflow
          POSTGRES_DB: hookflow
        ports: ["5432:5432"]
        options: >-
          --health-cmd "pg_isready -U hookflow" --health-interval 2s --health-retries 15
    env:
      TEST_DATABASE_URL: postgres://hookflow:hookflow@localhost:5432/hookflow?sslmode=disable
    steps:
      - uses: actions/checkout@v4
      - uses: actions/setup-go@v5
        with:
          go-version-file: go.mod
      - name: Run migrations
        run: for f in migrations/*.sql; do psql "$TEST_DATABASE_URL" -f "$f"; done
      - run: go vet ./...
      - run: go test -race -cover ./...
```

---

## Phase 10 — Docker, Makefile, README (1 hour)

### `Dockerfile`

```dockerfile
# ---- build stage ----
FROM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
RUN CGO_ENABLED=0 go build -o /out/hookflow ./cmd/api

# ---- run stage (tiny image, no shell, non-root) ----
FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/hookflow /hookflow
EXPOSE 8080
ENTRYPOINT ["/hookflow"]
```

### Add the API to `docker-compose.yml`

```yaml
services:
  db:
    # ... same as before ...

  api:
    build: .
    environment:
      DATABASE_URL: postgres://hookflow:hookflow@db:5432/hookflow?sslmode=disable
      WORKER_COUNT: 5
      ALLOW_PRIVATE_URLS: "true"
    ports:
      - "8080:8080"
    depends_on:
      db:
        condition: service_healthy

volumes:
  pgdata:
```

> Inside Docker, the database host is `db` (the service name), **not** `localhost`.
> To reach the test receiver running on your Windows machine from inside Docker, use
> `http://host.docker.internal:9000/ok` as the webhook URL.

### `Makefile`

```makefile
.PHONY: run receiver db up down test race

run:
	go run ./cmd/api

receiver:
	go run ./cmd/receiver

db:
	docker compose up -d db

up:
	docker compose up --build

down:
	docker compose down

test:
	go test ./...

race:
	go test -race ./...
```

> Windows doesn't have `make` by default. Install it (`winget install GnuWin32.Make` or `choco install make`)
> or just run the commands directly. Recruiters use Mac/Linux, so keep the Makefile anyway.

### `README.md` — what to include

1. **One-line description** + architecture diagram (copy the ASCII one from this guide).
2. **Features** list.
3. **Quick start**: `docker compose up --build` + 3 curl commands.
4. **API table**.
5. **How retries work** (the schedule table + status flow diagram).
6. **How concurrency works** — explain `FOR UPDATE SKIP LOCKED` in 3–4 sentences.
7. **How to verify signatures** (receiver side code).
8. **Design decisions** — why Postgres as a queue instead of Redis/Kafka (simpler, one dependency, transactional).
9. **Testing** — how to run, what is covered.
10. **Future improvements** — Redis/Kafka queue, dashboard, auth/API keys, per-webhook event-type filtering, DNS-rebinding-safe dialer, metrics (Prometheus), dead-letter view.

---

## Test receiver (fake customer server)

A tiny separate program to test every scenario. Put it in `cmd/receiver/main.go`.
It also shows `sync.Mutex` in action.

```go
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"
)

var (
	mu         sync.Mutex
	flakyCount = map[string]int{} // delivery ID → how many times we've seen it
)

func main() {
	http.HandleFunc("/ok", func(w http.ResponseWriter, r *http.Request) {
		logRequest(r, 200)
		w.WriteHeader(http.StatusOK)
	})

	http.HandleFunc("/fail", func(w http.ResponseWriter, r *http.Request) {
		logRequest(r, 500)
		http.Error(w, "server exploded", http.StatusInternalServerError)
	})

	http.HandleFunc("/bad", func(w http.ResponseWriter, r *http.Request) {
		logRequest(r, 400)
		http.Error(w, "bad request", http.StatusBadRequest)
	})

	http.HandleFunc("/limit", func(w http.ResponseWriter, r *http.Request) {
		logRequest(r, 429)
		w.Header().Set("Retry-After", "3")
		http.Error(w, "slow down", http.StatusTooManyRequests)
	})

	http.HandleFunc("/slow", func(w http.ResponseWriter, r *http.Request) {
		logRequest(r, 0)
		time.Sleep(15 * time.Second) // longer than HookFlow's timeout
		w.WriteHeader(http.StatusOK)
	})

	// Fails twice, then succeeds.
	http.HandleFunc("/flaky", func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-HookFlow-Delivery-ID")
		mu.Lock()
		flakyCount[id]++
		n := flakyCount[id]
		mu.Unlock()

		if n <= 2 {
			logRequest(r, 503)
			http.Error(w, "try again", http.StatusServiceUnavailable)
			return
		}
		logRequest(r, 200)
		w.WriteHeader(http.StatusOK)
	})

	log.Println("test receiver listening on :9000")
	log.Fatal(http.ListenAndServe(":9000", nil))
}

func logRequest(r *http.Request, status int) {
	body, _ := io.ReadAll(r.Body)
	fmt.Printf("[%s] %s event=%s delivery=%s → %d body=%s\n",
		time.Now().Format("15:04:05"), r.URL.Path,
		r.Header.Get("X-HookFlow-Event"), r.Header.Get("X-HookFlow-Delivery-ID"),
		status, body)
}
```

Run it in its own terminal: `go run ./cmd/receiver`

---

## How to call the API

You use GoLand — it has a built-in HTTP client. Create `requests.http` in the project root and
click the green ▶ next to each request. Much easier than curl on Windows.

```http
### Health
GET http://localhost:8080/health

### Create webhook (saves the id automatically)
POST http://localhost:8080/api/v1/webhooks
Content-Type: application/json

{ "name": "Flaky receiver", "url": "http://localhost:9000/flaky" }

> {% client.global.set("webhook_id", response.body.id); %}

### List webhooks
GET http://localhost:8080/api/v1/webhooks

### Get one webhook
GET http://localhost:8080/api/v1/webhooks/{{webhook_id}}

### Update webhook
PUT http://localhost:8080/api/v1/webhooks/{{webhook_id}}
Content-Type: application/json

{ "name": "Now OK receiver", "url": "http://localhost:9000/ok", "enabled": true }

### Create event
POST http://localhost:8080/api/v1/events
Content-Type: application/json

{
  "event_type": "order.created",
  "payload": { "order_id": "ORD-1001", "amount": 99.99, "currency": "USD" }
}

> {% client.global.set("event_id", response.body.id); %}

### Deliveries for the event
GET http://localhost:8080/api/v1/events/{{event_id}}/deliveries

### All failed deliveries
GET http://localhost:8080/api/v1/deliveries?status=failed

### Attempts for a delivery (paste an id)
GET http://localhost:8080/api/v1/deliveries/PASTE-DELIVERY-ID/attempts

### Manual retry
POST http://localhost:8080/api/v1/deliveries/PASTE-DELIVERY-ID/retry

### Delete webhook
DELETE http://localhost:8080/api/v1/webhooks/{{webhook_id}}
```

---

## Common mistakes

| Mistake | Why it's bad | Fix |
|---|---|---|
| Calling the receiver inside `POST /events` | API becomes slow; receiver down = API errors | Save to DB, return 202, let workers send |
| `time.Sleep(60s)` in a worker to wait for retry | Worker is blocked, can't do other jobs | Save `next_attempt_at`, move on |
| SELECT then UPDATE in two separate queries without a lock | Two workers get the same job → duplicate webhooks | One statement with `FOR UPDATE SKIP LOCKED` |
| Forgetting `rows.Close()` | Connection leak → app freezes after a while | `defer rows.Close()` right after `Query` |
| Forgetting `rows.Err()` | Silent partial results | `return list, rows.Err()` |
| `http.Get` / default client | No timeout → a slow receiver hangs a worker forever | `&http.Client{Timeout: 10*time.Second}` |
| Reading the full response body | A 1 GB response kills your memory | `io.LimitReader(resp.Body, 4096)` |
| Not closing `resp.Body` | Connection leak | `defer resp.Body.Close()` |
| Returning DB errors to the user | Leaks internals | Log it, return "internal server error" |
| `math/rand` for secrets | Predictable | `crypto/rand` |
| Comparing signatures with `==` | Timing attack | `hmac.Equal` |
| Delivery stuck in `processing` after crash | Never delivered | `RecoverStuck` at startup |
| `fmt.Sprintf` to build SQL | SQL injection | `$1, $2` placeholders |
| Using `localhost` for DB inside Docker | Can't connect | Use service name `db` |

---

## What to say in an interview

Practice saying these out loud:

1. **"Why does the API return 202?"**
   The API only persists the event and its deliveries in one transaction. Sending happens
   asynchronously in a worker pool, so a slow or broken receiver never slows down the API.

2. **"How do you stop two workers from sending the same delivery?"**
   Workers claim jobs with `SELECT ... FOR UPDATE SKIP LOCKED` combined with the `UPDATE` in a single
   statement. The row is locked, and other workers skip locked rows instead of waiting, so they
   pick different jobs. I have a test with 10 workers and 50 deliveries proving each is sent exactly once.

3. **"How do retries work without blocking workers?"**
   On failure I don't sleep. I set `status = pending` and `next_attempt_at = now + backoff`. The claim
   query only picks rows whose time has come. Workers stay free for other jobs.

4. **"Which errors do you retry?"**
   5xx, 408, 429 (honoring Retry-After), timeouts and connection errors are temporary → retry.
   Other 4xx usually mean a bad request or auth problem → retrying won't help → fail immediately.

5. **"What happens if the app crashes mid-delivery?"**
   The event is already in Postgres. A delivery stuck in `processing` is reset to `pending` on startup.
   This means a receiver might get a webhook **twice** — that's "at-least-once delivery", which is
   why receivers should use the delivery ID to deduplicate (be idempotent).

6. **"How does graceful shutdown work?"**
   `signal.NotifyContext` cancels a context on SIGTERM. The HTTP server stops accepting requests and
   finishes in-flight ones. Workers stop claiming new jobs but finish their current one, and
   `sync.WaitGroup` waits for all of them.

7. **"Why Postgres and not Kafka/Redis?"**
   For this scale, one dependency is simpler, and I get transactions: the event and its deliveries
   are created atomically. Kafka/Redis would be the next step for very high throughput.

8. **"How do receivers know the webhook is really from you?"**
   HMAC-SHA256 signature of `timestamp.body` with a per-webhook secret generated server-side.
   The timestamp prevents replay attacks.

---

## Final checklist

**Features**
- [ ] `/health` shows DB status
- [ ] Webhook CRUD with validation
- [ ] Secret generated on server, only shown on create
- [ ] `POST /events` returns 202 and creates deliveries in a transaction
- [ ] Worker pool with configurable worker count
- [ ] `FOR UPDATE SKIP LOCKED` claiming
- [ ] HTTP timeout, response size limit, no redirects
- [ ] Retry with backoff 1s → 5s → 15s → 30s → 60s
- [ ] 4xx permanent (except 408/429), 429 honors Retry-After
- [ ] Every attempt saved in `delivery_attempts`
- [ ] Manual retry endpoint (409 if not failed)
- [ ] Stuck delivery recovery on startup
- [ ] Graceful shutdown
- [ ] Structured JSON logs with delivery/event IDs
- [ ] HMAC signature header
- [ ] SSRF protection

**Quality**
- [ ] Unit tests: retry decision, retry delay, signature, URL validation
- [ ] httptest tests: 200, 201, 500, 429, 400, timeout, unreachable
- [ ] Integration tests: CRUD, event→deliveries, concurrency, retry history, manual retry
- [ ] `go vet ./...` clean
- [ ] `go test -race ./...` passes
- [ ] `docker compose up --build` works from a fresh clone
- [ ] README with diagram, quick start, design decisions
- [ ] (Stretch) GitHub Actions CI badge in README

---

**Start now:** go to [Phase 0](#phase-0--setup-1-hour), create the folder, and get `/health` working.
When you get stuck on an error, copy the full error message and ask. Good luck! 🚀
