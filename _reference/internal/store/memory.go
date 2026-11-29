// Package store keeps all data in memory (plain slices).
// It is a stand-in for the Postgres repository: data is lost when the program stops.
package store

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"hookflow/internal/models"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrNotFailed = errors.New("only failed deliveries can be retried")
)

const defaultMaxAttempts = 5

// MemoryStore is safe to use from many goroutines (HTTP handlers + workers)
// because every method locks mu first.
type MemoryStore struct {
	mu         sync.Mutex
	webhooks   []models.Webhook
	events     []models.Event
	deliveries []models.Delivery
	attempts   []models.DeliveryAttempt
}

func NewMemoryStore() *MemoryStore {
	return &MemoryStore{}
}

// ---------- webhooks ----------

func (s *MemoryStore) CreateWebhook(name, url, secret string) models.Webhook {
	s.mu.Lock()
	defer s.mu.Unlock()

	w := models.Webhook{
		ID:        newID(),
		Name:      name,
		URL:       url,
		Secret:    secret,
		Enabled:   true,
		CreatedAt: time.Now().UTC(),
	}
	s.webhooks = append(s.webhooks, w)
	return w
}

func (s *MemoryStore) ListWebhooks() []models.Webhook {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.webhooks) // a copy, so callers can't change our data
}

func (s *MemoryStore) GetWebhook(id string) (models.Webhook, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, w := range s.webhooks {
		if w.ID == id {
			return w, nil
		}
	}
	return models.Webhook{}, ErrNotFound
}

// DeleteWebhook also removes its deliveries and their attempts
// (like ON DELETE CASCADE in the SQL schema).
func (s *MemoryStore) DeleteWebhook(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	before := len(s.webhooks)
	s.webhooks = slices.DeleteFunc(s.webhooks, func(w models.Webhook) bool { return w.ID == id })
	if len(s.webhooks) == before {
		return ErrNotFound
	}

	removed := map[string]bool{}
	s.deliveries = slices.DeleteFunc(s.deliveries, func(d models.Delivery) bool {
		if d.WebhookID == id {
			removed[d.ID] = true
			return true
		}
		return false
	})
	s.attempts = slices.DeleteFunc(s.attempts, func(a models.DeliveryAttempt) bool { return removed[a.DeliveryID] })
	return nil
}

// ---------- events ----------

// CreateEvent saves the event and one pending delivery per enabled webhook.
// Holding the lock for the whole function plays the role of a DB transaction:
// nobody can see the event without its deliveries.
func (s *MemoryStore) CreateEvent(eventType string, payload json.RawMessage) (models.Event, int) {
	s.mu.Lock()
	defer s.mu.Unlock()

	now := time.Now().UTC()
	e := models.Event{ID: newID(), EventType: eventType, Payload: payload, CreatedAt: now}
	s.events = append(s.events, e)

	created := 0
	for _, w := range s.webhooks {
		if !w.Enabled {
			continue
		}
		s.deliveries = append(s.deliveries, models.Delivery{
			ID:            newID(),
			EventID:       e.ID,
			WebhookID:     w.ID,
			Status:        models.StatusPending,
			MaxAttempts:   defaultMaxAttempts,
			NextAttemptAt: now,
			CreatedAt:     now,
			UpdatedAt:     now,
		})
		created++
	}
	return e, created
}

func (s *MemoryStore) ListEvents() []models.Event {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.events)
}

func (s *MemoryStore) GetEvent(id string) (models.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, e := range s.events {
		if e.ID == id {
			return e, nil
		}
	}
	return models.Event{}, ErrNotFound
}

// ---------- deliveries ----------

func (s *MemoryStore) ListDeliveriesForEvent(eventID string) []models.Delivery {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := []models.Delivery{}
	for _, d := range s.deliveries {
		if d.EventID == eventID {
			out = append(out, d)
		}
	}
	return out
}

func (s *MemoryStore) GetDelivery(id string) (models.Delivery, []models.DeliveryAttempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, d := range s.deliveries {
		if d.ID == id {
			attempts := []models.DeliveryAttempt{}
			for _, a := range s.attempts {
				if a.DeliveryID == id {
					attempts = append(attempts, a)
				}
			}
			return d, attempts, nil
		}
	}
	return models.Delivery{}, nil, ErrNotFound
}

// ClaimDue finds one pending delivery that is due, marks it "processing",
// adds 1 to attempts and returns the job. Because the find and the update
// happen under the same lock, two workers can never claim the same delivery.
// (In Postgres this becomes SELECT ... FOR UPDATE SKIP LOCKED.)
func (s *MemoryStore) ClaimDue(now time.Time) (models.DeliveryJob, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.deliveries {
		d := &s.deliveries[i] // pointer, so we change the real item, not a copy
		if d.Status != models.StatusPending || d.NextAttemptAt.After(now) {
			continue
		}
		e, eok := s.findEvent(d.EventID)
		w, wok := s.findWebhook(d.WebhookID)
		if !eok || !wok {
			continue
		}

		d.Status = models.StatusProcessing
		d.Attempts++
		d.UpdatedAt = now
		return models.DeliveryJob{
			DeliveryID:  d.ID,
			EventID:     d.EventID,
			WebhookID:   d.WebhookID,
			Attempt:     d.Attempts,
			MaxAttempts: d.MaxAttempts,
			EventType:   e.EventType,
			Payload:     e.Payload,
			URL:         w.URL,
			Secret:      w.Secret,
		}, true
	}
	return models.DeliveryJob{}, false
}

// Result is what a worker reports after one HTTP try.
type Result struct {
	Status        string    // new delivery status: pending, success or failed
	NextAttemptAt time.Time // only used when Status is pending
	StatusCode    *int
	ResponseBody  *string
	Error         *string
	DurationMs    int64
}

// SaveResult appends the attempt to the history and updates the delivery, together.
func (s *MemoryStore) SaveResult(deliveryID string, r Result) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.deliveries {
		d := &s.deliveries[i]
		if d.ID != deliveryID {
			continue
		}
		now := time.Now().UTC()
		s.attempts = append(s.attempts, models.DeliveryAttempt{
			ID:            newID(),
			DeliveryID:    d.ID,
			AttemptNumber: d.Attempts,
			StatusCode:    r.StatusCode,
			ResponseBody:  r.ResponseBody,
			Error:         r.Error,
			DurationMs:    r.DurationMs,
			AttemptedAt:   now,
		})

		d.Status = r.Status
		d.LastStatusCode = r.StatusCode
		d.LastError = r.Error
		d.UpdatedAt = now
		if r.Status == models.StatusPending {
			d.NextAttemptAt = r.NextAttemptAt
		}
		return nil
	}
	return ErrNotFound // e.g. the webhook was deleted while we were sending
}

// RetryDelivery gives a failed delivery one more try, right now.
func (s *MemoryStore) RetryDelivery(id string) (models.Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.deliveries {
		d := &s.deliveries[i]
		if d.ID != id {
			continue
		}
		if d.Status != models.StatusFailed {
			return *d, ErrNotFailed
		}
		now := time.Now().UTC()
		d.Status = models.StatusPending
		d.MaxAttempts = d.Attempts + 1
		d.NextAttemptAt = now
		d.UpdatedAt = now
		return *d, nil
	}
	return models.Delivery{}, ErrNotFound
}

// ---------- helpers (caller must hold mu) ----------

func (s *MemoryStore) findEvent(id string) (models.Event, bool) {
	for _, e := range s.events {
		if e.ID == id {
			return e, true
		}
	}
	return models.Event{}, false
}

func (s *MemoryStore) findWebhook(id string) (models.Webhook, bool) {
	for _, w := range s.webhooks {
		if w.ID == id {
			return w, true
		}
	}
	return models.Webhook{}, false
}

// newID returns a random UUID-looking string, e.g. "3f2a9c1e-...".
func newID() string {
	b := make([]byte, 16)
	rand.Read(b) // crypto/rand never fails on supported platforms
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
