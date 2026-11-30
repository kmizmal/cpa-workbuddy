package workbuddy_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"cpa-workbuddy/internal/workbuddy"
)

const emptyDailyWriteLedger = `{"version":1,"records":{}}`

func writeDailyLedgerFixture(t *testing.T, path, body string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func configureDailyLedgerFixture(t *testing.T, initialize bool) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(workbuddy.ConfigPathEnv, filepath.Join(dir, "config.json"))
	writeEmptyRiskState(t, dir)
	path := filepath.Join(dir, "write-ledger.json")
	if initialize {
		writeDailyLedgerFixture(t, path, emptyDailyWriteLedger)
	}
	return path
}

func TestDailyWriteReservesActualSubmissionDayAfterProbe(t *testing.T) {
	for _, site := range []string{"workbuddy", "workbuddy-ai"} {
		t.Run(site, func(t *testing.T) {
			path := configureDailyLedgerFixture(t, true)
			synctest.Test(t, func(t *testing.T) {
				start := time.Date(2000, 1, 1, 15, 59, 59, 0, time.UTC)
				time.Sleep(time.Until(start))
				s := workbuddy.New()
				defer s.Close()
				auth := parsedIdentity(t, site, "")
				h := newFakeHostHarness(t, []workbuddy.AuthData{auth})
				var writes int
				operation, want := "checkin", "claimed"
				run := s.RunAccountCheckin
				if site == "workbuddy-ai" {
					operation, want = "daily_bonus", "lit"
					run = s.RunAccountDailyBonus
				}
				h.handler = func(_, url string, _ []byte) (int, []byte) {
					switch {
					case strings.HasSuffix(url, "/checkin-activity-status"), strings.HasSuffix(url, "/activity/growth/heatmap"):
						if time.Now().Equal(start) {
							data, err := os.ReadFile(path)
							if err != nil || string(data) != emptyDailyWriteLedger {
								t.Errorf("probe started with preoccupied ledger: %s, %v", data, err)
							}
							time.Sleep(2 * time.Second)
						}
						if site == "workbuddy-ai" {
							return 200, []byte(`{"code":0,"data":{"cells":[{"date":"2000-01-02","score":0}]}}`)
						}
						return 200, []byte(`{"code":0,"data":{"active":true}}`)
					case strings.HasSuffix(url, "/daily-checkin"), strings.HasSuffix(url, "/v2/report"):
						writes++
						data, err := os.ReadFile(path)
						var ledger struct {
							Records map[string]struct{ Status string }
						}
						if err != nil || json.Unmarshal(data, &ledger) != nil || len(ledger.Records) != 1 || ledger.Records[auth.ID+"|"+operation+"|2000-01-02"].Status != "in_flight" {
							t.Errorf("at host submission, wanted new-day durable in_flight reservation; got %s (%v)", data, err)
						}
						if site == "workbuddy-ai" {
							return 200, []byte(`{"code":0,"data":{}}`)
						}
						return 200, []byte(`{"code":0,"data":{"credit":100}}`)
					default:
						return 404, []byte(`{}`)
					}
				}
				res, err := run(context.Background(), "cb", h.call, site+"-a")
				if err != nil || res.Outcome != want {
					t.Fatalf("first write: %+v, %v; want %s", res, err, want)
				}
				res, err = run(context.Background(), "cb", h.call, site+"-a")
				if err != nil || writes != 1 || res.Outcome != map[string]string{"workbuddy": "done", "workbuddy-ai": "already_lit"}[site] {
					t.Fatalf("repeat in actual submission day: %+v, %v, writes=%d", res, err, writes)
				}
			})
		})
	}
}

func TestDailyWriteRechecksSameAccountAfterProbe(t *testing.T) {
	path := configureDailyLedgerFixture(t, true)
	s := workbuddy.New()
	defer s.Close()
	auth := parsedIdentity(t, "workbuddy", "")
	replacement := parsedIdentity(t, "workbuddy-ai", "")
	h := newFakeHostHarness(t, []workbuddy.AuthData{auth})
	var writes int
	h.handler = func(_, url string, _ []byte) (int, []byte) {
		switch {
		case strings.HasSuffix(url, "/checkin-activity-status"):
			h.mu.Lock()
			h.authMap["workbuddy-a"]["json"] = json.RawMessage(replacement.StorageJSON)
			h.mu.Unlock()
			return 200, []byte(`{"code":0,"data":{"active":true}}`)
		case strings.HasSuffix(url, "/daily-checkin"):
			writes++
			return 200, []byte(`{"code":0,"data":{"credit":100}}`)
		default:
			return 404, []byte(`{}`)
		}
	}
	res, err := s.RunAccountCheckin(context.Background(), "cb", h.call, "workbuddy-a")
	body, readErr := os.ReadFile(path)
	if err != nil || res.Outcome != "failed" || writes != 0 || readErr != nil || string(body) != emptyDailyWriteLedger {
		t.Fatalf("replaced account reached mutation boundary: %+v, err=%v, writes=%d, ledger=%s, readErr=%v", res, err, writes, body, readErr)
	}
}

func TestDailyWriteUnconfirmedReplyStopsWithUncertainLedger(t *testing.T) {
	for _, test := range []struct {
		name, site, reply string
		status            int
	}{
		{"cn empty", "workbuddy", "", 200},
		{"cn unknown", "workbuddy", `{"code":0,"data":{"message":"private-upstream-text"}}`, 200},
		{"cn no success code", "workbuddy", `{"data":{"credit":100}}`, 200},
		{"cn conflicting code", "workbuddy", `{"code":1003,"code":0,"data":{"credit":100}}`, 200},
		{"cn unknown shape", "workbuddy", `{"code":0,"data":{"credit":100,"applied":false}}`, 200},
		{"cn unexpected HTTP status", "workbuddy", `{"code":1001}`, 403},
		{"cn unexpected rejection status", "workbuddy", `{"code":1002}`, 400},
		{"cn unexpected code type", "workbuddy", `{"code":"1003"}`, 200},
		{"global empty", "workbuddy-ai", "", 200},
		{"global unknown", "workbuddy-ai", `{"code":0,"data":{"message":"private-upstream-text"}}`, 200},
		{"global conflicting status", "workbuddy-ai", `{"code":0,"data":{},"success":false}`, 200},
		{"global no success code", "workbuddy-ai", `{"data":{}}`, 200},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := configureDailyLedgerFixture(t, true)
			auth := parsedIdentity(t, test.site, "")
			h := newFakeHostHarness(t, []workbuddy.AuthData{auth})
			writes := 0
			h.handler = func(_, url string, _ []byte) (int, []byte) {
				switch {
				case strings.HasSuffix(url, "/checkin-activity-status"):
					return 200, []byte(`{"code":0,"data":{"active":true}}`)
				case strings.HasSuffix(url, "/activity/growth/heatmap"):
					return schedulerHeatmap(t)
				case strings.HasSuffix(url, "/daily-checkin"), strings.HasSuffix(url, "/v2/report"):
					writes++
					return test.status, []byte(test.reply)
				default:
					return 404, []byte(`{}`)
				}
			}
			for range 2 {
				s := workbuddy.New()
				run := s.RunAccountCheckin
				if test.site == "workbuddy-ai" {
					run = s.RunAccountDailyBonus
				}
				res, err := run(context.Background(), "cb", h.call, test.site+"-a")
				s.Close()
				if err != nil || res.Outcome != "failed" || !strings.Contains(res.Message, "核对") || res.Credit != 0 || strings.Contains(res.Message, "private-upstream-text") || writes != 1 {
					t.Errorf("unknown response escaped uncertainty: %+v, %v, writes=%d", res, err, writes)
				}
			}
			if data, err := os.ReadFile(path); err != nil || !strings.Contains(string(data), `"status":"uncertain"`) {
				t.Errorf("wanted uncertainty persisted: %s, %v", data, err)
			}
		})
	}
}

func TestDailyWriteLedgerMissingOrChangedFailsClosed(t *testing.T) {
	for _, mode := range []string{"missing on startup", "corrupt on startup", "deleted while running", "corrupted while running", "replaced by valid empty document while running", "missing after restart"} {
		t.Run(mode, func(t *testing.T) {
			path := configureDailyLedgerFixture(t, !strings.HasSuffix(mode, "startup"))
			if mode == "corrupt on startup" {
				writeDailyLedgerFixture(t, path, `{"version":1,"records":null}`)
			}
			s := workbuddy.New()
			h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy", ""), parsedIdentity(t, "workbuddy", "team")})
			writes := 0
			h.handler = func(_, url string, _ []byte) (int, []byte) {
				switch {
				case strings.HasSuffix(url, "/checkin-activity-status"):
					return 200, []byte(`{"code":0,"data":{"active":true}}`)
				case strings.HasSuffix(url, "/daily-checkin"):
					writes++
					return 200, []byte(`{"code":0,"data":{"credit":100}}`)
				default:
					return 404, []byte(`{}`)
				}
			}
			if !strings.HasSuffix(mode, "startup") {
				res, err := s.RunAccountCheckin(context.Background(), "initial", h.call, "workbuddy-a")
				if err != nil || res.Outcome != "claimed" || writes != 1 {
					t.Fatalf("initial confirmed write: %+v, %v, writes=%d", res, err, writes)
				}
				switch mode {
				case "corrupted while running":
					writeDailyLedgerFixture(t, path, `{"version":1,"records":[]}`)
				default:
					if err := os.Remove(path); err != nil {
						t.Fatal(err)
					}
					if mode == "replaced by valid empty document while running" {
						writeDailyLedgerFixture(t, path, emptyDailyWriteLedger)
					}
				}
				if mode == "missing after restart" {
					s.Close()
					s = workbuddy.New()
				}
			}
			defer s.Close()
			before := writes
			res, err := s.RunAccountCheckin(context.Background(), "next", h.call, "workbuddy-b")
			if err != nil || res.Outcome != "failed" || !strings.Contains(res.Message, "账本") || writes != before {
				t.Errorf("damaged or missing ledger did not block external writes: %+v, %v, writes=%d (was %d)", res, err, writes, before)
			}
		})
	}
}

func TestBillingDoesNotExposeUpstreamMessages(t *testing.T) {
	const marker = "private-upstream-text"
	for _, test := range []struct {
		name string
		code int
		want string
	}{
		{"claim", 0, "claimed"},
		{"ineligible", 1002, "ineligible"},
		{"inactive", 1003, "inactive"},
		{"other business error", 31415, "failed"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := workbuddy.New()
			defer s.Close()
			h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy", "")})
			h.handler = func(_, url string, _ []byte) (int, []byte) {
				switch {
				case strings.HasSuffix(url, "/checkin-activity-status"):
					return 200, []byte(`{"code":0,"data":{"active":true}}`)
				case strings.HasSuffix(url, "/daily-checkin"):
					return 200, fmt.Appendf(nil, `{"code":%d,"message":%q,"data":{"credit":100,"message":%q}}`, test.code, marker, marker)
				case strings.HasSuffix(url, "/get-user-resource-summary"):
					return 200, []byte(`{"code":31415,"msg":"private-upstream-text"}`)
				default:
					return 404, []byte(`{}`)
				}
			}
			res, err := s.RunAccountCheckin(context.Background(), "cb", h.call, "workbuddy-a")
			if err != nil || res.Outcome != test.want || res.Message == "" || strings.Contains(res.Message, marker) {
				t.Errorf("unsafe daily result: %+v, %v", res, err)
			}
			_, err = s.FetchAccountQuota(context.Background(), "cb", h.call, "workbuddy-a", nil)
			if err == nil || strings.Contains(err.Error(), marker) {
				t.Errorf("unsafe quota error: %v", err)
			}
		})
	}
}

func TestBillingBare401DoesNotRefreshOrSend(t *testing.T) {
	s := workbuddy.New()
	defer s.Close()
	h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy", "")})
	h.authMap["workbuddy-a"]["json"].(map[string]any)["refresh_token"] = "fixture-refresh-token"
	var probes, refreshes, writes int
	h.handler = func(_, url string, _ []byte) (int, []byte) {
		switch {
		case strings.HasSuffix(url, "/checkin-activity-status"):
			probes++
			return http.StatusUnauthorized, []byte(`{"message":"private-upstream-text"}`)
		case strings.HasSuffix(url, "/v2/plugin/auth/token/refresh"):
			refreshes++
		case strings.HasSuffix(url, "/daily-checkin"):
			writes++
		}
		return 404, []byte(`{}`)
	}
	res, err := s.RunAccountCheckin(context.Background(), "cb", h.call, "workbuddy-a")
	if err != nil || res.Outcome != "failed" || probes != 1 || refreshes != 0 || writes != 0 || len(h.saved) != 0 {
		t.Fatalf("bare 401: %+v, %v; probes=%d refreshes=%d writes=%d saves=%d", res, err, probes, refreshes, writes, len(h.saved))
	}
}

func TestGlobalDailyWriteRequiresMatchingHeatmapDate(t *testing.T) {
	for _, test := range []struct{ name, cells string }{
		{"unrelated dates", `{"date":"1970-01-01","score":0},{"date":"private-upstream-text","score":1}`},
		{"missing score", `{"date":"TODAY"}`},
		{"duplicate today", `{"date":"TODAY","score":0},{"date":"TODAY","score":1}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			s := workbuddy.New()
			defer s.Close()
			h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy-ai", "")})
			writes := 0
			h.handler = func(_, url string, _ []byte) (int, []byte) {
				if strings.HasSuffix(url, "/activity/growth/heatmap") {
					today := time.Now().In(time.FixedZone("UTC+8", 8*3600)).Format(time.DateOnly)
					return 200, []byte(`{"code":0,"data":{"cells":[` + strings.ReplaceAll(test.cells, "TODAY", today) + `]}}`)
				}
				writes++
				return 200, []byte(`{"code":0,"data":{}}`)
			}
			res, err := s.RunAccountDailyBonus(context.Background(), "cb", h.call, "workbuddy-ai-a")
			if err != nil || res.Outcome != "failed" || res.TodayDate != "" || writes != 0 {
				t.Fatalf("unknown heatmap status authorized a write or false terminal state: %+v, %v, writes=%d", res, err, writes)
			}
		})
	}
}
