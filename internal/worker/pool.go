// Package worker runs background goroutines that deliver events to webhooks.
package worker

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"hookflow/internal/models"
	"hookflow/internal/store"
)

// Pool is a group of workers that share one store and one HTTP client.
type Pool struct {
	store   store.Store
	client  *http.Client
	workers int
}

const maxResponseBody = 4 << 10

// NewPool creates a pool with the given number of workers.
func NewPool(s store.Store, workers int) *Pool {
	//http.Client is the struct used to send HTTP requests and receive responses, offering much greater control over timeouts,
	//redirects, and connection pooling than basic helper functions like http.Get.
	//Always configure a custom http.Client with explicit timeouts in production, because http.DefaultClient has no timeout and can hang indefinitely.

	//CheckRedirect is a function field on http.Client that defines the policy for handling HTTP redirects (status codes 301, 302, 303, 307, and 308).
	//By default, Go automatically follows up to 10 consecutive redirects before returning an error. You override CheckRedirect when you want to stop redirects, inspect redirect URLs, or change how headers are copied between hops.

	// 1. Initialize a client with a timeout
	client := &http.Client{
		Timeout: 10 * time.Second, // never wait forever for a slow receiver
		// Don't follow redirects: a 3xx answer counts as a failure.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Pool{store: s, client: client, workers: workers}
}

// Run starts the workers and blocks until ctx is cancelled and all workers stop.
func (p *Pool) Run(ctx context.Context) {
	//sync.WaitGroup is a Go synchronization primitive that blocks execution until a collection of goroutines finishes.
	var wg sync.WaitGroup
	for i := 1; i <= p.workers; i++ {
		wg.Go(func() { p.loop(ctx, i) })
	}
	slog.Info("worker pool started", "workers", p.workers)
	//Blocks until the counter reaches 0
	wg.Wait()
	slog.Info("worker pool stopped")
}

// loop is what one worker does: take a job, send it, save the result, repeat.
// When there is nothing to do, it waits 500ms before checking again.
func (p *Pool) loop(ctx context.Context, id int) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	for {
		// Work through every delivery that is due right now.
		for ctx.Err() == nil {
			job, ok, err := p.store.ClaimDue(ctx, time.Now().UTC())
			if err != nil {
				// e.g. database down: log it and try again on the next tick.
				// (On Ctrl+C the query is cancelled too; that is not worth a warning.)
				if ctx.Err() == nil {
					slog.Warn("could not claim delivery", "worker", id, "error", err)
				}
				break
			}
			if !ok {
				break // nothing to do
			}
			// WithoutCancel: if Ctrl+C comes mid-send, still finish this job.
			p.process(context.WithoutCancel(ctx), id, job)
		}

		select {
		//Done() returns a read-only channel (<-chan struct{}) that closes when a context.Context is canceled or its deadline expires.
		case <-ctx.Done():
			return // shutting down: stop taking new jobs
		case <-ticker.C:
		}
	}
}

// process sends one delivery and saves success or failed.

func (p *Pool) process(ctx context.Context, workerID int, job models.DeliveryJob) {
	// logger adds these fields to every line it writes, so no log line here can miss them.
	logger := slog.With(
		"worker", workerID,
		"delivery_id", job.DeliveryID,
		"event_id", job.EventID,
		"webhook_id", job.WebhookID,
		"attempt", job.Attempt,
	)

	// Measure how long the receiver takes to answer.
	start := time.Now()
	statusCode, responseBody, retryAfter, err := p.send(ctx, job)
	durationMs := time.Since(start).Milliseconds()

	status, nextAttemptAt := Decide(job.Attempt, job.MaxAttempts, statusCode, err, retryAfter, time.Now().UTC())
	var codePtr *int
	var bodyPtr, errPtr *string
	msg := ""
	if err != nil {
		msg = err.Error() // "=" not ":=", so we fill the msg above (used in the log)
		errPtr = &msg     // no answer: only the error
	} else {
		codePtr = &statusCode // got an answer: code + body
		bodyPtr = &responseBody
	}
	if err := p.store.SaveResult(ctx, job.DeliveryID, status, codePtr, nextAttemptAt, bodyPtr, errPtr, durationMs); err != nil {
		logger.Warn("could not save result", "error", err)
		return
	}

	logger.Info("delivery attempt",
		"status_code", statusCode,
		"result", status,
		"duration_ms", durationMs,
		"error", msg,
	)
}

// send POSTs the payload to the webhook URL and returns the HTTP status code.
func (p *Pool) send(ctx context.Context, job models.DeliveryJob) (int, string, time.Duration, error) {
	// 2. Create a custom request
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, job.URL, bytes.NewReader(job.Payload))
	if err != nil {
		return 0, "", 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-HookFlow-Event", job.EventType)
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("X-HookFlow-Timestamp", ts)
	req.Header.Set("X-HookFlow-Signature", Sign(job.Secret, ts, job.Payload))
	req.Header.Set("X-HookFlow-Delivery", job.DeliveryID) //the delivery ID, so the receiver can spot duplicates
	// 3. Execute the request
	resp, err := p.client.Do(req)
	if err != nil {
		return 0, "", 0, err
	}
	// 4. Always close the response body to prevent memory leaks
	defer resp.Body.Close()

	//5. read the response
	// Read (at most 4 KB of) the body so the connection can be reused.
	//_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4<<10))

	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	return resp.StatusCode, string(b), parseRetryAfter(resp.Header.Get("Retry-After")), nil

	/*
		we don't trust the receiver. A webhook URL can point at any server, and that server decides how big its answer is.

		What could go wrong with reading the whole body:
		- A broken or malicious receiver could send 5 GB, or a stream that never ends.
		- The worker would keep downloading until the 10-second timeout. That wastes time and bandwidth, and the worker isn't delivering anything else meanwhile.
		- With 3 workers, three bad receivers could block every delivery.

		We only need the status code (200, 400, 500…), and that arrives before the body. The body isn't needed at all.

		Then why read anything? Go keeps the TCP connection open and reuses it for the next request, but only if you read the body to the end and then close it. Reuse is faster, because the next request to that receiver skips the connection setup.
	*/
}

func parseRetryAfter(v string) time.Duration {
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}
