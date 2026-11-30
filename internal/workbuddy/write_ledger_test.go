package workbuddy_test

import (
	"context"
	"encoding/json"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"cpa-workbuddy/internal/workbuddy"
)

func TestDailyWritesAreExplicitAndLedgered(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(workbuddy.ConfigPathEnv, filepath.Join(dir, "config.json"))
	writeEmptyRiskState(t, dir)
	s := workbuddy.New()
	defer s.Close()

	cnAuth := parsedIdentity(t, "workbuddy", "")
	h := newFakeHostHarness(t, []workbuddy.AuthData{cnAuth})
	checkins := 0
	failNext := false
	h.handler = func(method, reqURL string, body []byte) (int, []byte) {
		switch {
		case strings.HasSuffix(reqURL, "/v2/billing/meter/checkin-activity-status"):
			return 200, []byte(`{"code":0,"data":{"active":true,"today_checked_in":false,"daily_credit":100}}`)
		case strings.HasSuffix(reqURL, "/v2/billing/meter/daily-checkin"):
			checkins++
			if failNext {
				failNext = false
				return 500, []byte(`{"code":10000,"message":"temporary"}`)
			}
			return 200, []byte(`{"code":0,"data":{"credit":100,"message":"签到成功"}}`)
		case strings.HasSuffix(reqURL, "/billing/meter/get-user-resource-summary"):
			return 200, []byte(`{"code":0,"data":{}}`)
		case strings.HasSuffix(reqURL, "/billing/meter/get-user-resource-paid-packages"):
			return 200, []byte(`{"code":0,"data":{"Accounts":[],"TotalCount":0}}`)
		case strings.HasSuffix(reqURL, "/billing/meter/get-user-resource-free-packages"):
			return 200, []byte(`{"code":0,"data":{"Accounts":[],"TotalCount":0}}`)
		default:
			return 404, []byte(`{}`)
		}
	}

	first, err := s.RunAccountCheckin(context.Background(), "cb-1", h.call, "workbuddy-a")
	if err != nil {
		t.Fatal(err)
	}
	if first.Outcome != "claimed" || checkins != 1 {
		t.Fatalf("unexpected first result: %+v calls=%d", first, checkins)
	}
	second, err := s.RunAccountCheckin(context.Background(), "cb-2", h.call, "workbuddy-a")
	if err != nil {
		t.Fatal(err)
	}
	if second.Outcome != "done" || checkins != 1 {
		t.Fatalf("expected confirmed ledger to suppress repeat write: %+v calls=%d", second, checkins)
	}

	// A new service instance must see the persisted confirmed record.
	s.Close()
	s2 := workbuddy.New()
	defer s2.Close()
	third, err := s2.RunAccountCheckin(context.Background(), "cb-3", h.call, "workbuddy-a")
	if err != nil {
		t.Fatal(err)
	}
	if third.Outcome != "done" || checkins != 1 {
		t.Fatalf("restart lost ledger: %+v calls=%d", third, checkins)
	}

	_ = failNext
}

func TestUncertainDailyWriteIsNotRetried(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(workbuddy.ConfigPathEnv, filepath.Join(dir, "config.json"))
	writeEmptyRiskState(t, dir)
	s := workbuddy.New()
	defer s.Close()

	cnAuth := parsedIdentity(t, "workbuddy", "")
	h := newFakeHostHarness(t, []workbuddy.AuthData{cnAuth})
	checkins := 0
	h.handler = func(method, reqURL string, body []byte) (int, []byte) {
		switch {
		case strings.HasSuffix(reqURL, "/v2/billing/meter/checkin-activity-status"):
			return 200, []byte(`{"code":0,"data":{"active":true,"today_checked_in":false,"daily_credit":100}}`)
		case strings.HasSuffix(reqURL, "/v2/billing/meter/daily-checkin"):
			checkins++
			return 500, []byte(`{"code":10000,"message":"temporary"}`)
		default:
			return 404, []byte(`{}`)
		}
	}
	first, err := s.RunAccountCheckin(context.Background(), "cb-1", h.call, "workbuddy-a")
	if err != nil {
		t.Fatal(err)
	}
	if checkins != 1 || (first.Outcome != "failed" && first.Outcome != "uncertain") {
		t.Fatalf("unexpected first uncertain result: %+v calls=%d", first, checkins)
	}
	before := checkins
	retry, err := s.RunAccountCheckin(context.Background(), "cb-2", h.call, "workbuddy-a")
	if err != nil {
		t.Fatal(err)
	}
	if checkins != before || (retry.Outcome != "failed" && retry.Outcome != "uncertain") {
		t.Fatalf("uncertain write was retried: %+v calls=%d", retry, checkins)
	}
}

func TestPanelDailyActionsRequireExplicitAccount(t *testing.T) {
	t.Setenv(workbuddy.ConfigPathEnv, filepath.Join(t.TempDir(), "config.json"))
	s := workbuddy.New()
	defer s.Close()

	cnAuth := parsedIdentity(t, "workbuddy", "")
	h := newFakeHostHarness(t, []workbuddy.AuthData{cnAuth})
	body, _ := json.Marshal(map[string]any{})
	_, err := s.HandleManagement(context.Background(), "cb", h.call, http.MethodPost, "/v0/management/plugins/cpa-workbuddy/checkin", nil, body, "0.2.4")
	if err == nil || !strings.Contains(err.Error(), "auth_index is required") {
		t.Fatalf("expected explicit-account rejection, got %v", err)
	}
}

func TestAutoCheckinDefaultsOff(t *testing.T) {
	t.Setenv(workbuddy.ConfigPathEnv, filepath.Join(t.TempDir(), "config.json"))
	s := workbuddy.New()
	defer s.Close()
	if s.Config().AutoCheckinEnabled {
		t.Fatal("automatic daily writes must default off")
	}
}
