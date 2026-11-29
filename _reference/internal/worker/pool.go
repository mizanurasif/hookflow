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

const (
	pollInterval    = 500 * time.Millisecond
	maxResponseBody = 4 << 10 // read at most 4 KB of the receiver's answer
)

type Pool struct {
	store   *store.MemoryStore
	client  *http.Client
	workers int
	logger  *slog.Logger
}

func NewPool(s *store.MemoryStore, workers int, logger *slog.Logger) *Pool {
	client := &http.Client{
		Timeout: 10 * time.Second,
		// Don't follow redirects: a 3xx is treated as a permanent failure.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	return &Pool{store: s, client: client, workers: workers, logger: logger}
}

// Run starts the workers and blocks until ctx is cancelled and all of them have stopped.
func (p *Pool) Run(ctx context.Context) {
	var wg sync.WaitGroup
	for i := 1; i <= p.workers; i++ {
		wg.Go(func() { p.loop(ctx, i) })
	}
	p.logger.Info("worker pool started", "workers", p.workers)
	wg.Wait()
	p.logger.Info("worker pool stopped")
}

func (p *Pool) loop(ctx context.Context, id int) {
	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		// Work through everything that is due right now.
		for ctx.Err() == nil {
			job, ok := p.store.ClaimDue(time.Now().UTC())
			if !ok {
				break
			}
			// WithoutCancel: if shutdown starts mid-send, finish this job anyway.
			p.process(context.WithoutCancel(ctx), id, job)
		}

		select {
		case <-ctx.Done():
			return // stop claiming new work
		case <-ticker.C:
		}
	}
}

func (p *Pool) process(ctx context.Context, workerID int, job models.DeliveryJob) {
	log := p.logger.With(
		"worker", workerID,
		"delivery_id", job.DeliveryID,
		"event_id", job.EventID,
		"webhook_id", job.WebhookID,
		"attempt", job.Attempt,
	)

	start := time.Now()
	code, body, retryAfter, sendErr := p.send(ctx, job)
	duration := time.Since(start)

	status, next := Decide(job.Attempt, job.MaxAttempts, code, sendErr, retryAfter, time.Now().UTC())

	res := store.Result{Status: status, NextAttemptAt: next, DurationMs: duration.Milliseconds()}
	if sendErr != nil {
		msg := sendErr.Error()
		res.Error = &msg
	} else {
		res.StatusCode = &code
		res.ResponseBody = &body
	}
	if err := p.store.SaveResult(job.DeliveryID, res); err != nil {
		log.Warn("could not save result", "error", err)
		return
	}

	log.Info("delivery attempt",
		"status_code", code,
		"error", errString(sendErr),
		"result", status,
		"duration_ms", duration.Milliseconds(),
		"next_attempt_at", next,
	)
}

// send does one HTTP POST. It returns the status code, the (cut) response body,
// the Retry-After wait if the receiver sent one, and an error for timeouts or
// connection problems.
func (p *Pool) send(ctx context.Context, job models.DeliveryJob) (int, string, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, job.URL, bytes.NewReader(job.Payload))
	if err != nil {
		return 0, "", 0, err
	}
	ts := strconv.FormatInt(time.Now().Unix(), 10)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "HookFlow/0.1")
	req.Header.Set("X-HookFlow-Event", job.EventType)
	req.Header.Set("X-HookFlow-Delivery", job.DeliveryID)
	req.Header.Set("X-HookFlow-Timestamp", ts)
	req.Header.Set("X-HookFlow-Signature", Sign(job.Secret, ts, job.Payload))

	resp, err := p.client.Do(req)
	if err != nil {
		return 0, "", 0, err
	}
	defer resp.Body.Close()

	b, _ := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody))
	return resp.StatusCode, string(b), parseRetryAfter(resp.Header.Get("Retry-After")), nil
}

// parseRetryAfter understands the "seconds" form, e.g. "Retry-After: 10".
func parseRetryAfter(v string) time.Duration {
	n, err := strconv.Atoi(v)
	if err != nil || n <= 0 {
		return 0
	}
	return time.Duration(n) * time.Second
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
