// A tiny fake "customer" server for testing HookFlow locally.
//
//	POST /ok     -> always 200
//	POST /flaky  -> 500 for the first 2 calls, then 200 (shows retries)
//	POST /bad    -> always 400 (permanent failure, no retry)
//
// Set HOOKFLOW_SECRET to the webhook's secret to also check the signature.
package main

import (
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"sync/atomic"

	"hookflow/internal/worker"
)

func main() {
	secret := os.Getenv("HOOKFLOW_SECRET")
	var flakyCalls atomic.Int64

	handle := func(name string, status func() int) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			sig := r.Header.Get("X-HookFlow-Signature")

			check := "not checked (HOOKFLOW_SECRET not set)"
			if secret != "" {
				if worker.Sign(secret, r.Header.Get("X-HookFlow-Timestamp"), body) == sig {
					check = "VALID"
				} else {
					check = "INVALID"
				}
			}

			code := status()
			fmt.Printf("[%s] event=%s delivery=%s signature=%s -> %d\n  body: %s\n",
				name, r.Header.Get("X-HookFlow-Event"), r.Header.Get("X-HookFlow-Delivery"), check, code, body)
			w.WriteHeader(code)
		}
	}

	http.HandleFunc("POST /ok", handle("ok", func() int { return 200 }))
	http.HandleFunc("POST /bad", handle("bad", func() int { return 400 }))
	http.HandleFunc("POST /flaky", handle("flaky", func() int {
		if flakyCalls.Add(1) <= 2 {
			return 500
		}
		return 200
	}))

	log.Println("receiver listening on :9000")
	log.Fatal(http.ListenAndServe(":9000", nil))
}
