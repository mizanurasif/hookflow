// Package models holds the plain data types shared by every layer.
package models

import (
	"encoding/json"
	"time"
)

// Delivery statuses. A delivery is always in exactly one of these.
const (
	StatusPending    = "pending"
	StatusProcessing = "processing"
	StatusSuccess    = "success"
	StatusFailed     = "failed"
)

type Webhook struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	URL       string    `json:"url"`
	Secret    string    `json:"-"` // "-" = never put in JSON output
	Enabled   bool      `json:"enabled"`
	CreatedAt time.Time `json:"created_at"`
}

type Event struct {
	ID        string          `json:"id"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"` // keep JSON as raw bytes, don't parse it
	CreatedAt time.Time       `json:"created_at"`
}

// Delivery is "send this event to this webhook". One per (event, webhook) pair.
type Delivery struct {
	ID             string    `json:"id"`
	EventID        string    `json:"event_id"`
	WebhookID      string    `json:"webhook_id"`
	Status         string    `json:"status"`
	Attempts       int       `json:"attempts"`
	MaxAttempts    int       `json:"max_attempts"`
	NextAttemptAt  time.Time `json:"next_attempt_at"`
	LastStatusCode *int      `json:"last_status_code"` // pointer = can be null
	LastError      *string   `json:"last_error"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// DeliveryJob is everything a worker needs to send one delivery.
type DeliveryJob struct {
	DeliveryID  string
	EventID     string
	WebhookID   string
	Attempt     int // already incremented: first try = 1
	MaxAttempts int
	EventType   string
	Payload     []byte
	URL         string
	Secret      string
}

// DeliveryAttempt is the history of one HTTP try.
type DeliveryAttempt struct {
	ID            string    `json:"id"`
	DeliveryID    string    `json:"delivery_id"`
	AttemptNumber int       `json:"attempt_number"`
	StatusCode    *int      `json:"status_code"`
	ResponseBody  *string   `json:"response_body"`
	Error         *string   `json:"error"`
	DurationMs    int64     `json:"duration_ms"`
	AttemptedAt   time.Time `json:"attempted_at"`
}
