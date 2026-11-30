package workbuddy_test

import (
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"cpa-workbuddy/internal/workbuddy"
)

func TestAutomaticDailyActionsAccountAddedAfterSnapshot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		schedulerTestMidnight()
		s := newSchedulerService(t)
		defer s.Close()
		h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy", ""), parsedIdentity(t, "workbuddy", "team")})
		files := h.files
		h.files = files[:1]
		var probes, submissions int
		h.handler = func(_, url string, _ []byte) (int, []byte) {
			return schedulerCheckinResponse(url, &probes, &submissions, false)
		}
		s.EnsureScheduler(h.call)
		time.Sleep(6*time.Hour + time.Minute)
		synctest.Wait()
		h.mu.Lock()
		h.files = files
		h.mu.Unlock()
		time.Sleep(6 * time.Hour)
		synctest.Wait()
		if submissions != 2 {
			t.Errorf("initially one account, another enabled at 06:01: got %d submissions, want 2", submissions)
		}
	})
}

func TestAutomaticDailyActionsDisabledDuringStatusRequest(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		schedulerTestMidnight()
		s := newSchedulerService(t)
		defer s.Close()
		h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy", "")})
		var probes, submissions int
		h.handler = func(_, url string, _ []byte) (int, []byte) {
			if strings.HasSuffix(url, "/checkin-activity-status") {
				h.mu.Lock()
				h.files[0]["disabled"] = true
				h.mu.Unlock()
			}
			return schedulerCheckinResponse(url, &probes, &submissions, false)
		}
		s.EnsureScheduler(h.call)
		time.Sleep(12*time.Hour + time.Second)
		synctest.Wait()
		if probes != 1 || submissions != 0 {
			t.Errorf("disabled after status probe started: got %d probes/%d submissions, want 1/0", probes, submissions)
		}
	})
}

func TestAutomaticDailyActionsRequeueAfterTemporaryDisable(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		schedulerTestMidnight()
		s := newSchedulerService(t)
		defer s.Close()
		h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy", ""), parsedIdentity(t, "workbuddy", "team")})
		var probes, submissions int
		h.handler = func(_, url string, _ []byte) (int, []byte) {
			if strings.HasSuffix(url, "/checkin-activity-status") && probes == 0 {
				h.mu.Lock()
				for _, entry := range h.files {
					entry["disabled"] = true
				}
				h.mu.Unlock()
			}
			return schedulerCheckinResponse(url, &probes, &submissions, false)
		}
		s.EnsureScheduler(h.call)
		time.Sleep(9 * time.Hour) // The first of two initial slots has already passed.
		synctest.Wait()
		if probes != 1 || submissions != 0 {
			t.Fatalf("before re-enable: got %d probes/%d submissions, want 1/0", probes, submissions)
		}
		h.mu.Lock()
		for _, entry := range h.files {
			entry["disabled"] = false
		}
		h.mu.Unlock()
		time.Sleep(3*time.Hour + time.Second)
		synctest.Wait()
		if probes != 3 || submissions != 2 {
			t.Errorf("after re-enable: got %d probes/%d submissions, want 3/2 (pre-send disable must requeue, not count as uncertain)", probes, submissions)
		}
	})
}

func TestAutomaticDailyActionsSlowSuccessWithStaleStatusAndAliases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		schedulerTestMidnight()
		s := newSchedulerService(t)
		defer s.Close()
		auth := parsedIdentity(t, "workbuddy", "")
		h := newFakeHostHarness(t, []workbuddy.AuthData{auth, auth})
		var probes, submissions int
		h.handler = func(_, url string, _ []byte) (int, []byte) {
			status, body := schedulerCheckinResponse(url, &probes, &submissions, false)
			if strings.HasSuffix(url, "/daily-checkin") && submissions == 1 {
				time.Sleep(3*time.Minute + time.Second)
			}
			return status, body
		}
		s.EnsureScheduler(h.call)
		time.Sleep(12*time.Hour + time.Second)
		synctest.Wait()
		if probes != 1 || submissions != 1 {
			t.Errorf("late success + stale status before alias: got %d probes/%d submissions, want 1/1", probes, submissions)
		}
		if got := s.SchedulerSnapshot().LastRunSummary; !strings.Contains(got, "新签到 1") {
			t.Errorf("late confirmed success missing from summary: %q", got)
		}
	})
}

func TestAutomaticDailyActionsAmbiguousSubmissionSurvivesMidnightReplan(t *testing.T) {
	oldLocal := time.Local
	time.Local = time.FixedZone("UTC+8", 8*3600)
	t.Cleanup(func() { time.Local = oldLocal })
	synctest.Test(t, func(t *testing.T) {
		midnight := schedulerTestMidnight()
		s := newSchedulerService(t)
		defer s.Close()
		if err := s.Reconfigure([]byte(schedulerTestScope + "auto_checkin_time: '23:00'\n")); err != nil {
			t.Fatal(err)
		}
		h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy", "")})
		first := make(chan struct{}, 1)
		var probes, submissions int
		h.handler = func(_, url string, _ []byte) (int, []byte) {
			if strings.HasSuffix(url, "/daily-checkin") {
				submissions++
				if submissions == 1 {
					first <- struct{}{}
				}
				return 503, []byte(`{"error":"response lost after request"}`)
			}
			return schedulerCheckinResponse(url, &probes, &submissions, false)
		}
		s.EnsureScheduler(h.call)
		select {
		case <-first: // The active window belongs to yesterday's 23:00 anchor.
		case <-time.After(2*time.Hour + time.Second):
			t.Fatal("no submission in the previous anchor's active window")
		}
		synctest.Wait()
		if err := s.Reconfigure([]byte(schedulerTestScope + "auto_checkin_time: '00:30'\n")); err != nil {
			t.Fatal(err)
		}
		time.Sleep(time.Until(midnight.Add(3*time.Hour + 31*time.Minute)))
		synctest.Wait()
		if probes != 1 || submissions != 1 {
			t.Errorf("same business day with new anchor: got %d probes/%d submissions, want 1/1", probes, submissions)
		}
	})
}

func TestAutomaticDailyActionsAmbiguousSubmissionDoesNotRetryOrUseAlias(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		schedulerTestMidnight()
		s := newSchedulerService(t)
		defer s.Close()
		auth := parsedIdentity(t, "workbuddy", "")
		h := newFakeHostHarness(t, []workbuddy.AuthData{auth, auth})
		var probes, submissions int
		h.handler = func(_, url string, _ []byte) (int, []byte) {
			if strings.HasSuffix(url, "/daily-checkin") {
				submissions++
				return 503, []byte(`{"error":"response lost after request"}`)
			}
			return schedulerCheckinResponse(url, &probes, &submissions, false)
		}
		s.EnsureScheduler(h.call)
		time.Sleep(12*time.Hour + time.Second)
		synctest.Wait()
		if probes != 1 || submissions != 1 {
			t.Errorf("ambiguous submit: got %d probes/%d submissions, want 1/1", probes, submissions)
		}
		if got := s.SchedulerSnapshot().LastRunSummary; !strings.Contains(got, "失败 1") {
			t.Errorf("ambiguous result must not be shown as successful: %q", got)
		}
	})
}
