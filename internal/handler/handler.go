package handler

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"hookflow/internal/models"
	"hookflow/internal/store"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
)

type Handler struct {
	store            store.Store
	allowPrivateURLs bool // true only in local dev (ALLOW_PRIVATE_URLS=true)
}

// New creates a Handler that uses the given store.
// allowPrivateURLs lets webhooks point to localhost/private IPs (for the test receiver).
func New(s store.Store, allowPrivateURLs bool) *Handler {
	return &Handler{store: s, allowPrivateURLs: allowPrivateURLs}
}

func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID, middleware.Recoverer)

	// The demo UI. The path is relative to where you run the API (the repo root).
	r.Get("/", func(w http.ResponseWriter, r *http.Request) {
		http.ServeFile(w, r, "web/index.html")
	})

	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		// Don't wait forever: a health check must answer fast.
		ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
		defer cancel()
		if err := h.store.Ping(ctx); err != nil {
			// 503 = the server runs but can't do its job right now.
			writeJSON(w, http.StatusServiceUnavailable, map[string]string{"status": "unavailable", "database": "disconnected"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "database": "connected"})
	})

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/webhooks", h.createWebhook)
		r.Get("/webhooks", h.listWebhooks)
		r.Get("/webhooks/{id}", h.getWebhook)
		r.Patch("/webhooks/{id}", h.setWebhookEnabled)
		r.Delete("/webhooks/{id}", h.deleteWebhook)

		r.Post("/events", h.createEvent)
		r.Get("/events", h.listEvents)
		r.Get("/events/{id}/deliveries", h.listEventDeliveries)

		r.Get("/deliveries/{id}", h.deliveryWithAttempts)
		r.Post("/deliveries/{id}/retry", h.deliveryWithRetries)

	})
	return r
}

// ---------- webhooks ----------

type createWebhookRequest struct {
	Name string `json:"name"`
	URL  string `json:"url"`
}

// Only the create response includes the secret. The receiver needs it to verify signatures.
type createWebhookResponse struct {
	models.Webhook
	Secret string `json:"secret"`
}

func (h *Handler) createWebhook(w http.ResponseWriter, r *http.Request) {
	// 1. Make an empty struct to hold the input.
	var req createWebhookRequest

	// 2. Read the JSON body into req.
	//    {"name":"Orders","url":"http://x.com"} → req.Name="Orders", req.URL="http://x.com"
	//    If the JSON is broken (or bigger than 1 MB), answer 400 and stop.
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	// 3. Remove spaces at the start and end of the name.
	//    "  Orders  " → "Orders", and "   " → ""
	req.Name = strings.TrimSpace(req.Name)
	// 4. Name must not be empty. If it is, answer 400 and stop.
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	// 5. URL must look like http://... or https://... with a host,
	//    and must not point to a private address (unless allowed).
	//    If not, answer 400 and stop.
	if msg := checkWebhookURL(r.Context(), req.URL, h.allowPrivateURLs); msg != "" {
		writeError(w, http.StatusBadRequest, msg)
		return
	}
	// 6. All input is valid. Make a random secret, e.g. "whsec_LLTGRZKAJG...".
	//    Later it is used to sign each delivery so the receiver can trust it.
	secret := "whsec_" + rand.Text() // random, unguessable
	// 7. Save the webhook in the store (the database).
	//    The store adds ID, Enabled=true and CreatedAt, and returns the full webhook.
	//    r.Context() is cancelled if the client disconnects, which also stops the query.
	wh, err := h.store.CreateWebhook(r.Context(), req.Name, req.URL, secret)
	if err != nil {
		writeStoreError(w, err) // database problem → 500
		return
	}
	// 8. Answer 201 Created with the webhook AND its secret.
	//    This is the only time the secret is shown, so the client must save it.
	writeJSON(w, http.StatusCreated, createWebhookResponse{Webhook: wh, Secret: wh.Secret})
}

func (h *Handler) listWebhooks(w http.ResponseWriter, r *http.Request) {
	webhooks, err := h.store.ListWebhooks(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, webhooks)
}

func (h *Handler) getWebhook(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r) // bad id → 400, store not called
	if !ok {
		return
	}
	wh, err := h.store.GetWebhook(r.Context(), id)
	if err != nil {
		writeStoreError(w, err) // unknown id → 404
		return
	}
	writeJSON(w, http.StatusOK, wh)
}

// *bool (pointer) so we can tell "enabled": false apart from "enabled" missing.
type setEnabledRequest struct {
	Enabled *bool `json:"enabled"`
}

// setWebhookEnabled handles PATCH /webhooks/{id} with {"enabled": true|false}.
func (h *Handler) setWebhookEnabled(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r) // check the id first: no need to read the body if it is bad
	if !ok {
		return
	}
	var req setEnabledRequest
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	if req.Enabled == nil {
		writeError(w, http.StatusBadRequest, "enabled is required (true or false)")
		return
	}

	wh, err := h.store.SetWebhookEnabled(r.Context(), id, *req.Enabled)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, wh)
}

func (h *Handler) deleteWebhook(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if err := h.store.DeleteWebhook(r.Context(), id); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent) // 204 = done, nothing to send back
}

/*-----------Events-------------*/
type createEventRequest struct {
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

func (h *Handler) createEvent(w http.ResponseWriter, r *http.Request) {
	var req createEventRequest
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.EventType = strings.TrimSpace(req.EventType)
	if req.EventType == "" {
		writeError(w, http.StatusBadRequest, "event_type is required")
		return
	}
	// A missing payload is empty; "payload": null is stored as the text "null".
	if len(req.Payload) == 0 || string(req.Payload) == "null" {
		writeError(w, http.StatusBadRequest, "payload is required")
		return
	}
	event, n, err := h.store.CreateEvent(r.Context(), req.EventType, req.Payload)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	// 202 Accepted = saved now, delivered later by the worker.
	writeJSON(w, http.StatusAccepted, map[string]any{"event": event, "deliveries_created": n})
}

func (h *Handler) listEvents(w http.ResponseWriter, r *http.Request) {
	events, err := h.store.ListEvents(r.Context())
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, events)
}

func (h *Handler) listEventDeliveries(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	if _, err := h.store.GetEvent(r.Context(), id); err != nil {
		writeStoreError(w, err)
		return
	}
	deliveries, err := h.store.ListDeliveriesForEvent(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, deliveries)
}

func (h *Handler) deliveryWithAttempts(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	d, err := h.store.GetDelivery(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	attempts, err := h.store.GetDeliveryAttempt(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"delivery": d, "attempts": attempts})
}

func (h *Handler) deliveryWithRetries(w http.ResponseWriter, r *http.Request) {
	id, ok := idParam(w, r)
	if !ok {
		return
	}
	d, err := h.store.RetryDelivery(r.Context(), id)
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)

}
