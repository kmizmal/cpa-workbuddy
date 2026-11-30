package workbuddy

import (
	"net/http"
	"strconv"
	"strings"
	"time"
)

// Longer advertised waits require operator review, never an earlier retry.
const maxRetryAfter = 24 * time.Hour

type retryWait struct {
	until  time.Time
	review bool
}

func parseRetryWait(value string, now time.Time) retryWait {
	value = strings.TrimSpace(value)
	if len(value) == 0 || len(value) > 128 || !safeValue(value) {
		return retryWait{}
	}
	if strings.Trim(value, "0123456789") == "" {
		seconds, err := strconv.ParseUint(value, 10, 64)
		if err != nil || seconds > uint64(maxRetryAfter/time.Second) {
			return retryWait{review: true}
		}
		if seconds != 0 {
			return retryWait{until: now.Add(time.Duration(seconds) * time.Second)}
		}
		return retryWait{}
	}
	deadline, err := http.ParseTime(value)
	if err != nil || !deadline.After(now) {
		return retryWait{}
	}
	if deadline.Sub(now) > maxRetryAfter {
		return retryWait{review: true}
	}
	return retryWait{until: deadline}
}

func responseRetryWait(headers map[string][]string, now time.Time) retryWait {
	var wait retryWait
	for name, values := range headers {
		if !strings.EqualFold(name, "Retry-After") {
			continue
		}
		for _, value := range values {
			wait = wait.merge(parseRetryWait(value, now))
		}
	}
	return wait
}

func (wait retryWait) merge(other retryWait) retryWait {
	if wait.review || other.review {
		return retryWait{review: true}
	}
	if other.until.After(wait.until) {
		return other
	}
	return wait
}

func (wait retryWait) active(now time.Time) bool {
	return wait.review || wait.until.After(now)
}

func (wait retryWait) seconds(now time.Time) int64 {
	if wait.review || !wait.until.After(now) {
		return 0
	}
	return int64((wait.until.Sub(now) + time.Second - 1) / time.Second)
}

func (wait retryWait) apply(detail *Error, now time.Time) *Error {
	if wait.review {
		out := retryReviewRequired()
		out.UpstreamCode = detail.UpstreamCode
		return out
	}
	detail.RetryAfter = formatRetryAfterSeconds(wait.seconds(now))
	return detail
}

func retryReviewRequired() *Error {
	return failure("retry_review_required", "WorkBuddy requested a wait outside the supported interval; operator review is required", http.StatusServiceUnavailable)
}

func formatRetryAfterSeconds(seconds int64) string {
	if seconds <= 0 {
		return ""
	}
	return strconv.FormatInt(seconds, 10)
}

// Only wait-capable HTTP faults carry scheduling hints. A policy, channel,
// permission or credential rejection remains terminal without a retry hint.
func rateLimitWait(wait retryWait, status int, now time.Time) retryWait {
	if status == http.StatusTooManyRequests && !wait.active(now) {
		return retryWait{until: now.Add(cooldownDefault)}
	}
	return wait
}

func waitableHTTPStatus(status int) bool {
	return status == http.StatusTooManyRequests || status == http.StatusRequestTimeout || status == http.StatusServiceUnavailable || status == http.StatusGatewayTimeout
}

// retryDelay and retryAfterValue cover a single header value where callers
// cannot act on an indefinite review decision.
func retryDelay(value string, now time.Time) (time.Duration, bool) {
	wait := parseRetryWait(value, now)
	if !wait.until.After(now) {
		return 0, false
	}
	return wait.until.Sub(now), true
}

func retryAfterValue(value string, now time.Time) string {
	return formatRetryAfterSeconds(parseRetryWait(value, now).seconds(now))
}
