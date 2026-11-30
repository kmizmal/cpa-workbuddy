package workbuddy_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"cpa-workbuddy/internal/workbuddy"
)

func TestChatRiskEventIsStructuredAndSanitized(t *testing.T) {
	s := workbuddy.New()
	defer s.Close()
	var events []map[string]any
	call := func(method string, raw []byte) ([]byte, error) {
		switch method {
		case "host.http.do_stream":
			return json.Marshal(map[string]any{"ok": true, "result": map[string]any{
				"status_code": 429,
				"headers":     map[string][]string{"Retry-After": {"7"}},
				"stream_id":   "event",
			}})
		case "host.http.stream_read":
			return json.Marshal(map[string]any{"ok": true, "result": map[string]any{"payload": []byte(`{"code":6004,"msg":"slow down"}`), "done": true}})
		case "host.http.stream_close":
			return []byte(`{"ok":true,"result":{}}`), nil
		case "host.log":
			var event map[string]any
			if err := json.Unmarshal(raw, &event); err != nil {
				t.Fatal(err)
			}
			events = append(events, event)
			return []byte(`{"ok":true,"result":{}}`), nil
		default:
			return nil, errors.New("unexpected callback")
		}
	}
	if _, err := invoke(s, context.Background(), "executor.execute", chatWireRequest(parsedIdentity(t, "workbuddy", ""), false), call); err == nil {
		t.Fatal("expected rate-limit failure")
	}
	if len(events) != 1 {
		t.Fatalf("risk events = %d, want 1", len(events))
	}
	fields, ok := events[0]["fields"].(map[string]any)
	if !ok || fields["operation"] != "chat" || fields["decision"] != "soft_rate_limit" || fields["upstream_code"] != "6004" {
		t.Fatalf("event = %#v", events[0])
	}
	raw, _ := json.Marshal(events[0])
	for _, secret := range []string{"fixture-browser-access", "person", "auth_id", "storage", "prompt"} {
		if strings.Contains(strings.ToLower(string(raw)), secret) {
			t.Fatalf("event leaked %q: %s", secret, raw)
		}
	}
}
