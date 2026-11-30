package workbuddy

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// maxRetryAfter bounds a trusted upstream wait. Values beyond this boundary are
// held at the boundary; they are never shortened into an early submission.
const maxRetryAfter = 24 * time.Hour

// retryDelay interprets only an explicit, syntactically valid Retry-After
// value. Missing, zero, negative, elapsed, overflowing and ambiguous values do
// not produce an immediate retry signal.
func retryDelay(value string, now time.Time) (time.Duration, bool) {
	value = strings.TrimSpace(value)
	if len(value) == 0 || len(value) > 128 || !safeValue(value) {
		return 0, false
	}
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil {
		if seconds == 0 {
			return 0, false
		}
		if seconds > uint64(maxRetryAfter/time.Second) {
			return maxRetryAfter, true
		}
		return time.Duration(seconds) * time.Second, true
	}
	deadline, err := http.ParseTime(value)
	if err != nil || !deadline.After(now) {
		return 0, false
	}
	delay := deadline.Sub(now)
	if delay > maxRetryAfter {
		return maxRetryAfter, true
	}
	return delay, true
}

// retryAfterValue keeps a valid upstream hint in the shape exported by the
// native RPC bridge. Invalid or already elapsed hints are dropped.
func retryAfterValue(value string, now time.Time) string {
	delay, ok := retryDelay(value, now)
	if !ok {
		return ""
	}
	return strconv.FormatInt(int64((delay+time.Second-1)/time.Second), 10)
}
