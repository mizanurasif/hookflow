package worker

import (
	"errors"
	"testing"
	"time"

	"hookflow/internal/models"
)

func TestRetryDelay(t *testing.T) {
	tests := []struct {
		attempt int
		want    time.Duration
	}{
		{0, 1 * time.Second}, // below 1: treated as the first attempt
		{1, 1 * time.Second},
		{2, 5 * time.Second},
		{3, 15 * time.Second},
		{4, 30 * time.Second},
		{5, 60 * time.Second},
		{9, 60 * time.Second}, // past the end: keep the last delay
	}

	for _, tt := range tests {
		if got := RetryDelay(tt.attempt); got != tt.want {
			t.Errorf("RetryDelay(%d) = %v, want %v", tt.attempt, got, tt.want)
		}
	}
}

func TestDecide(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC) // fixed time, so results are predictable
	connErr := errors.New("connection refused")

	tests := []struct {
		name       string
		attempt    int
		code       int
		err        error
		retryAfter time.Duration
		wantStatus string
		wantNext   time.Time
	}{
		{"200 is success", 1, 200, nil, 0, models.StatusSuccess, time.Time{}},
		{"204 is success", 1, 204, nil, 0, models.StatusSuccess, time.Time{}},
		{"500 retries after 1s", 1, 500, nil, 0, models.StatusPending, now.Add(1 * time.Second)},
		{"second failure waits 5s", 2, 503, nil, 0, models.StatusPending, now.Add(5 * time.Second)},
		{"408 retries", 1, 408, nil, 0, models.StatusPending, now.Add(1 * time.Second)},
		{"connection error retries", 1, 0, connErr, 0, models.StatusPending, now.Add(1 * time.Second)},
		{"429 honors Retry-After", 1, 429, nil, 20 * time.Second, models.StatusPending, now.Add(20 * time.Second)},
		{"429 without Retry-After uses schedule", 1, 429, nil, 0, models.StatusPending, now.Add(1 * time.Second)},
		{"Retry-After ignored for 500", 1, 500, nil, 20 * time.Second, models.StatusPending, now.Add(1 * time.Second)},
		{"400 fails at once", 1, 400, nil, 0, models.StatusFailed, time.Time{}},
		{"404 fails at once", 1, 404, nil, 0, models.StatusFailed, time.Time{}},
		{"301 fails at once", 1, 301, nil, 0, models.StatusFailed, time.Time{}},
		{"last attempt fails", 5, 500, nil, 0, models.StatusFailed, time.Time{}},
		{"last attempt connection error fails", 5, 0, connErr, 0, models.StatusFailed, time.Time{}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			status, next := Decide(tt.attempt, 5, tt.code, tt.err, tt.retryAfter, now)
			if status != tt.wantStatus {
				t.Errorf("status = %q, want %q", status, tt.wantStatus)
			}
			if !next.Equal(tt.wantNext) {
				t.Errorf("next = %v, want %v", next, tt.wantNext)
			}
		})
	}
}
