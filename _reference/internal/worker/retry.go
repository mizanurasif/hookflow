package worker

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"hookflow/internal/models"
)

// retrySchedule[i] is the wait after failed attempt i+1.
var retrySchedule = []time.Duration{1 * time.Second, 5 * time.Second, 15 * time.Second, 30 * time.Second, 60 * time.Second}

// RetryDelay returns how long to wait after the given failed attempt (1-based).
func RetryDelay(attempt int) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if attempt > len(retrySchedule) {
		return retrySchedule[len(retrySchedule)-1]
	}
	return retrySchedule[attempt-1]
}

// isRetryable says whether an HTTP status code is worth trying again.
func isRetryable(code int) bool {
	return code >= 500 || code == 408 || code == 429
}

// Decide turns the outcome of one HTTP try into the delivery's new status
// and, when it should be retried, the time of the next try.
// sendErr != nil means a timeout or connection error (no status code).
func Decide(attempt, maxAttempts, code int, sendErr error, retryAfter time.Duration, now time.Time) (string, time.Time) {
	if sendErr == nil {
		if code >= 200 && code < 300 {
			return models.StatusSuccess, time.Time{}
		}
		if !isRetryable(code) { // other 4xx, and 3xx because we don't follow redirects
			return models.StatusFailed, time.Time{}
		}
	}
	if attempt >= maxAttempts {
		return models.StatusFailed, time.Time{}
	}

	delay := RetryDelay(attempt)
	if code == 429 && retryAfter > 0 {
		delay = retryAfter // the receiver told us how long to wait
	}
	return models.StatusPending, now.Add(delay)
}

// Sign returns the value of the X-HookFlow-Signature header:
// "sha256=" + hex(HMAC-SHA256(secret, timestamp + "." + body)).
func Sign(secret, timestamp string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}
