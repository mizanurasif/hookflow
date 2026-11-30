package store

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"hookflow/internal/models"
	"slices"
	"sync"
	"time"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrNotFailed = errors.New("only failed deliveries can be retried")
)

const DefaultMaxAttempts = 5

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

// Ping always succeeds: memory can't be unreachable.
func (s *MemoryStore) Ping(ctx context.Context) error { return nil }

/*---------------WebHook--------------------*/
func (s *MemoryStore) CreateWebhook(ctx context.Context, name, url, secret string) (models.Webhook, error) {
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
	return w, nil
}
func (s *MemoryStore) ListWebhooks(ctx context.Context) ([]models.Webhook, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.webhooks), nil // a copy, so callers can't change our data
}

func (s *MemoryStore) GetWebhook(ctx context.Context, id string) (models.Webhook, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	w, ok := s.findWebhook(id)
	if !ok {
		return models.Webhook{}, ErrNotFound
	}
	return w, nil
}

// SetWebhookEnabled turns a webhook on or off.
// A disabled webhook gets no new deliveries (see CreateEvent).
func (s *MemoryStore) SetWebhookEnabled(ctx context.Context, id string, enabled bool) (models.Webhook, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.webhooks {
		w := &s.webhooks[i] // pointer, so we change the real item
		if w.ID == id {
			w.Enabled = enabled
			return *w, nil
		}
	}
	return models.Webhook{}, ErrNotFound
}

// DeleteWebhook removes the webhook and also its deliveries and their attempts
// (like ON DELETE CASCADE in SQL). Otherwise its pending deliveries would stay forever.
func (s *MemoryStore) DeleteWebhook(ctx context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	before := len(s.webhooks)
	s.webhooks = slices.DeleteFunc(s.webhooks, func(w models.Webhook) bool { return w.ID == id })
	if len(s.webhooks) == before {
		return ErrNotFound // nothing was removed
	}

	// Remember which deliveries we remove, so we can remove their attempts too.
	removed := map[string]bool{}
	s.deliveries = slices.DeleteFunc(s.deliveries, func(d models.Delivery) bool {
		if d.WebhookID == id {
			removed[d.ID] = true
			return true
		}
		return false
	})
	s.attempts = slices.DeleteFunc(s.attempts, func(a models.DeliveryAttempt) bool {
		return removed[a.DeliveryID]
	})
	return nil
}

/*---------------Events--------------*/
// CreateEvent saves the event and one pending delivery per enabled webhook.
// It returns the event and how many deliveries were created.
// Everything happens under one lock, so nobody sees the event without its deliveries.
func (s *MemoryStore) CreateEvent(ctx context.Context, eventType string, payload json.RawMessage) (models.Event, int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	e := models.Event{
		ID:        newID(),
		EventType: eventType,
		Payload:   payload,
		CreatedAt: time.Now().UTC(),
	}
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
			MaxAttempts:   DefaultMaxAttempts,
			NextAttemptAt: e.CreatedAt, // due right away
			CreatedAt:     e.CreatedAt,
		})
		created++
	}
	return e, created, nil
}
func (s *MemoryStore) ListEvents(ctx context.Context) ([]models.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	return slices.Clone(s.events), nil
}
func (s *MemoryStore) GetEvent(ctx context.Context, id string) (models.Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, e := range s.events {
		if e.ID == id {
			return e, nil
		}
	}
	return models.Event{}, ErrNotFound
}

/*----------------------- delivery----------------*/
func (s *MemoryStore) ListDeliveriesForEvent(ctx context.Context, eventID string) ([]models.Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	deliveries := []models.Delivery{} // empty, not nil, so JSON shows [] instead of null

	for _, d := range s.deliveries {
		if d.EventID == eventID {
			deliveries = append(deliveries, d)
		}
	}
	return deliveries, nil
}

func (s *MemoryStore) GetDelivery(ctx context.Context, deliveryID string) (models.Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	for _, d := range s.deliveries {
		if d.ID == deliveryID {
			return d, nil
		}
	}
	return models.Delivery{}, ErrNotFound
}

func (s *MemoryStore) GetDeliveryAttempt(ctx context.Context, deliveryID string) ([]models.DeliveryAttempt, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	attempts := []models.DeliveryAttempt{}
	for _, a := range s.attempts {
		if a.DeliveryID == deliveryID {
			attempts = append(attempts, a)
		}
	}
	return attempts, nil
}

func (s *MemoryStore) RetryDelivery(ctx context.Context, id string) (models.Delivery, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.deliveries {
		d := &s.deliveries[i]
		if d.ID == id {
			if d.Status == models.StatusFailed {
				now := time.Now().UTC()
				d.Status = models.StatusPending
				d.MaxAttempts = d.Attempts + 1
				d.NextAttemptAt = now
				d.UpdatedAt = now
				return *d, nil
			} else {
				return *d, ErrNotFailed
			}
		}

	}
	return models.Delivery{}, ErrNotFound
}

func (s *MemoryStore) SaveResult(ctx context.Context, deliveryID string, status string, statusCode *int, nextAttemptAt time.Time, responseBody *string, errMsg *string, durationMs int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	for i := range s.deliveries {
		d := &s.deliveries[i]
		if d.ID == deliveryID {
			now := time.Now().UTC()
			s.attempts = append(s.attempts, models.DeliveryAttempt{
				ID:            newID(),
				DeliveryID:    d.ID,
				AttemptNumber: d.Attempts,
				StatusCode:    statusCode,
				ResponseBody:  responseBody,
				Error:         errMsg,
				DurationMs:    durationMs,
				AttemptedAt:   now,
			})

			d.Status = status
			d.UpdatedAt = now
			d.LastStatusCode = statusCode
			d.LastError = errMsg
			if status == models.StatusPending {
				d.NextAttemptAt = nextAttemptAt
			}
			//d.Attempts = d.Attempts + 1 // already increment in ClaimDue
			return nil
		}
	}
	return ErrNotFound
}

func (s *MemoryStore) ClaimDue(ctx context.Context, now time.Time) (models.DeliveryJob, bool, error) {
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
		}, true, nil
	}
	return models.DeliveryJob{}, false, nil
}

// ResetStuck puts "processing" deliveries back to "pending" (see PostgresStore.ResetStuck).
// Memory is lost on a crash anyway, so this only matters for the Store interface.
func (s *MemoryStore) ResetStuck(ctx context.Context) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	var n int64
	now := time.Now()
	for i := range s.deliveries {
		d := &s.deliveries[i]
		if d.Status != models.StatusProcessing {
			continue
		}
		d.Status = models.StatusPending
		d.Attempts = max(d.Attempts-1, 0)
		d.NextAttemptAt = now
		d.UpdatedAt = now
		n++
	}
	return n, nil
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
