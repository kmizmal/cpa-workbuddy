package workbuddy

import (
	"strconv"
	"sync"
	"time"
)

const (
	cooldownDefault = 30 * time.Second
	cooldownMaxKeys = 4096
)

// cooldown tracks short, scoped waits created only by confirmed upstream
// evidence. It never turns an ordinary 401/403 into an account restriction.
type cooldown struct {
	mu    sync.Mutex
	until map[string]time.Time
}

func newCooldown() *cooldown {
	return &cooldown{until: make(map[string]time.Time)}
}

func cooldownAccountKey(authID string) string { return "account:" + authID }

func cooldownModelKey(site, model string) string { return "model:" + site + ":" + model }

const cooldownChatRouteKey = "route:chat"

// wait returns a bounded 429 error when any supplied scope is still cooling.
func (c *cooldown) wait(now time.Time, keys ...string) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var until time.Time
	for _, key := range keys {
		if at, ok := c.until[key]; ok && at.After(now) && at.After(until) {
			until = at
		}
	}
	if until.IsZero() {
		return nil
	}
	seconds := int64((until.Sub(now) + time.Second - 1) / time.Second)
	detail := failure("local_cooldown", "WorkBuddy is cooling down after a rate-limit response", 429)
	detail.RetryAfter = formatRetryAfterSeconds(seconds)
	return detail
}

// hold extends a scope to at least until. Existing longer waits win.
func (c *cooldown) hold(key string, until time.Time, now time.Time) {
	if c == nil || key == "" || !until.After(now) {
		return
	}
	if until.Sub(now) > maxRetryAfter {
		until = now.Add(maxRetryAfter)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if existing, ok := c.until[key]; ok && existing.After(until) {
		return
	}
	if len(c.until) >= cooldownMaxKeys {
		c.pruneLocked(now)
		if len(c.until) >= cooldownMaxKeys {
			return
		}
	}
	c.until[key] = until
}

func (c *cooldown) pruneLocked(now time.Time) {
	for key, until := range c.until {
		if !until.After(now) {
			delete(c.until, key)
		}
	}
}

func formatRetryAfterSeconds(seconds int64) string {
	if seconds <= 0 {
		return ""
	}
	return strconv.FormatInt(seconds, 10)
}

// holdChatCooldown applies only the scope proven by the classified response.
// A supplied Retry-After extends the wait; it never shortens it.
func (s *Service) holdChatCooldown(authID, site, model string, fault *Error, now time.Time) {
	if s == nil || s.cooldown == nil || fault == nil {
		return
	}
	delay, ok := retryDelay(fault.RetryAfter, now)
	switch fault.Code {
	case "soft_rate_limit":
		if !ok {
			delay = cooldownDefault
		}
		s.cooldown.hold(cooldownAccountKey(authID), now.Add(delay), now)
	case "model_busy":
		if !ok {
			delay = cooldownDefault
		}
		s.cooldown.hold(cooldownModelKey(site, model), now.Add(delay), now)
	case "rate_limit_exceeded":
		if !ok {
			delay = cooldownDefault
		}
		s.cooldown.hold(cooldownChatRouteKey, now.Add(delay), now)
	default:
		if ok {
			s.cooldown.hold(cooldownChatRouteKey, now.Add(delay), now)
		}
	}
}
