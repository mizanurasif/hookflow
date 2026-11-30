package store

import (
	"context"
	"encoding/json"
	"time"

	"hookflow/internal/models"
)

// Store is everything the handler and the worker need from storage.
// Any type that has all these methods "is" a Store (Go checks this for us),
// so MemoryStore and PostgresStore can be swapped in main.go
// without changing the handler or the worker.
//
// Every method takes a ctx (so a cancelled request also stops its query)
// and returns an error (a database can fail: network down, timeout, bad query).
type Store interface {
	// Ping checks that storage is reachable (used by /health).
	Ping(ctx context.Context) error

	// ---------- webhooks ----------
	CreateWebhook(ctx context.Context, name, url, secret string) (models.Webhook, error)
	ListWebhooks(ctx context.Context) ([]models.Webhook, error)
	GetWebhook(ctx context.Context, id string) (models.Webhook, error)
	SetWebhookEnabled(ctx context.Context, id string, enabled bool) (models.Webhook, error)
	DeleteWebhook(ctx context.Context, id string) error

	// ---------- events ----------
	CreateEvent(ctx context.Context, eventType string, payload json.RawMessage) (models.Event, int, error)
	ListEvents(ctx context.Context) ([]models.Event, error)
	GetEvent(ctx context.Context, id string) (models.Event, error)

	// ---------- deliveries ----------
	ListDeliveriesForEvent(ctx context.Context, eventID string) ([]models.Delivery, error)
	GetDelivery(ctx context.Context, deliveryID string) (models.Delivery, error)
	GetDeliveryAttempt(ctx context.Context, deliveryID string) ([]models.DeliveryAttempt, error)
	RetryDelivery(ctx context.Context, id string) (models.Delivery, error)

	// ---------- used by the worker ----------
	ClaimDue(ctx context.Context, now time.Time) (models.DeliveryJob, bool, error)
	SaveResult(ctx context.Context, deliveryID string, status string, statusCode *int, nextAttemptAt time.Time, responseBody *string, errMsg *string, durationMs int64) error
	// ResetStuck puts deliveries left in "processing" (after a crash) back to "pending".
	// Call it once at startup, before the workers start. Returns how many were reset.
	ResetStuck(ctx context.Context) (int64, error)
}

// Compile-time checks: the build fails if a store is missing a Store method.
var (
	_ Store = (*MemoryStore)(nil)
	_ Store = (*PostgresStore)(nil)
)
