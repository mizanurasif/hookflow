// Package handler turns HTTP requests into store calls and back into JSON.
package handler

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"hookflow/internal/models"
	"hookflow/internal/store"
)

const maxBodyBytes = 1 << 20 // 1 MB

type Handler struct {
	store *store.MemoryStore
}

func New(s *store.MemoryStore) *Handler {
	return &Handler{store: s}
}

// Routes builds the router with every endpoint.
func (h *Handler) Routes() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID, middleware.Recoverer)

	r.Get("/health", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "storage": "memory"})
	})

	r.Route("/api/v1", func(r chi.Router) {
		r.Post("/webhooks", h.createWebhook)
		r.Get("/webhooks", h.listWebhooks)
		r.Get("/webhooks/{id}", h.getWebhook)
		r.Delete("/webhooks/{id}", h.deleteWebhook)

		r.Post("/events", h.createEvent)
		r.Get("/events", h.listEvents)
		r.Get("/events/{id}", h.getEvent)
		r.Get("/events/{id}/deliveries", h.listEventDeliveries)

		r.Get("/deliveries/{id}", h.getDelivery)
		r.Post("/deliveries/{id}/retry", h.retryDelivery)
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
	var req createWebhookRequest
	if err := readJSON(w, r, &req); err != nil {
		writeError(w, http.StatusBadRequest, err.Error())
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	if !validURL(req.URL) {
		writeError(w, http.StatusBadRequest, "url must be a valid http or https URL")
		return
	}

	secret := "whsec_" + rand.Text() // random, unguessable
	wh := h.store.CreateWebhook(req.Name, req.URL, secret)
	writeJSON(w, http.StatusCreated, createWebhookResponse{Webhook: wh, Secret: wh.Secret})
}

func (h *Handler) listWebhooks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.store.ListWebhooks())
}

func (h *Handler) getWebhook(w http.ResponseWriter, r *http.Request) {
	wh, err := h.store.GetWebhook(chi.URLParam(r, "id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, wh)
}

func (h *Handler) deleteWebhook(w http.ResponseWriter, r *http.Request) {
	if err := h.store.DeleteWebhook(chi.URLParam(r, "id")); err != nil {
		writeStoreError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------- events ----------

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
	if len(req.Payload) == 0 || string(req.Payload) == "null" {
		writeError(w, http.StatusBadRequest, "payload is required")
		return
	}

	event, n := h.store.CreateEvent(req.EventType, req.Payload)
	// 202 Accepted = "saved, will be delivered later". We never call receivers here.
	writeJSON(w, http.StatusAccepted, map[string]any{"event": event, "deliveries_created": n})
}

func (h *Handler) listEvents(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, h.store.ListEvents())
}

func (h *Handler) getEvent(w http.ResponseWriter, r *http.Request) {
	e, err := h.store.GetEvent(chi.URLParam(r, "id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, e)
}

func (h *Handler) listEventDeliveries(w http.ResponseWriter, r *http.Request) {
	id := chi.URLParam(r, "id")
	if _, err := h.store.GetEvent(id); err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, h.store.ListDeliveriesForEvent(id))
}

// ---------- deliveries ----------

func (h *Handler) getDelivery(w http.ResponseWriter, r *http.Request) {
	d, attempts, err := h.store.GetDelivery(chi.URLParam(r, "id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"delivery": d, "attempts": attempts})
}

func (h *Handler) retryDelivery(w http.ResponseWriter, r *http.Request) {
	d, err := h.store.RetryDelivery(chi.URLParam(r, "id"))
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d)
}

// ---------- JSON helpers ----------

func readJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxBodyBytes)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		return errors.New("invalid JSON body")
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeError(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"error": msg})
}

// writeStoreError maps store errors to HTTP status codes.
func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, store.ErrNotFailed):
		writeError(w, http.StatusConflict, err.Error())
	default:
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}

func validURL(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != ""
}
