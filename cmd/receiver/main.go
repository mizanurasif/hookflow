// Receiver is a fake customer server for testing HookFlow.
//
//	POST /ok       -> prints the body, answers 200
//	POST /bad      -> answers 400
//	POST /flaky    -> answers 500 for the first 2 calls, then 200
//	GET  /received -> the last requests it got, as JSON (for the demo UI)
//
// Set HOOKFLOW_SECRET to the webhook's secret to check signatures on /ok.
package main

import (
	"crypto/hmac"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"hookflow/internal/worker"
)

// received is one request this server got.
type received struct {
	Time      time.Time `json:"time"`
	Path      string    `json:"path"`
	Event     string    `json:"event"`
	Status    int       `json:"status"`    // the code we answered
	Signature string    `json:"signature"` // VALID, INVALID or "not checked"
	Body      string    `json:"body"`
}

// receivedLog keeps the last requests. Many requests run at the same time,
// so the mutex makes sure only one goroutine touches the slice at once.
type receivedLog struct {
	mu    sync.Mutex
	items []received
}

const maxItems = 50

func (l *receivedLog) add(r received) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.items = append(l.items, r)
	if len(l.items) > maxItems {
		l.items = l.items[len(l.items)-maxItems:] // keep only the newest
	}
}

// list returns a copy, so the caller can use it after the lock is released.
func (l *receivedLog) list() []received {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make([]received, len(l.items))
	copy(out, l.items)
	return out
}

func main() {
	// The secret from the "create webhook" response. Empty = don't check.
	secret := os.Getenv("HOOKFLOW_SECRET")
	var history receivedLog

	// record saves one request in the history.
	record := func(r *http.Request, status int, signature string, body []byte) {
		history.add(received{
			Time:      time.Now(),
			Path:      r.URL.Path,
			Event:     r.Header.Get("X-HookFlow-Event"),
			Status:    status,
			Signature: signature,
			Body:      string(body),
		})
	}

	http.HandleFunc("POST /ok", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		check := "not checked (HOOKFLOW_SECRET not set)"
		if secret != "" {
			// Make the signature ourselves, with the same secret, timestamp and body.
			want := worker.Sign(secret, r.Header.Get("X-HookFlow-Timestamp"), body)
			got := r.Header.Get("X-HookFlow-Signature")

			// hmac.Equal takes the same time whether they match or not,
			// so an attacker can't guess the signature byte by byte from timing.
			if hmac.Equal([]byte(want), []byte(got)) {
				check = "VALID"
			} else {
				check = "INVALID"
			}
		}

		fmt.Printf("[ok] event=%s signature=%s body=%s\n", r.Header.Get("X-HookFlow-Event"), check, body)
		record(r, http.StatusOK, check, body)
		w.WriteHeader(http.StatusOK)
	})

	http.HandleFunc("POST /bad", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		fmt.Printf("[bad] event=%s -> 400\n", r.Header.Get("X-HookFlow-Event"))
		record(r, http.StatusBadRequest, "", body)
		w.WriteHeader(http.StatusBadRequest)
	})

	// flakyCalls counts calls to /flaky. atomic, because requests can run at the same time.
	var flakyCalls atomic.Int64

	http.HandleFunc("POST /flaky", func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		n := flakyCalls.Add(1) // 1, 2, 3, ...
		code := http.StatusOK
		if n <= 2 {
			code = http.StatusInternalServerError // first 2 calls fail
		}
		fmt.Printf("[flaky] call=%d event=%s -> %d\n", n, r.Header.Get("X-HookFlow-Event"), code)
		record(r, code, "", body)
		w.WriteHeader(code)
	})

	http.HandleFunc("GET /received", func(w http.ResponseWriter, r *http.Request) {
		// The UI page comes from :8080 and this server is :9000, a different "origin".
		// The browser only lets the page read this answer if we allow it here.
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Content-Type", "application/json")
		json.NewEncoder(w).Encode(history.list())
	})

	slog.Info("receiver starting", "addr", ":9000")
	if err := http.ListenAndServe(":9000", nil); err != nil {
		slog.Error("receiver failed", "error", err)
		os.Exit(1)
	}
}
