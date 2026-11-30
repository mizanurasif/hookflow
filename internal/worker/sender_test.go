package worker

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"hookflow/internal/models"
)

// testJob returns a job that sends to url. The store is not needed: send only does HTTP.
func testJob(url string) models.DeliveryJob {
	return models.DeliveryJob{
		DeliveryID: "d-1",
		EventType:  "order.created",
		Payload:    []byte(`{"order_id":42}`),
		URL:        url,
		Secret:     "whsec_test",
	}
}

// httptest.NewServer starts a real HTTP server on a free local port.
// Our handler function decides what the "receiver" answers.

func TestSend2xxWithHeadersAndSignature(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)

		if string(body) != `{"order_id":42}` {
			t.Errorf("body = %s", body)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		if got := r.Header.Get("X-HookFlow-Event"); got != "order.created" {
			t.Errorf("X-HookFlow-Event = %q", got)
		}
		if got := r.Header.Get("X-HookFlow-Delivery"); got != "d-1" {
			t.Errorf("X-HookFlow-Delivery = %q", got)
		}
		// Check the signature the same way a real receiver would.
		want := Sign("whsec_test", r.Header.Get("X-HookFlow-Timestamp"), body)
		if got := r.Header.Get("X-HookFlow-Signature"); got != want {
			t.Errorf("signature = %q, want %q", got, want)
		}

		w.WriteHeader(http.StatusOK)
		w.Write([]byte("thanks"))
	}))
	defer srv.Close()

	p := NewPool(nil, 1)
	code, body, _, err := p.send(context.Background(), testJob(srv.URL))
	if err != nil {
		t.Fatalf("send error: %v", err)
	}
	if code != http.StatusOK {
		t.Errorf("code = %d, want 200", code)
	}
	if body != "thanks" {
		t.Errorf("response body = %q, want %q", body, "thanks")
	}
}

func TestSend5xxIsNotAnError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer srv.Close()

	// A 5xx is still an answer: send returns the code, and Decide turns it into a retry.
	code, _, _, err := NewPool(nil, 1).send(context.Background(), testJob(srv.URL))
	if err != nil {
		t.Fatalf("send error: %v", err)
	}
	if code != http.StatusServiceUnavailable {
		t.Errorf("code = %d, want 503", code)
	}
}

func TestSendReadsRetryAfter(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "7")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv.Close()

	code, _, retryAfter, err := NewPool(nil, 1).send(context.Background(), testJob(srv.URL))
	if err != nil {
		t.Fatalf("send error: %v", err)
	}
	if code != http.StatusTooManyRequests || retryAfter != 7*time.Second {
		t.Errorf("got code %d retryAfter %v, want 429 and 7s", code, retryAfter)
	}
}

func TestSendTimeout(t *testing.T) {
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-done // a slow receiver: never answers until the test ends
	}))
	defer srv.Close()
	defer close(done) // runs first (defers run last-in, first-out), so Close doesn't wait

	p := NewPool(nil, 1)
	p.client.Timeout = 100 * time.Millisecond // the real 10s would make the test slow

	start := time.Now()
	_, _, _, err := p.send(context.Background(), testJob(srv.URL))
	if err == nil {
		t.Fatal("want a timeout error, got nil")
	}
	if time.Since(start) > time.Second {
		t.Errorf("send took %v: the timeout did not stop it", time.Since(start))
	}
}

func TestSendDoesNotFollowRedirects(t *testing.T) {
	targetCalled := false
	mux := http.NewServeMux()
	mux.HandleFunc("/start", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/target", http.StatusFound) // 302
	})
	mux.HandleFunc("/target", func(w http.ResponseWriter, r *http.Request) {
		targetCalled = true
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	code, _, _, err := NewPool(nil, 1).send(context.Background(), testJob(srv.URL+"/start"))
	if err != nil {
		t.Fatalf("send error: %v", err)
	}
	if code != http.StatusFound {
		t.Errorf("code = %d, want 302", code)
	}
	if targetCalled {
		t.Error("the redirect was followed, but it must not be")
	}
}

func TestSendReadsAtMost4KB(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(strings.Repeat("x", 10_000))) // 10 KB answer
	}))
	defer srv.Close()

	_, body, _, err := NewPool(nil, 1).send(context.Background(), testJob(srv.URL))
	if err != nil {
		t.Fatalf("send error: %v", err)
	}
	if len(body) != maxResponseBody {
		t.Errorf("read %d bytes, want %d", len(body), maxResponseBody)
	}
}
