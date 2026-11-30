package workbuddy_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"cpa-workbuddy/internal/workbuddy"
)

func TestChatAccountCooldownStopsImmediateRepeat(t *testing.T) {
	s := workbuddy.New()
	defer s.Close()
	req := chatWireRequest(parsedIdentity(t, "workbuddy", ""), false)
	opens := 0
	call := func(method string, _ []byte) ([]byte, error) {
		switch method {
		case "host.http.do_stream":
			opens++
			return json.Marshal(map[string]any{"ok": true, "result": map[string]any{
				"status_code": 429,
				"headers":     map[string][]string{"Retry-After": {"7"}},
				"stream_id":   "cooldown",
			}})
		case "host.http.stream_read":
			return json.Marshal(map[string]any{"ok": true, "result": map[string]any{"payload": []byte(`{"code":6004,"msg":"slow down"}`), "done": true}})
		case "host.http.stream_close":
			return []byte(`{"ok":true,"result":{}}`), nil
		default:
			return nil, errors.New("unexpected callback")
		}
	}
	_, err := invoke(s, context.Background(), "executor.execute", req, call)
	var first *workbuddy.Error
	if !errors.As(err, &first) || first.Code != "soft_rate_limit" || first.RetryAfter != "7" {
		t.Fatalf("first error = %#v", err)
	}
	_, err = invoke(s, context.Background(), "executor.execute", req, call)
	var second *workbuddy.Error
	if !errors.As(err, &second) || second.Code != "local_cooldown" || second.HTTPStatus != 429 || second.RetryAfter == "" {
		t.Fatalf("second error = %#v", err)
	}
	if opens != 1 {
		t.Fatalf("host opens = %d, want 1", opens)
	}
}
