package workbuddy

import (
	"context"
	"crypto/rand"
	"fmt"
	"math/big"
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
	st.Enabled = cfg.AutoCheckinEnabled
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

func (s *Service) runSchedulerLoop() {
	var completedDay string
	var nextAllowed time.Time
	// Keep completed identities if the current window is replanned.
	completed := make(map[string]string)
	for s.execCtx.Err() == nil {
		cfg := s.Config()
		if !cfg.AutoCheckinEnabled {
			s.waitScheduledUntil(time.Time{}, cfg)
			continue
		}
		window := nextDailyWindow(time.Now(), cfg.AutoCheckinTime, completedDay)
		if !s.waitScheduledUntil(window.start, cfg) {
			continue
		}
		if s.runScheduledWindow(window, cfg, completed, &nextAllowed) {
			completedDay = window.day
			for id, day := range completed {
				if day <= completedDay {
					delete(completed, id)
				}
			}
		}
	}
}

// waitScheduledUntil leaves an unchanged plan intact across unrelated wakes
// (the host can rebind its callback on any runtime invocation).
func (s *Service) waitScheduledUntil(at time.Time, cfg PluginConfig) bool {
	s.schedMu.Lock()
	s.schedState.NextRunAt = nil
	if !at.IsZero() {
		s.schedState.NextRunAt = &at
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
	return current.AutoCheckinEnabled == cfg.AutoCheckinEnabled && current.AutoCheckinTime == cfg.AutoCheckinTime
}

func (s *Service) runScheduledWindow(window dailyWindow, cfg PluginConfig, completed map[string]string, nextAllowed *time.Time) (finished bool) {
	var slots []scheduledAccount
	var err error
	var start time.Time
	for time.Now().Before(window.end) {
		var entries []hostAuthEntry
		entries, err = hostAuthList(s.currentHostCall())
		start = maxTime(window.start, time.Now())
		if err == nil {
			slots = planScheduledAccounts(entries, start, window.end, cryptoJitterOffset)
			if len(slots) > 0 {
				break
			}
		}
		// Accounts can appear after the host starts the plugin. Do not
		// consume the entire day on an empty or transiently failed listing.
		if !s.waitScheduledUntil(earliestTime(time.Now().Add(5*time.Minute), window.end), cfg) {
			return false
		}
	}

	results := make([]DailyActionResult, 0, len(slots))
	missed := 0
	defer func() {
		if s.execCtx.Err() == nil && (finished || len(results) > 0) {
			s.finishScheduledWindow(s.currentHostCall(), results, missed, err)
		}
	}()
	for i, slot := range slots {
		at := maxTime(slot.at, *nextAllowed)
		if at.After(window.end) {
			missed = len(slots) - i
			break
		}
		if !s.waitScheduledUntil(at, cfg) {
			return false
		}
		if time.Now().After(window.end) {
			missed = len(slots) - i
			break
		}
		if res, ran := s.executeScheduledAccount(s.currentHostCall(), slot.entry, window, cfg, completed); ran {
			results = append(results, res)
			// If a slow request consumed another slot, don't start the next
			// account immediately. Shorten the gap only for dense windows.
			gap := max(time.Second, min(time.Minute, window.end.Sub(start)/time.Duration(len(slots))/2))
			*nextAllowed = time.Now().Add(gap)
		}
	}
	return s.sameSchedule(cfg)
}

func (s *Service) executeScheduledAccount(call func(string, []byte) ([]byte, error), entry hostAuthEntry, window dailyWindow, cfg PluginConfig, completed map[string]string) (DailyActionResult, bool) {
	// Recheck eligibility using host state: an account can be disabled,
	// removed or replaced while its slot is pending.
	enabled, err := hostAuthStillEnabled(call, entry)
	if err != nil {
		return dailyActionLoadFailure(entry, err), true
	}
	if !enabled || !s.sameSchedule(cfg) || s.execCtx.Err() != nil || time.Now().After(window.end) {
		return DailyActionResult{}, false
	}
	rec, err := hostAuthGet(call, entry.AuthIndex)
	if err != nil {
		return dailyActionLoadFailure(entry, err), true
	}
	if rec.Auth.Disabled || completed[rec.Auth.ID] >= window.day || !s.sameSchedule(cfg) || s.execCtx.Err() != nil || time.Now().After(window.end) {
		return DailyActionResult{}, false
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
	// A refresh or account lock can outlast the window or a config change.
	// Check at the outbound boundary, including operations after a probe.
	guardedCall := func(method string, raw []byte) ([]byte, error) {
		if method == "host.http.do" && (ctx.Err() != nil || !s.sameSchedule(cfg) || time.Now().After(window.end)) {
			return nil, context.Canceled
		}
		return call(method, raw)
	}
	rec, err = s.ensureFreshCredential(ctx, "", guardedCall, rec)
	if err != nil {
		return dailyActionLoadFailure(entry, err), true
	}
	res, ran := s.runDailyActionRecord(ctx, "", guardedCall, rec, "all")
	switch res.Outcome {
	case "claimed", "done", "lit", "already_lit":
		completed[rec.Auth.ID] = window.day
	}
	return res, ran
}

func (s *Service) finishScheduledWindow(call func(string, []byte) ([]byte, error), results []DailyActionResult, missed int, err error) {
	finishedAt := time.Now().UTC()
	summary := summarizeDailyResults(results, err)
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
		"summary": summary,
		"count":   len(results),
		"missed":  missed,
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
		return "执行失败: " + err.Error()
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
