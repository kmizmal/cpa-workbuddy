package workbuddy

import (
	"errors"
	"testing"
	"time"
)

func admissionConfig() PluginConfig {
	cfg := DefaultPluginConfig()
	cfg.ChatGlobalConcurrency = 2
	cfg.ChatAuthConcurrency = 1
	cfg.ChatSessionConcurrency = 1
	cfg.ChatGlobalPerMinute = 100
	cfg.ChatAuthPerMinute = 100
	cfg.ChatGlobalPerHour = 1000
	cfg.ChatAuthPerHour = 1000
	cfg.LoginStartPerMinute = 100
	cfg.LoginPollPerMinute = 1000
	return cfg
}

func detailCode(t *testing.T, err error) string {
	t.Helper()
	var detail *Error
	if !errors.As(err, &detail) {
		t.Fatalf("error %v is not *Error", err)
	}
	return detail.Code
}

func TestAdmissionConcurrencyAndRelease(t *testing.T) {
	a := newAdmission()
	cfg := admissionConfig()
	now := time.Now()
	release, err := a.admitChat(cfg, "workbuddy-a", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.admitChat(cfg, "workbuddy-a", now); detailCode(t, err) != "local_concurrency_busy" {
		t.Fatalf("account concurrency error = %v", err)
	}
	release()
	release()
	if len(a.running) != 0 {
		t.Fatal("a released chat permit retained a concurrency key")
	}
	if _, err := a.admitChat(cfg, "workbuddy-a", now); err != nil {
		t.Fatalf("release did not restore capacity: %v", err)
	}
}

func TestAdmissionMinuteAndHourWindows(t *testing.T) {
	a := newAdmission()
	cfg := admissionConfig()
	cfg.ChatGlobalConcurrency = 64
	cfg.ChatAuthConcurrency = 8
	cfg.ChatGlobalPerMinute = 10
	cfg.ChatAuthPerMinute = 2
	now := time.Now()
	for range 2 {
		release, err := a.admitChat(cfg, "workbuddy-a", now)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
	if _, err := a.admitChat(cfg, "workbuddy-a", now); detailCode(t, err) != "local_rate_limited" {
		t.Fatalf("minute budget error = %v", err)
	}
	if _, err := a.admitChat(cfg, "workbuddy-b", now); err != nil {
		t.Fatalf("other account should keep its own budget: %v", err)
	}
	later := now.Add(2 * time.Minute)
	if _, err := a.admitChat(cfg, "workbuddy-a", later); err != nil {
		t.Fatalf("window did not expire: %v", err)
	}
}

func TestAdmissionHourBudget(t *testing.T) {
	a := newAdmission()
	cfg := admissionConfig()
	cfg.ChatGlobalConcurrency = 64
	cfg.ChatAuthConcurrency = 8
	cfg.ChatGlobalPerHour = 2
	cfg.ChatAuthPerHour = 2
	now := time.Now()
	for range 2 {
		release, err := a.admitChat(cfg, "workbuddy-a", now)
		if err != nil {
			t.Fatal(err)
		}
		defer release()
	}
	if _, err := a.admitChat(cfg, "workbuddy-a", now.Add(time.Minute)); detailCode(t, err) != "local_rate_limited" {
		t.Fatalf("hour budget error = %v", err)
	}
}

func TestAdmissionLoginBudgetsAndPollInterval(t *testing.T) {
	a := newAdmission()
	cfg := admissionConfig()
	cfg.LoginStartPerMinute = 2
	now := time.Now()
	if err := a.admitLoginStart(cfg, now); err != nil {
		t.Fatal(err)
	}
	if err := a.admitLoginStart(cfg, now); err != nil {
		t.Fatal(err)
	}
	if err := a.admitLoginStart(cfg, now); detailCode(t, err) != "login_busy" {
		t.Fatalf("start budget error = %v", err)
	}

	cfg.LoginPollMinIntervalMS = 2000
	cfg.LoginPollConcurrency = 1
	release, err := a.admitLoginPoll(cfg, "state", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := a.admitLoginPoll(cfg, "other", now); detailCode(t, err) != "login_poll_busy" {
		t.Fatalf("instance poll concurrency error = %v", err)
	}
	release()
	release()
	if len(a.running) != 0 {
		t.Fatal("a released login permit retained a concurrency key")
	}
	if _, err := a.admitLoginPoll(cfg, "state", now.Add(time.Second)); detailCode(t, err) != "login_poll_busy" {
		t.Fatalf("poll interval error = %v", err)
	}
	release, err = a.admitLoginPoll(cfg, "state", now.Add(2*time.Second))
	if err != nil {
		t.Fatalf("poll interval did not expire: %v", err)
	}
	release()
}

func TestAdmissionCapacityFailsNewScopesClosed(t *testing.T) {
	a := newAdmission()
	cfg := admissionConfig()
	cfg.AdmissionMaxKeys = 256
	keys := make([]string, 0, 260)
	for i := range 260 {
		keys = append(keys, "scope-"+string(rune('a'+i%26))+string(rune('a'+i/26)))
	}
	if err := a.reserveKeys(cfg, keys...); detailCode(t, err) != "local_capacity_exhausted" {
		t.Fatalf("capacity error = %v", err)
	}
}

func TestNormalizeConfigRejectsUnsafeAdmissionValues(t *testing.T) {
	cfg := DefaultPluginConfig()
	cfg.ChatGlobalConcurrency = 0
	if _, err := normalizeConfig(cfg); err == nil {
		t.Fatal("zero concurrency was accepted")
	}
	cfg = DefaultPluginConfig()
	cfg.ChatAuthConcurrency = 9
	if _, err := normalizeConfig(cfg); err == nil {
		t.Fatal("out-of-range account concurrency was accepted")
	}
	cfg = DefaultPluginConfig()
	cfg.ChatSessionConcurrency = 3
	if _, err := normalizeConfig(cfg); err == nil {
		t.Fatal("session concurrency above account was accepted")
	}
	cfg = DefaultPluginConfig()
	cfg.ChatAuthPerHour = 700
	if _, err := normalizeConfig(cfg); err == nil {
		t.Fatal("out-of-range hourly budget was accepted")
	}
}
