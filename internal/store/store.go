package store

import (
	"encoding/json"
	"time"

	"hookflow/internal/models"
)

// Store is everything the handler and the worker need from storage.
// Any type that has all these methods "is" a Store (Go checks this for us),
// so MemoryStore today and PostgresStore later can be swapped in main.go
// without changing the handler or the worker.
type Store interface {
	// ---------- webhooks ----------
	CreateWebhook(name, url, secret string) models.Webhook
	ListWebhooks() []models.Webhook
	GetWebhook(id string) (models.Webhook, error)
	SetWebhookEnabled(id string, enabled bool) (models.Webhook, error)
	DeleteWebhook(id string) error

	// ---------- events ----------
	CreateEvent(eventType string, payload json.RawMessage) (models.Event, int)
	ListEvents() []models.Event
	GetEvent(id string) (models.Event, error)

	// ---------- deliveries ----------
	ListDeliveriesForEvent(eventID string) []models.Delivery
	GetDelivery(deliveryID string) (models.Delivery, error)
	GetDeliveryAttempt(deliveryID string) []models.DeliveryAttempt
	RetryDelivery(id string) (models.Delivery, error)

	// ---------- used by the worker ----------
	ClaimDue(now time.Time) (models.DeliveryJob, bool)
	SaveResult(deliveryID string, status string, statusCode *int, nextAttemptAt time.Time, responseBody *string, errMsg *string, durationMs int64) error
}

// Compile-time check: the build fails if MemoryStore is missing a Store method.
var _ Store = (*MemoryStore)(nil)
