package store

// Integration tests: they run against a REAL PostgreSQL.
//
//	$env:TEST_DATABASE_URL = "postgres://hookflow:hookflow@localhost:5432/hookflow_test?sslmode=disable"
//	go test ./internal/store -v
//
// Without TEST_DATABASE_URL they are skipped, so `go test ./...` still passes.
// The test database needs the tables from migrations/001_init.sql.
// WARNING: every test empties all tables, so the database name must contain "test".

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"hookflow/internal/models"

	_ "github.com/jackc/pgx/v5/stdlib"
)

// openTestStore connects to TEST_DATABASE_URL and empties all tables.
func openTestStore(t *testing.T) *PostgresStore {
	t.Helper()
	url := os.Getenv("TEST_DATABASE_URL")
	if url == "" {
		t.Skip("TEST_DATABASE_URL not set: skipping integration test")
	}
	db, err := sql.Open("pgx", url)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	t.Cleanup(func() { db.Close() })

	ctx := context.Background()
	var name string
	if err := db.QueryRowContext(ctx, `SELECT current_database()`).Scan(&name); err != nil {
		t.Fatalf("connect: %v", err)
	}
	// Safety: never wipe a real database by mistake.
	if !strings.Contains(name, "test") {
		t.Fatalf("refusing to empty database %q: its name must contain \"test\"", name)
	}
	if _, err := db.ExecContext(ctx, `TRUNCATE webhooks, events, deliveries, delivery_attempts CASCADE`); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	return NewPostgresStore(db)
}

// soon is a "now" slightly in the future, so rows created with NOW() are due.
func soon() time.Time { return time.Now().Add(time.Second) }

func TestCreateEventMakesDeliveriesForEnabledWebhooks(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()

	on, _ := s.CreateWebhook(ctx, "on", "http://a.example", "whsec_a")
	off, _ := s.CreateWebhook(ctx, "off", "http://b.example", "whsec_b")
	if _, err := s.SetWebhookEnabled(ctx, off.ID, false); err != nil {
		t.Fatal(err)
	}

	e, n, err := s.CreateEvent(ctx, "order.created", json.RawMessage(`{"id":1}`))
	if err != nil {
		t.Fatalf("CreateEvent: %v", err)
	}
	if n != 1 {
		t.Errorf("deliveries created = %d, want 1", n)
	}

	ds, _ := s.ListDeliveriesForEvent(ctx, e.ID)
	if len(ds) != 1 || ds[0].WebhookID != on.ID || ds[0].Status != models.StatusPending {
		t.Errorf("deliveries = %+v, want 1 pending delivery for the enabled webhook", ds)
	}
}

func TestCreateEventFailureSavesNothing(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	s.CreateWebhook(ctx, "w", "http://a.example", "whsec_a")

	// Not valid JSON: the JSONB column rejects it, so the transaction is rolled back.
	if _, _, err := s.CreateEvent(ctx, "bad", json.RawMessage(`{not json`)); err == nil {
		t.Fatal("want an error for invalid JSON payload")
	}

	var events, deliveries int
	s.db.QueryRowContext(ctx, `SELECT count(*) FROM events`).Scan(&events)
	s.db.QueryRowContext(ctx, `SELECT count(*) FROM deliveries`).Scan(&deliveries)
	if events != 0 || deliveries != 0 {
		t.Errorf("events=%d deliveries=%d, want 0 and 0 (nothing saved)", events, deliveries)
	}
}

// Many workers claim at the same time. Each delivery must be claimed exactly once.
func TestClaimDueNeverGivesTheSameRowTwice(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	s.CreateWebhook(ctx, "w", "http://a.example", "whsec_a")

	const total = 30
	for i := 0; i < total; i++ {
		if _, _, err := s.CreateEvent(ctx, "e", json.RawMessage(`{}`)); err != nil {
			t.Fatal(err)
		}
	}

	var (
		mu      sync.Mutex
		claimed = map[string]int{} // delivery id -> how many times it was claimed
		wg      sync.WaitGroup
	)
	for w := 0; w < 10; w++ { // 10 "workers"
		wg.Go(func() {
			for {
				job, ok, err := s.ClaimDue(ctx, soon())
				if err != nil {
					t.Errorf("ClaimDue: %v", err)
					return
				}
				if !ok {
					return // nothing left
				}
				mu.Lock()
				claimed[job.DeliveryID]++
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	if len(claimed) != total {
		t.Errorf("claimed %d different deliveries, want %d", len(claimed), total)
	}
	for id, n := range claimed {
		if n != 1 {
			t.Errorf("delivery %s was claimed %d times, want 1", id, n)
		}
	}
}

// A row locked by someone else is skipped, not waited for.
func TestClaimDueSkipsLockedRow(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	s.CreateWebhook(ctx, "w1", "http://a.example", "whsec_a")
	s.CreateWebhook(ctx, "w2", "http://b.example", "whsec_b")
	e, _, _ := s.CreateEvent(ctx, "e", json.RawMessage(`{}`)) // 2 deliveries
	ds, _ := s.ListDeliveriesForEvent(ctx, e.ID)

	// Another "worker" locks the first delivery and keeps its transaction open.
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `SELECT id FROM deliveries WHERE id = $1 FOR UPDATE`, ds[0].ID); err != nil {
		t.Fatal(err)
	}

	// With a timeout: if SKIP LOCKED were missing, ClaimDue would wait forever.
	ctx2, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()

	job, ok, err := s.ClaimDue(ctx2, soon())
	if err != nil || !ok {
		t.Fatalf("ClaimDue: ok=%v err=%v", ok, err)
	}
	if job.DeliveryID != ds[1].ID {
		t.Errorf("claimed %s, want the unlocked one %s", job.DeliveryID, ds[1].ID)
	}
	if _, ok, _ := s.ClaimDue(ctx2, soon()); ok {
		t.Error("claimed a second delivery, but the only other one is locked")
	}
}

func TestRetryDelivery(t *testing.T) {
	s := openTestStore(t)
	ctx := context.Background()
	s.CreateWebhook(ctx, "w", "http://a.example", "whsec_a")
	s.CreateEvent(ctx, "e", json.RawMessage(`{}`))

	job, ok, err := s.ClaimDue(ctx, soon())
	if err != nil || !ok {
		t.Fatalf("ClaimDue: ok=%v err=%v", ok, err)
	}

	// Processing → 409.
	if _, err := s.RetryDelivery(ctx, job.DeliveryID); !errors.Is(err, ErrNotFailed) {
		t.Errorf("retry on processing: err = %v, want ErrNotFailed", err)
	}

	// The worker saves a permanent failure.
	code := 400
	if err := s.SaveResult(ctx, job.DeliveryID, models.StatusFailed, &code, time.Time{}, nil, nil, 5); err != nil {
		t.Fatal(err)
	}

	// Failed → retry works: pending, due now, one more attempt allowed.
	d, err := s.RetryDelivery(ctx, job.DeliveryID)
	if err != nil {
		t.Fatalf("RetryDelivery: %v", err)
	}
	if d.Status != models.StatusPending || d.Attempts != 1 || d.MaxAttempts != 2 {
		t.Errorf("after retry: status=%s attempts=%d max=%d, want pending, 1, 2", d.Status, d.Attempts, d.MaxAttempts)
	}

	// Pending → a second retry is refused.
	if _, err := s.RetryDelivery(ctx, job.DeliveryID); !errors.Is(err, ErrNotFailed) {
		t.Errorf("second retry: err = %v, want ErrNotFailed", err)
	}
	// Unknown id → not found.
	if _, err := s.RetryDelivery(ctx, "00000000-0000-0000-0000-000000000000"); !errors.Is(err, ErrNotFound) {
		t.Errorf("unknown id: err = %v, want ErrNotFound", err)
	}

	// The retried delivery can be claimed again, as attempt 2.
	job2, ok, _ := s.ClaimDue(ctx, soon())
	if !ok || job2.DeliveryID != job.DeliveryID || job2.Attempt != 2 {
		t.Errorf("after retry, claim = %+v ok=%v, want the same delivery as attempt 2", job2, ok)
	}
}
