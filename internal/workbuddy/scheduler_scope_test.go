package workbuddy_test

import (
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"cpa-workbuddy/internal/workbuddy"
)

func TestAutomaticDailyActionsPauseWithoutExplicitScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := workbuddy.New()
		defer s.Close()
		if err := s.Reconfigure([]byte("auto_checkin_enabled: true\n")); err != nil {
			t.Fatal(err)
		}
		if st := s.SchedulerSnapshot(); st.Enabled || !st.ScopeRequired || st.PausedReason != "auto_checkin_scope_required" {
			t.Fatalf("scheduler status = %+v; want paused for missing scope", st)
		}
		h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy", "")})
		var probes atomic.Int64
		h.handler = func(_, reqURL string, _ []byte) (int, []byte) {
			if strings.HasSuffix(reqURL, "/checkin-activity-status") {
				probes.Add(1)
			}
			return 200, []byte(`{"code":0,"data":{"active":true,"today_checked_in":false}}`)
		}
		s.EnsureScheduler(h.call)
		time.Sleep(12*time.Hour + time.Second)
		synctest.Wait()
		if got := probes.Load(); got != 0 {
			t.Fatalf("got %d probes without explicit scope; want 0", got)
		}
	})
}

func TestAutomaticDailyActionsIgnoreAccountsOutsideScope(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		schedulerTestMidnight()
		s := workbuddy.New()
		defer s.Close()
		if err := s.Reconfigure([]byte("auto_checkin_enabled: true\nauto_checkin_auths:\n  - workbuddy-a\n")); err != nil {
			t.Fatal(err)
		}
		h := newFakeHostHarness(t, []workbuddy.AuthData{
			parsedIdentity(t, "workbuddy", ""),
			parsedIdentity(t, "workbuddy", "team"),
		})
		var probes, submissions atomic.Int64
		h.handler = func(_, reqURL string, _ []byte) (int, []byte) {
			switch {
			case strings.HasSuffix(reqURL, "/checkin-activity-status"):
				probes.Add(1)
				return 200, []byte(`{"code":0,"data":{"active":true,"today_checked_in":false}}`)
			case strings.HasSuffix(reqURL, "/daily-checkin"):
				submissions.Add(1)
				return 200, []byte(`{"code":0,"data":{"credit":100}}`)
			default:
				return 404, []byte(`{}`)
			}
		}
		s.EnsureScheduler(h.call)
		time.Sleep(12*time.Hour + time.Second)
		synctest.Wait()
		if p, c := probes.Load(), submissions.Load(); p != 1 || c != 1 {
			t.Fatalf("got %d probes and %d submissions; want only the scoped account (1, 1)", p, c)
		}
	})
}
