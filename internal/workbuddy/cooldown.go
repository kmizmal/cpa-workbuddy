package workbuddy

import (
	"sync"
	"time"
)

const (
	cooldownDefault            = 30 * time.Second
	cooldownMaxKeys            = 4096
	cooldownChatRouteKey       = "route:chat"
	cooldownRefreshRouteKey    = "route:refresh"
	cooldownBillingRouteKey    = "route:billing"
	cooldownLoginStartRouteKey = "route:login:start"
)

// cooldown tracks scoped, non-persistent holds for one active instance.
// Saturation never drops a live wait: new holds use a fixed per-operation route.
type cooldown struct {
	mu     sync.Mutex
	scopes map[string]retryWait
	routes map[string]retryWait
}

func newCooldown() *cooldown {
	return &cooldown{scopes: make(map[string]retryWait), routes: make(map[string]retryWait)}
}

func cooldownAccountKey(authID string) string      { return "account:" + authID }
func cooldownModelKey(siteID, model string) string { return "model:" + siteID + ":" + model }

func (c *cooldown) wait(now time.Time, route string, keys ...string) error {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	wait := c.routes[route]
	for _, key := range keys {
		wait = wait.merge(c.scopes[key])
	}
	if !wait.active(now) {
		return nil
	}
	return wait.apply(failure("local_cooldown", "WorkBuddy is waiting after an upstream response", 429), now)
}

func (c *cooldown) hold(now time.Time, wait retryWait, route, scope string) {
	if c == nil || !wait.active(now) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if scope != "" {
		if existing, ok := c.scopes[scope]; ok {
			c.scopes[scope] = existing.merge(wait)
			return
		}
		if len(c.scopes) >= cooldownMaxKeys {
			for key, existing := range c.scopes {
				if !existing.active(now) {
					delete(c.scopes, key)
				}
			}
		}
		if len(c.scopes) < cooldownMaxKeys {
			c.scopes[scope] = wait
			return
		}
	}
	c.routes[route] = c.routes[route].merge(wait)
}

func (s *Service) applyChatWait(authID, siteID, model string, fault *Error, headers map[string][]string, now time.Time) *Error {
	var scope string
	limit := false
	switch fault.Code {
	case "soft_rate_limit":
		scope, limit = cooldownAccountKey(authID), true
	case "model_busy":
		scope, limit = cooldownModelKey(siteID, model), true
	case "rate_limit_exceeded":
		limit = true
	case "upstream_queue_pending", "upstream_timeout", "upstream_unavailable":
		// No implicit retries or polling. Honor explicit waiting only.
	default:
		return fault
	}
	wait := responseRetryWait(headers, now)
	if !wait.active(now) && limit {
		// Enforce a conservative local wait even without a valid source hint,
		// but do not change the upstream error's advertised hint.
		s.cooldown.hold(now, retryWait{until: now.Add(cooldownDefault)}, cooldownChatRouteKey, scope)
		return fault
	}
	s.cooldown.hold(now, wait, cooldownChatRouteKey, scope)
	return wait.apply(fault, now)
}
