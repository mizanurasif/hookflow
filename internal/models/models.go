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
	Payload   json.RawMessage `json:"payload"`
	CreatedAt time.Time       `json:"created_at"`
}

type Delivery struct {
	ID             string    `json:"id"`
	EventID        string    `json:"event_id"`
	WebhookID      string    `json:"webhook_id"`
	Status         string    `json:"status"`
	Attempts       int       `json:"attempts"`
	MaxAttempts    int       `json:"max_attempts"`
	NextAttemptAt  time.Time `json:"next_attempt_at"`
	LastStatusCode *int      `json:"last_status_code"`
	LastError      *string   `json:"last_error"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}
type DeliveryJob struct {
	DeliveryID  string          `json:"delivery_id"`
	EventID     string          `json:"event_id"`
	WebhookID   string          `json:"webhook_id"`
	Attempt     int             `json:"attempt"`
	MaxAttempts int             `json:"max_attempts"`
	EventType   string          `json:"event_type"`
	Payload     json.RawMessage `json:"payload"`
	URL         string          `json:"url"`
	Secret      string          `json:"secret"`
}

type DeliveryAttempt struct {
	ID            string    `json:"id"`
	DeliveryID    string    `json:"delivery_id"`
	AttemptNumber int       `json:"attempt_number"`
	StatusCode    *int      `json:"status_code"`
	ResponseBody  *string   `json:"response_body"`
	Error         *string   `json:"error"`
	DurationMs    int64     `json:"duration_ms"` // how long the receiver took to answer
	AttemptedAt   time.Time `json:"attempted_at"`
}
