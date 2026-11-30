package workbuddy_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"cpa-workbuddy/internal/workbuddy"
)

func TestManagementOperationEmitsSanitizedAuditEvent(t *testing.T) {
	s := workbuddy.New()
	defer s.Close()
	var logs []map[string]any
	call := func(method string, raw []byte) ([]byte, error) {
		if method != "host.log" {
			return nil, nil
		}
		var event map[string]any
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		logs = append(logs, event)
		return []byte(`{"ok":true,"result":{}}`), nil
	}
	res, err := s.HandleManagement(context.Background(), "audit-callback", call, http.MethodPost, "/v0/management/plugins/cpa-workbuddy/usage/reset", url.Values{}, nil, "0.2.4")
	if err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("reset = %+v, %v", res, err)
	}
	if len(logs) != 1 {
		t.Fatalf("audit events = %d, want 1", len(logs))
	}
	fields, ok := logs[0]["fields"].(map[string]any)
	if !ok {
		t.Fatalf("audit fields = %#v", logs[0])
	}
	if logs[0]["message"] != "WorkBuddy management operation" || fields["category"] != "usage/reset" || fields["method"] != "POST" || fields["result"] != "ok" {
		t.Fatalf("audit event = %#v", logs[0])
	}
	if fields["trace_id"] == "" || fields["trace_id"] == nil {
		t.Fatalf("missing trace id: %#v", fields)
	}
	raw, _ := json.Marshal(logs[0])
	for _, secret := range []string{"auth_index", "authorization", "token", "uid", "email"} {
		if strings.Contains(strings.ToLower(string(raw)), secret) {
			t.Fatalf("audit leaked %q: %s", secret, raw)
		}
	}
}
