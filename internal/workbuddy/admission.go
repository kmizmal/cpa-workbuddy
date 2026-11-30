package workbuddy

import (
	"strings"
	"sync"
	"time"
)

// admission holds bounded, per-instance request budgets, not distributed quotas.
type admission struct {
	mu      sync.Mutex
	windows map[string][]time.Time
	running map[string]int
	polls   map[string]time.Time
}

func newAdmission() *admission {
	return &admission{windows: make(map[string][]time.Time), running: make(map[string]int), polls: make(map[string]time.Time)}
}

func (a *admission) prune(key string, cutoff time.Time) []time.Time {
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

func (a *admission) charge(key string, now time.Time) {
	values := a.windows[key]
	if len(values) > 0 && now.Before(values[len(values)-1]) {
		// Callers sampled the clock before taking this lock. Keep the
		// window ordered without making a concurrent admission expire early.
		now = values[len(values)-1]
	}
	a.windows[key] = append(values, now)
}

func (a *admission) reserveKeys(cfg PluginConfig, keys ...string) error {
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
		window := time.Minute
		if key == "chat:global:hour" || strings.HasPrefix(key, "chat:auth:hour:") {
			window = time.Hour
		}
		a.prune(key, now.Add(-window))
	}
}

type admissionBudget struct {
	key   string
	limit int
	span  time.Duration
}

func (a *admission) nextAdmission(budgets ...admissionBudget) time.Time {
	var next time.Time
	for _, budget := range budgets {
		values := a.windows[budget.key]
		if len(values) >= budget.limit {
			at := values[len(values)-budget.limit].Add(budget.span)
			if at.After(next) {
				next = at
			}
		}
	}
	return next
}

func budgetFailure(code, message string, next, now time.Time) *Error {
	detail := failure(code, message, 429)
	detail.RetryAfter = formatRetryAfterSeconds(int64((next.Sub(now) + time.Second - 1) / time.Second))
	return detail
}

// acquire and the returned release keep only live concurrency keys.
// The caller holds a.mu when acquiring; release acquires it separately.
func (a *admission) acquire(keys ...string) func() {
	for _, key := range keys {
		a.running[key]++
	}
	return sync.OnceFunc(func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, key := range keys {
			if a.running[key] == 1 {
				delete(a.running, key)
			} else {
				a.running[key]--
			}
		}
	})
}

// admitChat atomically charges the account and instance dimensions. There is
// no session allocation without a host-verified session identifier.
func (a *admission) admitChat(cfg PluginConfig, authID string, now time.Time) (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if authID == "" {
		return nil, failure("invalid_credentials", "WorkBuddy account identity is required", 400)
	}
	const globalRun = "chat:global"
	authRun := "chat:auth:" + authID
	if a.running[globalRun] >= cfg.ChatGlobalConcurrency {
		return nil, failure("local_concurrency_busy", "WorkBuddy instance chat concurrency is saturated", 429)
	}
	if a.running[authRun] >= cfg.ChatAuthConcurrency {
		return nil, failure("local_concurrency_busy", "WorkBuddy account chat concurrency is saturated", 429)
	}
	a.pruneStale(now)
	budgets := [...]admissionBudget{
		{"chat:global:minute", cfg.ChatGlobalPerMinute, time.Minute},
		{"chat:auth:minute:" + authID, cfg.ChatAuthPerMinute, time.Minute},
		{"chat:global:hour", cfg.ChatGlobalPerHour, time.Hour},
		{"chat:auth:hour:" + authID, cfg.ChatAuthPerHour, time.Hour},
	}
	if next := a.nextAdmission(budgets[:]...); next.After(now) {
		return nil, budgetFailure("local_rate_limited", "WorkBuddy request budget is exhausted", next, now)
	}
	if err := a.reserveKeys(cfg, budgets[0].key, budgets[1].key, budgets[2].key, budgets[3].key); err != nil {
		return nil, err
	}
	for _, budget := range budgets {
		a.charge(budget.key, now)
	}
	return a.acquire(globalRun, authRun), nil
}

func (a *admission) admitLoginStart(cfg PluginConfig, now time.Time) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.pruneStale(now)
	const key = "login:start"
	if next := a.nextAdmission(admissionBudget{key, cfg.LoginStartPerMinute, time.Minute}); next.After(now) {
		return budgetFailure("login_busy", "too many browser logins", next, now)
	}
	if err := a.reserveKeys(cfg, key); err != nil {
		return err
	}
	a.charge(key, now)
	return nil
}

// admitLoginPoll is called only while the caller owns the live session's gate.
func (a *admission) admitLoginPoll(cfg PluginConfig, sessionKey string, now time.Time) (func(), error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	const key = "login:poll"
	if a.running[key] >= cfg.LoginPollConcurrency {
		return nil, failure("login_poll_busy", "WorkBuddy login poll concurrency is saturated", 429)
	}
	a.pruneStale(now)
	if last := a.polls[sessionKey]; !last.IsZero() {
		if next := last.Add(time.Duration(cfg.LoginPollMinIntervalMS) * time.Millisecond); next.After(now) {
			return nil, budgetFailure("login_poll_busy", "browser sign-in is being checked too frequently", next, now)
		}
	}
	if next := a.nextAdmission(admissionBudget{key, cfg.LoginPollPerMinute, time.Minute}); next.After(now) {
		return nil, budgetFailure("login_busy", "too many browser sign-in checks", next, now)
	}
	if err := a.reserveKeys(cfg, key); err != nil {
		return nil, err
	}
	a.polls[sessionKey] = now
	a.charge(key, now)
	return a.acquire(key), nil
}

func (a *admission) forgetSession(sessionKey string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.polls, sessionKey)
}
