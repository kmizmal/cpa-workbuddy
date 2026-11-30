package workbuddy

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
	"slices"
	"time"
)

// SchedulerStatus exposes the daily auto-checkin / daily-bonus schedule state.
type SchedulerStatus struct {
	Enabled        bool       `json:"enabled"`
	AnchorTime     string     `json:"anchor_time"`
	JitterRange    string     `json:"jitter_range"`
	NextRunAt      *time.Time `json:"next_run_at,omitempty"`
	LastRunAt      *time.Time `json:"last_run_at,omitempty"`
	LastRunSummary string     `json:"last_run_summary,omitempty"`
	Running        bool       `json:"running"`
	ScopeRequired  bool       `json:"scope_required,omitempty"`
	PausedReason   string     `json:"paused_reason,omitempty"`
}

// EnsureScheduler starts the lifecycle-owned daily scheduler once a host callback is bound.
func (s *Service) EnsureScheduler(call func(string, []byte) ([]byte, error)) {
	if call == nil {
		return
	}
	s.bindHostCall(call)

	s.mu.Lock()
	closed := s.closed
	if closed {
		s.mu.Unlock()
		return
	}
	s.schedMu.Lock()
	if s.schedStarted {
		s.schedMu.Unlock()
		s.mu.Unlock()
		s.wakeScheduler()
		return
	}
	s.schedStarted = true
	s.jobs.Add(1)
	s.schedMu.Unlock()
	s.mu.Unlock()

	go func() {
		defer s.jobs.Done()
		s.runSchedulerLoop()
	}()
}

// SchedulerSnapshot returns the current daily scheduler status.
func (s *Service) SchedulerSnapshot() SchedulerStatus {
	cfg := s.Config()
	s.schedMu.Lock()
	defer s.schedMu.Unlock()
	st := s.schedState
	st.Enabled = cfg.AutoCheckinEnabled && len(cfg.AutoCheckinAuths) > 0
	st.ScopeRequired = cfg.AutoCheckinEnabled && len(cfg.AutoCheckinAuths) == 0
	st.PausedReason = ""
	if st.ScopeRequired {
		st.PausedReason = "auto_checkin_scope_required"
	}
	st.AnchorTime = cfg.AutoCheckinTime
	st.JitterRange = "±3h"
	return st
}

func (s *Service) wakeScheduler() {
	if s.schedWake == nil {
		return
	}
	select {
	case s.schedWake <- struct{}{}:
	default:
	}
}

type scheduledIdentityState struct {
	windowDay     string
	submissionDay string
}

func (s *Service) runSchedulerLoop() {
	var completedDay string
	var nextAllowed time.Time
	// Retain completed or uncertain submissions across a replan.
	handled := make(map[string]scheduledIdentityState)
	for s.execCtx.Err() == nil {
		cfg := s.Config()
		if !cfg.AutoCheckinEnabled || len(cfg.AutoCheckinAuths) == 0 {
			s.waitScheduledUntil(time.Time{}, time.Time{}, cfg)
			continue
		}
		window := nextDailyWindow(time.Now(), cfg.AutoCheckinTime, completedDay)
		if !s.waitScheduledUntil(window.start, window.start, cfg) {
			continue
		}
		if s.runScheduledWindow(window, cfg, handled, &nextAllowed) {
			completedDay = window.day
			today := time.Now().In(beijingLocation).Format(time.DateOnly)
			for id, state := range handled {
				if state.windowDay <= completedDay && state.submissionDay < today {
					delete(handled, id)
				}
			}
		}
	}
}

// waitScheduledUntil leaves an unchanged plan intact across unrelated wakes
// (the host can rebind its callback on any runtime invocation).
func (s *Service) waitScheduledUntil(at, nextRun time.Time, cfg PluginConfig) bool {
	s.schedMu.Lock()
	s.schedState.NextRunAt = nil
	if !nextRun.IsZero() {
		s.schedState.NextRunAt = &nextRun
	}
	s.schedMu.Unlock()
	for s.execCtx.Err() == nil && s.sameSchedule(cfg) {
		var timer *time.Timer
		var timerCh <-chan time.Time
		if !at.IsZero() {
			wait := time.Until(at)
			if wait <= 0 {
				return true
			}
			timer = time.NewTimer(wait)
			timerCh = timer.C
		}
		select {
		case <-s.execCtx.Done():
		case <-s.schedWake:
		case <-timerCh:
		}
		if timer != nil {
			timer.Stop()
		}
	}
	return false
}

func (s *Service) sameSchedule(cfg PluginConfig) bool {
	current := s.Config()
	return current.AutoCheckinEnabled == cfg.AutoCheckinEnabled && current.AutoCheckinTime == cfg.AutoCheckinTime && slices.Equal(current.AutoCheckinAuths, cfg.AutoCheckinAuths)
}

const scheduledAuthPollInterval = 5 * time.Minute

type scheduledAccountOutcome int

const (
	scheduledSkipped scheduledAccountOutcome = iota
	scheduledUnavailable
	scheduledRan
)

func (s *Service) runScheduledWindow(window dailyWindow, cfg PluginConfig, handled map[string]scheduledIdentityState, nextAllowed *time.Time) (finished bool) {
	var slots []scheduledAccount
	var results []DailyActionResult
	var listErr error
	var gap time.Duration
	missed := 0
	known := make(map[[2]string]struct{})
	nextPoll := window.start
	defer func() {
		if s.execCtx.Err() == nil && (finished || len(results) > 0) {
			s.finishScheduledWindow(s.currentHostCall(), results, missed, listErr)
		}
	}()

	for s.execCtx.Err() == nil && s.sameSchedule(cfg) {
		now := time.Now()
		if !now.Before(window.end) {
			missed = len(slots)
			return s.sameSchedule(cfg)
		}
		if !now.Before(nextPoll) {
			var entries []hostAuthEntry
			entries, listErr = hostAuthList(s.currentHostCall())
			now = time.Now()
			nextPoll = now.Add(scheduledAuthPollInterval)
			if listErr == nil && now.Before(window.end) {
				entries = filterScheduledEntries(entries, cfg.AutoCheckinAuths)
				// A successful listing is not a freeze: scoped accounts that
				// appear later get slots without moving existing appointments.
				entries = slices.DeleteFunc(entries, func(entry hostAuthEntry) bool {
					_, scheduled := known[scheduledCredentialKey(entry)]
					return scheduled
				})
				start := maxTime(window.start, now)
				added := planScheduledAccounts(entries, start, window.end, cryptoJitterOffset)
				for _, slot := range added {
					known[scheduledCredentialKey(slot.entry)] = struct{}{}
				}
				if gap == 0 && len(added) > 0 {
					gap = max(time.Second, min(time.Minute, window.end.Sub(start)/time.Duration(len(added))/2))
				}
				slots = append(slots, added...)
				if len(added) > 0 {
					slices.SortStableFunc(slots, func(a, b scheduledAccount) int { return a.at.Compare(b.at) })
				}
			}
		}

		wake := earliestTime(nextPoll, window.end)
		var nextRun time.Time
		if len(slots) > 0 {
			at := maxTime(slots[0].at, *nextAllowed)
			if at.Before(window.end) {
				nextRun = at
				if !at.After(now) && now.Before(window.end) {
					slot := slots[0]
					slots = slots[1:]
					res, outcome := s.executeScheduledAccount(s.currentHostCall(), slot.entry, window, cfg, handled)
					if outcome == scheduledUnavailable {
						delete(known, scheduledCredentialKey(slot.entry))
					}
					if outcome == scheduledRan || res.Outcome != "" {
						results = append(results, res)
						// Even overdue slots must not fire immediately after one another.
						*nextAllowed = time.Now().Add(gap)
					}
					continue
				}
				wake = earliestTime(wake, at)
			}
		}
		if !s.waitScheduledUntil(wake, nextRun, cfg) {
			return false
		}
	}
	return false
}

func scheduledCredentialKey(entry hostAuthEntry) [2]string {
	return [2]string{entry.AuthIndex, entry.ID}
}

// filterScheduledEntries keeps only explicitly authorized account references.
// Accounts created later are never admitted merely because the schedule is on.
func filterScheduledEntries(entries []hostAuthEntry, allowed []string) []hostAuthEntry {
	if len(allowed) == 0 {
		return nil
	}
	scope := make(map[string]struct{}, len(allowed))
	for _, authIndex := range allowed {
		scope[authIndex] = struct{}{}
	}
	return slices.DeleteFunc(entries, func(entry hostAuthEntry) bool {
		_, ok := scope[entry.AuthIndex]
		return !ok
	})
}

func (s *Service) executeScheduledAccount(call func(string, []byte) ([]byte, error), entry hostAuthEntry, window dailyWindow, cfg PluginConfig, handled map[string]scheduledIdentityState) (DailyActionResult, scheduledAccountOutcome) {
	// Recheck eligibility using host state: an account can be disabled,
	// removed or replaced while its slot is pending.
	enabled, err := hostAuthStillEnabled(call, entry)
	if err != nil {
		return dailyActionLoadFailure(entry, err), scheduledRan
	}
	if !enabled {
		return DailyActionResult{}, scheduledUnavailable
	}
	if !s.sameSchedule(cfg) || s.execCtx.Err() != nil || time.Now().After(window.end) {
		return DailyActionResult{}, scheduledSkipped
	}
	rec, err := hostAuthGet(call, entry.AuthIndex)
	if err != nil {
		return dailyActionLoadFailure(entry, err), scheduledRan
	}
	state := handled[rec.Auth.ID]
	today := time.Now().In(beijingLocation).Format(time.DateOnly)
	if rec.Auth.Disabled || state.windowDay >= window.day || state.submissionDay == today || !s.sameSchedule(cfg) || s.execCtx.Err() != nil || time.Now().After(window.end) {
		return DailyActionResult{}, scheduledSkipped
	}

	s.schedMu.Lock()
	s.schedState.Running = true
	s.schedMu.Unlock()
	defer func() {
		s.schedMu.Lock()
		s.schedState.Running = false
		s.schedMu.Unlock()
	}()
	ctx, cancel := context.WithDeadline(s.execCtx, earliestTime(time.Now().Add(3*time.Minute), window.end))
	defer cancel()
	canSend := func() bool {
		return ctx.Err() == nil && s.sameSchedule(cfg) && time.Now().Before(window.end)
	}
	// A refresh or account lock can outlast the window or a config change.
	guardedCall := func(method string, raw []byte) ([]byte, error) {
		if method == "host.http.do" && !canSend() {
			return nil, context.Canceled
		}
		return call(method, raw)
	}
	unavailable := false
	submit := &scheduledSubmission{before: func() error {
		if !canSend() {
			return context.Canceled
		}
		enabled, err := hostAuthStillEnabled(call, entry)
		if err != nil {
			return err
		}
		if !enabled {
			unavailable = true
			return failure("account_unavailable", "scheduled credential is no longer enabled", 409)
		}
		if !canSend() {
			return context.Canceled
		}
		return nil
	}}
	rec, err = s.ensureFreshCredential(ctx, "", guardedCall, rec)
	if err != nil {
		return dailyActionLoadFailure(entry, err), scheduledRan
	}
	res, ran := s.runDailyActionRecord(context.WithValue(ctx, scheduledSubmissionKey{}, submit), "", guardedCall, rec, "all")
	confirmed := res.Outcome == "claimed" || res.Outcome == "done" || res.Outcome == "lit" || res.Outcome == "already_lit"
	if confirmed || submit.uncertain {
		state := scheduledIdentityState{windowDay: window.day}
		// Use submission date, not response date: a synchronous host call
		// can return after a deadline or after midnight.
		if !submit.startedAt.IsZero() {
			state.submissionDay = submit.startedAt.In(beijingLocation).Format(time.DateOnly)
		}
		handled[rec.Auth.ID] = state
	}
	if unavailable {
		return res, scheduledUnavailable
	}
	if !ran {
		return res, scheduledSkipped
	}
	return res, scheduledRan
}

func (s *Service) finishScheduledWindow(call func(string, []byte) ([]byte, error), results []DailyActionResult, missed int, err error) {
	finishedAt := time.Now().UTC()
	summary := summarizeDailyResults(results, nil)
	if err != nil && len(results) > 0 {
		summary += "；最后一次检查账号失败"
	} else if err != nil {
		summary = summarizeDailyResults(results, err)
	}
	if missed > 0 {
		if len(results) == 0 {
			summary = fmt.Sprintf("窗口已结束，未执行 %d 个账号", missed)
		} else {
			summary += fmt.Sprintf("，窗口结束未执行 %d", missed)
		}
	}
	s.schedMu.Lock()
	s.schedState.LastRunAt = &finishedAt
	s.schedState.LastRunSummary = summary
	s.schedMu.Unlock()

	emitHostLog(call, "", "info", "WorkBuddy daily scheduled check-in/bonus finished", map[string]any{
		"count":                len(results),
		"missed":               missed,
		"account_check_failed": err != nil,
	})
}

func earliestTime(a, b time.Time) time.Time {
	if b.Before(a) {
		return b
	}
	return a
}

func maxTime(first time.Time, others ...time.Time) time.Time {
	for _, other := range others {
		if other.After(first) {
			first = other
		}
	}
	return first
}

func summarizeDailyResults(results []DailyActionResult, err error) string {
	if err != nil {
		return "检查账号失败"
	}
	if len(results) == 0 {
		return "无可用账号"
	}
	var claimed, lit, done, failed int
	for _, r := range results {
		switch r.Outcome {
		case "claimed":
			claimed++
		case "lit":
			lit++
		case "done", "already_lit":
			done++
		case "failed":
			failed++
		}
	}
	return fmt.Sprintf("总计 %d 个账号：新签到 %d，新点亮 %d，已完成 %d，失败 %d", len(results), claimed, lit, done, failed)
}

// ComputeNextJitteredRun picks the next execution timestamp at anchorTime (HH:MM)
// with +/-3h random jitter, rolling over to tomorrow if today already ran or today's
// [anchor-3h, anchor+3h] window has elapsed.
func ComputeNextJitteredRun(now time.Time, anchorTime, lastRunDate string, jitterSeconds func(minSec, maxSec int64) int64) time.Time {
	hour, minute, err := parseClockHHMM(anchorTime)
	if err != nil {
		hour, minute = 9, 0
	}
	if jitterSeconds == nil {
		jitterSeconds = cryptoJitterOffset
	}

	loc := now.Location()
	todayStr := now.Format("2006-01-02")
	baseToday := time.Date(now.Year(), now.Month(), now.Day(), hour, minute, 0, 0, loc)
	windowEndToday := baseToday.Add(AutoCheckinJitter * time.Second)

	if lastRunDate != todayStr && windowEndToday.After(now) {
		minOffset := int64(-AutoCheckinJitter)
		earliestFromNow := int64(now.Add(time.Minute).Sub(baseToday).Seconds())
		if earliestFromNow > minOffset {
			minOffset = earliestFromNow
		}
		if minOffset <= AutoCheckinJitter {
			offset := jitterSeconds(minOffset, AutoCheckinJitter)
			candidate := baseToday.Add(time.Duration(offset) * time.Second)
			if candidate.After(now) {
				return candidate
			}
			return now.Add(time.Minute)
		}
	}

	tomorrow := baseToday.AddDate(0, 0, 1)
	offset := jitterSeconds(-AutoCheckinJitter, AutoCheckinJitter)
	return tomorrow.Add(time.Duration(offset) * time.Second)
}

func cryptoJitterOffset(minSec, maxSec int64) int64 {
	if maxSec <= minSec {
		return minSec
	}
	span := maxSec - minSec + 1
	n, err := rand.Int(rand.Reader, big.NewInt(span))
	if err != nil {
		return (minSec + maxSec) / 2
	}
	return minSec + n.Int64()
}
