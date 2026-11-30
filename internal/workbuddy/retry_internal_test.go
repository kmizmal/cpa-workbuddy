package workbuddy

import (
	"net/http"
	"testing"
	"time"
)

func TestRetryDelayAcceptsOnlyForwardLookingValues(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name  string
		value string
		want  time.Duration
		ok    bool
	}{
		{"seconds", "7", 7 * time.Second, true},
		{"zero", "0", 0, false},
		{"negative", "-1", 0, false},
		{"garbage", "soon", 0, false},
		{"past-date", now.Add(-time.Minute).Format(http.TimeFormat), 0, false},
		{"future-date", now.Add(30 * time.Minute).Format(http.TimeFormat), 30 * time.Minute, true},
		{"oversized", "999999999", maxRetryAfter, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := retryDelay(tc.value, now)
			if ok != tc.ok || got != tc.want {
				t.Fatalf("retryDelay(%q) = %v, %v; want %v, %v", tc.value, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestRetryAfterValueDropsElapsedDate(t *testing.T) {
	now := time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)
	if got := retryAfterValue(now.Add(-time.Second).Format(http.TimeFormat), now); got != "" {
		t.Fatalf("elapsed date = %q", got)
	}
	if got := retryAfterValue("00017", now); got != "17" {
		t.Fatalf("padded seconds = %q", got)
	}
}
