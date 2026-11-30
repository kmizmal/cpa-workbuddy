package workbuddy

import (
	"sync"
	"time"
)

// admission keeps bounded, per-instance request budgets. It is not a
// distributed quota and must not be presented as one.
type admission struct {
	mu      sync.Mutex
	windows map[string][]time.Time
	running map[string]int
	polls   map[string]time.Time
}

func newAdmission() *admission {
	return &admission{windows: make(map[string][]time.Time), running: make(map[string]int), polls: make(map[string]time.Time)}
}

func (a *admission) prune(key string, now time.Time, cutoff time.Time) []time.Time {
	values := a.windows[key]
	first := 0
	for first < len(values) && !values[first].After(cutoff) {
		first++
	}
	if first > 0 {
		values = append([]time.Time(nil), values[first:]...)
	}
	if len(values) == 0 {
		delete(a.windows, key)
	} else {
		a.windows[key] = values
	}
	return values
}

func (a *admission) count(key string, now time.Time, window time.Duration) int {
	return len(a.prune(key, now, now.Add(-window)))
}

func (a *admission) charge(key string, now time.Time) {
	a.windows[key] = append(a.windows[key], now)
}

func (a *admission) remove(key string) {
	delete(a.windows, key)
	delete(a.running, key)
	delete(a.polls, key)
}

// admitChat atomically charges the applicable dimensions. Session quotas are
// omitted because the executor request carries no host-verified session ID;
// the account and instance dimensions remain enforced.
func (a *admission) reserveKeys(cfg PluginConfig, keys ...string) error {
	if cfg.AdmissionMaxKeys <= 0 {
		return nil
	}
	fresh := 0
	for _, key := range keys {
		if _, present := a.windows[key]; !present {
			fresh++
		}
	}
	if len(a.windows)+fresh > cfg.AdmissionMaxKeys {
		return failure("local_capacity_exhausted", "WorkBuddy admission table is full; retry later", 503)
	}
	return nil
}

func (a *admission) pruneStale(now time.Time) {
	for key := range a.windows {
		a.prune(key, now, now.Add(-time.Hour))
	}
}

func (a *admission) admitChat(cfg PluginConfig, authID string, now time.Time) (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if authID == "" {
		return nil, failure("invalid_credentials", "WorkBuddy account identity is required", 400)
	}
	a.pruneStale(now)
	if err := a.reserveKeys(cfg, "chat:auth:minute:"+authID, "chat:auth:hour:"+authID); err != nil {
		return nil, err
	}
	globalRun, authRun := a.running["chat:global"], a.running["chat:auth:"+authID]
	if globalRun >= cfg.ChatGlobalConcurrency {
		return nil, failure("local_concurrency_busy", "WorkBuddy instance chat concurrency is saturated", 429)
	}
	if authRun >= cfg.ChatAuthConcurrency {
		return nil, failure("local_concurrency_busy", "WorkBuddy account chat concurrency is saturated", 429)
	}
	if a.count("chat:global:minute", now, time.Minute) >= cfg.ChatGlobalPerMinute ||
		a.count("chat:auth:minute:"+authID, now, time.Minute) >= cfg.ChatAuthPerMinute {
		return nil, failure("local_rate_limited", "WorkBuddy request budget is exhausted; retry shortly", 429)
	}
	if a.count("chat:global:hour", now, time.Hour) >= cfg.ChatGlobalPerHour ||
		a.count("chat:auth:hour:"+authID, now, time.Hour) >= cfg.ChatAuthPerHour {
		return nil, failure("local_rate_limited", "WorkBuddy hourly request budget is exhausted", 429)
	}
	a.charge("chat:global:minute", now)
	a.charge("chat:auth:minute:"+authID, now)
	a.charge("chat:global:hour", now)
	a.charge("chat:auth:hour:"+authID, now)
	a.running["chat:global"] = globalRun + 1
	a.running["chat:auth:"+authID] = authRun + 1
	released := false
	return func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		if released {
			return
		}
		released = true
		if a.running["chat:global"] > 0 {
			a.running["chat:global"]--
		}
		if a.running["chat:auth:"+authID] > 0 {
			a.running["chat:auth:"+authID]--
		}
	}, nil
}

func (a *admission) admitLoginStart(cfg PluginConfig, now time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneStale(now)
	if err := a.reserveKeys(cfg, "login:start"); err != nil {
		return err
	}
	if a.count("login:start", now, time.Minute) >= cfg.LoginStartPerMinute {
		return failure("login_busy", "too many browser logins; retry shortly", 429)
	}
	a.charge("login:start", now)
	return nil
}

func (a *admission) admitLoginPoll(cfg PluginConfig, sessionKey string, now time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneStale(now)
	if err := a.reserveKeys(cfg, "login:poll"); err != nil {
		return err
	}
	last := a.polls[sessionKey]
	if !last.IsZero() && now.Sub(last) < time.Duration(cfg.LoginPollMinIntervalMS)*time.Millisecond {
		return failure("login_poll_busy", "browser sign-in is being checked too frequently", 429)
	}
	if a.count("login:poll", now, time.Minute) >= cfg.LoginPollPerMinute {
		return failure("login_busy", "too many browser sign-in checks; retry shortly", 429)
	}
	a.polls[sessionKey] = now
	a.charge("login:poll", now)
	return nil
}

func (a *admission) forgetSession(sessionKey string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.polls, sessionKey)
}
