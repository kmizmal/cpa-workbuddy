package workbuddy_test

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"cpa-workbuddy/internal/workbuddy"
)

func writeEmptyRiskState(t *testing.T, dir string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "risk-state.json"), []byte(`{"version":1,"accounts":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestChatRiskRestrictionSurvivesRestartAndIsScopeBound(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(workbuddy.ConfigPathEnv, filepath.Join(dir, "config.json"))
	if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "risk-state.json")
	if err := os.WriteFile(state, []byte(`{"version":1,"accounts":{}}`), 0o600); err != nil {
		t.Fatal(err)
	}

	personal := parsedIdentity(t, "workbuddy", "")
	enterprise := parsedIdentity(t, "workbuddy", "enterprise-example")
	international := parsedIdentity(t, "workbuddy-ai", "")
	body, opens := `{"code":11140,"msg":"Request refused"}`, 0
	call := func(method string, _ []byte) ([]byte, error) {
		switch method {
		case "host.http.do_stream":
			opens++
			return []byte(`{"ok":true,"result":{"status_code":403,"stream_id":"risk"}}`), nil
		case "host.http.stream_read":
			return json.Marshal(map[string]any{"ok": true, "result": map[string]any{"payload": []byte(body), "done": true}})
		case "host.http.stream_close", "host.log":
			return []byte(`{"ok":true,"result":{}}`), nil
		default:
			t.Errorf("unexpected host callback %s", method)
			return nil, errors.New("unexpected callback")
		}
	}
	assertChat := func(s *workbuddy.Service, auth workbuddy.AuthData, want string, wantOpens int) {
		t.Helper()
		_, err := invoke(s, context.Background(), "executor.execute", chatWireRequest(auth, false), call)
		if detail, ok := errors.AsType[*workbuddy.Error](err); !ok || detail.Code != want || opens != wantOpens {
			t.Fatalf("error=%v, opens=%d; want code=%q opens=%d", err, opens, want, wantOpens)
		}
	}

	s := workbuddy.New()
	defer s.Close()
	assertChat(s, personal, "policy_reject", 1)
	assertChat(s, personal, "policy_reject", 2)
	body = `{"code":11140,"msg":"Account has been restricted due to unusual activity"}`
	assertChat(s, personal, "account_restricted", 3)
	assertChat(s, personal, "account_restricted", 3)
	s.Close()

	s = workbuddy.New()
	defer s.Close()
	assertChat(s, personal, "account_restricted", 3)
	body = `{"code":11140,"msg":"Request refused"}`
	assertChat(s, enterprise, "policy_reject", 4)
	assertChat(s, international, "policy_reject", 5)

	s.Close()
	if err := os.Remove(state); err != nil {
		t.Fatal(err)
	}
	s = workbuddy.New()
	defer s.Close()
	assertChat(s, personal, "risk_state_unavailable", 5)
}
