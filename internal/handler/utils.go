package handler

import (
	"context"
	"encoding/json"
	"errors"
	"hookflow/internal/store"
	"log/slog"
	"net"
	"net/http"
	"net/url"

	"github.com/go-chi/chi/v5"
)

const maxBodyBytes = 1 << 20 // 1MB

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

// checkWebhookURL returns "" if the URL is OK, or a message for the 400 answer.
//
// SSRF protection: without it, anyone could register http://localhost:5432 or
// http://169.254.169.254 (cloud metadata) and make OUR server send requests
// into our own network. So URLs that point to private addresses are rejected,
// unless allowPrivate is true (local development with the test receiver).
func checkWebhookURL(ctx context.Context, raw string, allowPrivate bool) string {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "url must be a valid http or https URL"
	}
	if allowPrivate {
		return ""
	}

	// Turn the host name into IP addresses ("example.com" -> 93.184.215.14).
	// If the host is already an IP ("127.0.0.1"), it comes back as-is, without DNS.
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, u.Hostname())
	if err != nil || len(addrs) == 0 {
		return "cannot resolve url host"
	}
	// A host can have several IPs: one private IP is enough to reject it.
	for _, a := range addrs {
		ip := a.IP
		if ip.IsLoopback() || // 127.0.0.1, ::1 (this machine)
			ip.IsPrivate() || // 10.x, 172.16-31.x, 192.168.x (local network)
			ip.IsLinkLocalUnicast() || // 169.254.x (cloud metadata lives here)
			ip.IsLinkLocalMulticast() ||
			ip.IsUnspecified() { // 0.0.0.0, ::
			return "url points to a private or internal address"
		}
	}
	return ""
}

// validUUID reports whether s looks like a UUID: 36 characters,
// dashes at positions 8, 13, 18 and 23, and hex digits (0-9, a-f, A-F) everywhere else.
// Example: "3f2a9c1e-7b4d-4e2a-9c1e-7b4d4e2a9c1e"
func validUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

// idParam reads {id} from the URL and checks it is a UUID.
// A bad id (e.g. "nope") gets 400 here, before the store is called,
// so the database never sees it. The caller must stop when ok is false.
func idParam(w http.ResponseWriter, r *http.Request) (id string, ok bool) {
	id = chi.URLParam(r, "id")
	if !validUUID(id) {
		writeError(w, http.StatusBadRequest, "id must be a valid UUID")
		return "", false
	}
	return id, true
}

// writeStoreError maps store errors to HTTP status codes.
func writeStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, store.ErrNotFound):
		writeError(w, http.StatusNotFound, "not found")
	case errors.Is(err, store.ErrNotFailed):
		writeError(w, http.StatusConflict, err.Error())
	default:
		// Log the real error for us; the client only sees "internal error".
		slog.Error("store error", "error", err)
		writeError(w, http.StatusInternalServerError, "internal error")
	}
}
