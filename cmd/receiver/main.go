// Receiver is a fake customer server for testing HookFlow.
//
//	POST /ok  -> prints the body, answers 200
//	POST /bad -> answers 400
//	POST /flaky -> answers 500 for the first 2 calls, then 200
//
// Set HOOKFLOW_SECRET to the webhook's secret to check signatures on /ok.
package main

import (
	"crypto/hmac"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"sync/atomic"

	"hookflow/internal/worker"
)

func main() {
	// The secret from the "create webhook" response. Empty = don't check.
	secret := os.Getenv("HOOKFLOW_SECRET")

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
		w.WriteHeader(http.StatusOK)
	})

	http.HandleFunc("POST /bad", func(w http.ResponseWriter, r *http.Request) {
		fmt.Printf("[bad] event=%s -> 400\n", r.Header.Get("X-HookFlow-Event"))
		w.WriteHeader(http.StatusBadRequest)
	})

	// flakyCalls counts calls to /flaky. atomic, because requests can run at the same time.
	var flakyCalls atomic.Int64

	http.HandleFunc("POST /flaky", func(w http.ResponseWriter, r *http.Request) {
		n := flakyCalls.Add(1) // 1, 2, 3, ...
		code := http.StatusOK
		if n <= 2 {
			code = http.StatusInternalServerError // first 2 calls fail
		}
		fmt.Printf("[flaky] call=%d event=%s -> %d\n", n, r.Header.Get("X-HookFlow-Event"), code)
		w.WriteHeader(code)
	})

	slog.Info("receiver starting", "addr", ":9000")
	if err := http.ListenAndServe(":9000", nil); err != nil {
		slog.Error("receiver failed", "error", err)
		os.Exit(1)
	}
}
