package workbuddy_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"cpa-workbuddy/internal/workbuddy"
)

func TestChatRefusalTerminatesBothExecutionModes(t *testing.T) {
	const input = `[{"role":"system","content":"You are an AI agent powered by Example Harness."},{"role":"user","content":"Read the file."},{"role":"assistant","content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"read","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c1","content":"result"},{"role":"user","content":"Continue."}]`
	const native = `{"max_tokens":64,"messages":[{"role":"user","content":"first"},{"role":"assistant","content":[{"type":"thinking","thinking":"old","signature":"CAQSforeign"},{"type":"text","text":"answer"}]},{"role":"user","content":"continue"}]}`
	for _, method := range []string{"executor.execute", "executor.execute_stream"} {
		for _, tc := range []struct {
			name       string
			status     int
			body, want string
			native     bool
			challenge  bool
		}{
			{"channel", 400, `{"code":11128}`, "channel_rejected", false, false},
			{"continuation", 400, `{"code":11153}`, "tool_continuation_rejected", false, false},
			{"signature", 400, `{"error":{"code":"400001","internal_code":"11159"}}`, "thinking_signature_rejected", true, false},
			{"chat-auth", 401, `{}`, "invalid_token", false, true},
			{"native-auth", 401, `{"error":{"code":"invalid_token"}}`, "invalid_token", true, false},
			{"rate", 429, `{}`, "rate_limit_exceeded", false, false},
			{"server", 503, `{}`, "upstream_unavailable", false, false},
		} {
			t.Run(method+"/"+tc.name, func(t *testing.T) {
				s := workbuddy.New()
				defer s.Close()
				auth := refreshIdentity(t, "workbuddy", "", time.Hour)
				req := chatWireRequest(auth, false)
				req["Payload"] = []byte(`{"messages":` + input + `}`)
				if tc.native {
					req = messagesRequestInput(auth, []byte(native))
				}
				req["stream_id"] = "downstream"
				req["Stream"] = method == "executor.execute_stream"
				opens, closes := 0, 0
				_, err := invoke(s, context.Background(), method, req, func(method string, raw []byte) ([]byte, error) {
					switch method {
					case "host.http.do_stream":
						opens++
						var request httpRequest
						if err := json.Unmarshal(raw, &request); err != nil {
							return nil, err
						}
						if opens != 1 || strings.Join(request.Headers["Authorization"], "") != "Bearer access-start" {
							t.Error("refusal replayed or credential changed")
						}
						headers := map[string][]string{}
						if tc.challenge {
							headers["WWW-Authenticate"] = []string{`Bearer error="invalid_token"`}
						}
						return json.Marshal(map[string]any{"ok": true, "result": map[string]any{"status_code": tc.status, "headers": headers, "stream_id": "test"}})
					case "host.http.stream_read":
						return json.Marshal(map[string]any{"ok": true, "result": map[string]any{"payload": []byte(tc.body), "done": true}})
					case "host.http.stream_close":
						closes++
						return []byte(`{"ok":true,"result":{}}`), nil
					case "host.log":
						return []byte(`{"ok":true,"result":{}}`), nil
					default:
						t.Errorf("unexpected callback %s", method)
						return nil, errors.New("unexpected callback")
					}
				})
				detail, ok := errors.AsType[*workbuddy.Error](err)
				if !ok || detail.Code != tc.want || len(detail.Message) == 0 || opens != 1 || closes != 1 {
					t.Fatalf("error=%v opens=%d closes=%d", err, opens, closes)
				}
			})
		}
	}
}
