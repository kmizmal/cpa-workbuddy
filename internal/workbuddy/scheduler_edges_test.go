package workbuddy_test

import (
	"cpa-workbuddy/internal/workbuddy"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestAutomaticDailyActionsWaitForAccountsDuringWindow(t *testing.T) {
	for _, failFirstList := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			schedulerTestMidnight()
			s := newSchedulerService(t)
			defer s.Close()
			h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy", "")})
			files := h.files
			h.files = nil
			h.callOverride = func(method string) ([]byte, error, bool) {
				h.mu.Lock()
				defer h.mu.Unlock()
				if failFirstList && method == "host.auth.list" && len(h.files) == 0 {
					return []byte(`{"ok":false,"error":{"message":"auth still loading"}}`), nil, true
				}
				return nil, nil, false
			}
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
			if submissions != 1 {
				t.Errorf("initial list error=%v: got %d check-ins after accounts loaded; want 1", failFirstList, submissions)
			}
		})
	}
}

func TestAutomaticDailyActionsDoNotStartCheckinAfterWindowCloses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		schedulerTestMidnight()
		time.Sleep(11*time.Hour + 59*time.Minute)
		s := newSchedulerService(t)
		defer s.Close()
		h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy", "")})
		stored := h.authMap["workbuddy-a"]["json"].(map[string]any)
		stored["expires_at"] = time.Now().Add(-time.Minute).Format(time.RFC3339)
		stored["refresh_token"] = "fixture-refresh"
		var refreshes, probes, submissions int
		h.handler = func(_, url string, _ []byte) (int, []byte) {
			switch {
			case strings.HasSuffix(url, "/v2/plugin/auth/token/refresh"):
				refreshes++
				time.Sleep(2 * time.Minute)
				return 200, []byte(`{"code":0,"data":{"accessToken":"renewed-access","refreshToken":"renewed-refresh","expiresIn":7200,"domain":"copilot.tencent.com","tokenType":"Bearer"}}`)
			case strings.HasSuffix(url, "/v3/config"):
				return 200, []byte(`{"code":0,"data":{"agents":[{"name":"cli","models":[]}],"models":[]}}`)
			default:
				return schedulerCheckinResponse(url, &probes, &submissions, false)
			}
		}
		s.EnsureScheduler(h.call)
		time.Sleep(4 * time.Minute)
		synctest.Wait()
		if refreshes != 1 || probes != 0 || submissions != 0 {
			t.Errorf("slow refresh: got %d refreshes, %d probes, %d submissions; want 1, 0, 0", refreshes, probes, submissions)
		}
	})
}

func TestAutomaticDailyActionsUseAnotherCredentialAfterFailedProbe(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		schedulerTestMidnight()
		s := newSchedulerService(t)
		defer s.Close()
		auth := parsedIdentity(t, "workbuddy", "")
		h := newFakeHostHarness(t, []workbuddy.AuthData{auth, auth})
		var probes, submissions int
		h.handler = func(_, url string, _ []byte) (int, []byte) {
			return schedulerCheckinResponse(url, &probes, &submissions, true)
		}
		s.EnsureScheduler(h.call)
		time.Sleep(12*time.Hour + time.Second)
		synctest.Wait()
		if probes != 2 || submissions != 1 {
			t.Errorf("failed probe then alias: got %d probes and %d submissions; want 2, 1", probes, submissions)
		}
	})
}

func schedulerCheckinResponse(url string, probes, submissions *int, failFirstProbe bool) (int, []byte) {
	switch {
	case strings.HasSuffix(url, "/checkin-activity-status"):
		(*probes)++
		if *probes == 1 && failFirstProbe {
			return 503, []byte(`{"error":"unavailable"}`)
		}
		return 200, []byte(`{"code":0,"data":{"active":true}}`)
	case strings.HasSuffix(url, "/daily-checkin"):
		(*submissions)++
		return 200, []byte(`{"code":0,"data":{"credit":100}}`)
	default:
		return 404, []byte(`{}`)
	}
}
