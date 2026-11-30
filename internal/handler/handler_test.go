package handler

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hookflow/internal/models"
	"hookflow/internal/store"
)

// unknownID is a valid UUID that is not in the store, so it gives 404 (not 400).
const unknownID = "00000000-0000-0000-0000-000000000000"

// publicURL is a public IP (TEST-NET-3, reserved for docs/tests): it passes the
// SSRF check without DNS, so the tests work offline.
const publicURL = "http://203.0.113.10/hook"

// newTestServer returns the router with a fresh in-memory store. No database needed.
func newTestServer() (http.Handler, *store.MemoryStore) {
	s := store.NewMemoryStore()
	return New(s, false).Routes(), s
}

// do sends one request to the router and returns the recorded answer.
// httptest.NewRecorder is a fake ResponseWriter: no real network is used.
func do(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func TestBadRequests400(t *testing.T) {
	h, _ := newTestServer()

	tests := []struct {
		name, method, path, body string
	}{
		{"broken JSON", "POST", "/api/v1/webhooks", `{"name":`},
		{"missing name", "POST", "/api/v1/webhooks", `{"name":"  ","url":"` + publicURL + `"}`},
		{"bad url scheme", "POST", "/api/v1/webhooks", `{"name":"a","url":"ftp://x.com"}`},
		{"localhost blocked (SSRF)", "POST", "/api/v1/webhooks", `{"name":"a","url":"http://127.0.0.1:9000"}`},
		{"private IP blocked (SSRF)", "POST", "/api/v1/webhooks", `{"name":"a","url":"http://10.0.0.5"}`},
		{"cloud metadata blocked (SSRF)", "POST", "/api/v1/webhooks", `{"name":"a","url":"http://169.254.169.254"}`},
		{"id is not a UUID", "GET", "/api/v1/webhooks/nope", ""},
		{"enabled missing", "PATCH", "/api/v1/webhooks/" + unknownID, `{}`},
		{"event_type missing", "POST", "/api/v1/events", `{"payload":{"a":1}}`},
		{"payload missing", "POST", "/api/v1/events", `{"event_type":"x"}`},
		{"payload null", "POST", "/api/v1/events", `{"event_type":"x","payload":null}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, tt.method, tt.path, tt.body)
			if rec.Code != http.StatusBadRequest {
				t.Errorf("code = %d, want 400 (body: %s)", rec.Code, rec.Body)
			}
		})
	}
}

func TestPrivateURLAllowedInDevMode(t *testing.T) {
	h := New(store.NewMemoryStore(), true).Routes() // ALLOW_PRIVATE_URLS=true
	rec := do(t, h, "POST", "/api/v1/webhooks", `{"name":"local","url":"http://localhost:9000/ok"}`)
	if rec.Code != http.StatusCreated {
		t.Errorf("code = %d, want 201 (body: %s)", rec.Code, rec.Body)
	}
}

func TestNotFound404(t *testing.T) {
	h, _ := newTestServer()

	tests := []struct {
		name, method, path, body string
	}{
		{"get webhook", "GET", "/api/v1/webhooks/" + unknownID, ""},
		{"patch webhook", "PATCH", "/api/v1/webhooks/" + unknownID, `{"enabled":false}`},
		{"delete webhook", "DELETE", "/api/v1/webhooks/" + unknownID, ""},
		{"event deliveries", "GET", "/api/v1/events/" + unknownID + "/deliveries", ""},
		{"get delivery", "GET", "/api/v1/deliveries/" + unknownID, ""},
		{"retry delivery", "POST", "/api/v1/deliveries/" + unknownID + "/retry", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := do(t, h, tt.method, tt.path, tt.body)
			if rec.Code != http.StatusNotFound {
				t.Errorf("code = %d, want 404 (body: %s)", rec.Code, rec.Body)
			}
		})
	}
}

func TestCreateWebhookReturnsSecretOnce(t *testing.T) {
	h, _ := newTestServer()

	rec := do(t, h, "POST", "/api/v1/webhooks", `{"name":"orders","url":"`+publicURL+`"}`)
	if rec.Code != http.StatusCreated {
		t.Fatalf("code = %d, want 201 (body: %s)", rec.Code, rec.Body)
	}
	var created struct {
		ID     string `json:"id"`
		Secret string `json:"secret"`
	}
	json.Unmarshal(rec.Body.Bytes(), &created)
	if !strings.HasPrefix(created.Secret, "whsec_") {
		t.Errorf("secret = %q, want it to start with whsec_", created.Secret)
	}

	// GET must never show the secret.
	rec = do(t, h, "GET", "/api/v1/webhooks/"+created.ID, "")
	if strings.Contains(rec.Body.String(), "secret") {
		t.Errorf("GET shows the secret: %s", rec.Body)
	}
}

func TestCreateEvent202(t *testing.T) {
	h, s := newTestServer()
	ctx := context.Background()
	s.CreateWebhook(ctx, "on", publicURL, "whsec_a")
	off, _ := s.CreateWebhook(ctx, "off", publicURL, "whsec_b")
	s.SetWebhookEnabled(ctx, off.ID, false) // disabled: gets no delivery

	rec := do(t, h, "POST", "/api/v1/events", `{"event_type":"order.created","payload":{"id":1}}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("code = %d, want 202 (body: %s)", rec.Code, rec.Body)
	}
	var resp struct {
		DeliveriesCreated int `json:"deliveries_created"`
	}
	json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp.DeliveriesCreated != 1 {
		t.Errorf("deliveries_created = %d, want 1 (only the enabled webhook)", resp.DeliveriesCreated)
	}
}

func TestRetry409And200(t *testing.T) {
	h, s := newTestServer()
	ctx := context.Background()
	s.CreateWebhook(ctx, "w", publicURL, "whsec_a")
	s.CreateEvent(ctx, "order.created", json.RawMessage(`{"id":1}`))

	// Claim the delivery like a worker does: it is now "processing".
	job, ok, _ := s.ClaimDue(ctx, time.Now().Add(time.Second))
	if !ok {
		t.Fatal("no delivery to claim")
	}
	retryPath := "/api/v1/deliveries/" + job.DeliveryID + "/retry"

	// Not failed yet → 409 Conflict.
	if rec := do(t, h, "POST", retryPath, ""); rec.Code != http.StatusConflict {
		t.Errorf("retry on processing: code = %d, want 409", rec.Code)
	}

	// The worker saves a permanent failure (400 from the receiver).
	code := 400
	s.SaveResult(ctx, job.DeliveryID, models.StatusFailed, &code, time.Time{}, nil, nil, 5)

	// Failed → retry works: pending again, with one more attempt allowed.
	rec := do(t, h, "POST", retryPath, "")
	if rec.Code != http.StatusOK {
		t.Fatalf("retry on failed: code = %d, want 200 (body: %s)", rec.Code, rec.Body)
	}
	var d models.Delivery
	json.Unmarshal(rec.Body.Bytes(), &d)
	if d.Status != models.StatusPending || d.MaxAttempts != d.Attempts+1 {
		t.Errorf("after retry: status=%s attempts=%d max=%d, want pending and max=attempts+1",
			d.Status, d.Attempts, d.MaxAttempts)
	}

	// Pending now → a second retry is 409 again.
	if rec := do(t, h, "POST", retryPath, ""); rec.Code != http.StatusConflict {
		t.Errorf("second retry: code = %d, want 409", rec.Code)
	}
}
