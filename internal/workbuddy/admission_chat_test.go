package workbuddy_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"

	"cpa-workbuddy/internal/workbuddy"
)

func TestChatAdmissionRejectsBeforeHostOpen(t *testing.T) {
	s := workbuddy.New()
	defer s.Close()
	cfg := s.Config()
	cfg.ChatGlobalConcurrency = 1
	cfg.ChatAuthConcurrency = 1
	cfg.ChatSessionConcurrency = 1
	cfg.ChatGlobalPerMinute = 120
	cfg.ChatAuthPerMinute = 32
	cfg.ChatGlobalPerHour = 3600
	cfg.ChatAuthPerHour = 600
	if err := s.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	req := chatWireRequest(parsedIdentity(t, "workbuddy", ""), false)
	entered := make(chan struct{})
	release := make(chan struct{})
	var opens atomic.Int32
	call := func(method string, raw []byte) ([]byte, error) {
		switch method {
		case "host.http.do_stream":
			if opens.Add(1) == 1 {
				close(entered)
				<-release
			}
			return json.Marshal(map[string]any{"ok": true, "result": map[string]any{"status_code": 200, "headers": map[string][]string{}, "stream_id": "upstream"}})
		case "host.http.stream_read":
			return json.Marshal(map[string]any{"ok": true, "result": map[string]any{"payload": []byte("data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"), "done": true}})
		case "host.http.stream_close":
			return []byte(`{"ok":true,"result":{}}`), nil
		default:
			return nil, errors.New("unexpected callback")
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := invoke(s, context.Background(), "executor.execute", req, call)
		done <- err
	}()
	<-entered
	// A rejected request should not get as far as translating its payload.
	candidate := chatWireRequest(parsedIdentity(t, "workbuddy", ""), false)
	candidate["Payload"] = []byte(`{"messages":false}`)
	_, err := invoke(s, context.Background(), "executor.execute", candidate, call)
	close(release)
	var detail *workbuddy.Error
	if !errors.As(err, &detail) || detail.Code != "local_concurrency_busy" || detail.HTTPStatus != 429 {
		t.Fatalf("second request error = %v", err)
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("host opens = %d, want 1", got)
	}
	if err := <-done; err != nil {
		t.Fatalf("first request: %v", err)
	}
}
