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

func TestRiskFailsClosedAfterOwnershipMarkerIsLost(t *testing.T) {
	dir := t.TempDir()
	t.Setenv(workbuddy.ConfigPathEnv, filepath.Join(dir, "config.json"))
	writeEmptyRiskState(t, dir)
	old := workbuddy.New()
	t.Cleanup(old.Close)
	if err := os.Remove(filepath.Join(dir, "risk-state.json.active")); err != nil {
		t.Fatal(err)
	}
	old.Close()
	next := workbuddy.New()
	t.Cleanup(next.Close)
	opens := 0
	_, err := invoke(next, context.Background(), "executor.execute", chatWireRequest(parsedIdentity(t, "workbuddy", ""), false), func(method string, _ []byte) ([]byte, error) {
		if method == "host.http.do_stream" {
			opens++
		}
		return nil, errors.New("unexpected callback")
	})
	if detail, ok := errors.AsType[*workbuddy.Error](err); !ok || detail.Code != "risk_state_unavailable" || opens != 0 {
		t.Fatalf("missing ownership marker after unclean close: error=%v opens=%d", err, opens)
	}
}

func TestRestrictionTakesEffectBeforeDiagnosticCallback(t *testing.T) {
	s := workbuddy.New()
	t.Cleanup(s.Close)
	req := chatWireRequest(parsedIdentity(t, "workbuddy", ""), false)
	opens := 0
	var observed error
	_, err := invoke(s, context.Background(), "executor.execute", req, func(method string, _ []byte) ([]byte, error) {
		switch method {
		case "host.http.do_stream":
			opens++
			return []byte(`{"ok":true,"result":{"status_code":403,"stream_id":"risk"}}`), nil
		case "host.http.stream_read":
			return json.Marshal(map[string]any{"ok": true, "result": map[string]any{"done": true, "payload": []byte(`{"code":11140,"msg":"Account has been restricted due to unusual activity"}`)}})
		case "host.http.stream_close":
			return []byte(`{"ok":true,"result":{}}`), nil
		case "host.log":
			_, observed = invoke(s, context.Background(), "executor.execute", req, func(method string, _ []byte) ([]byte, error) {
				if method == "host.http.do_stream" {
					opens++
				}
				return nil, errors.New("unexpected callback")
			})
			return []byte(`{"ok":true,"result":{}}`), nil
		default:
			return nil, errors.New("unexpected callback")
		}
	})
	first, firstOK := errors.AsType[*workbuddy.Error](err)
	blocked, blockedOK := errors.AsType[*workbuddy.Error](observed)
	if !firstOK || first.Code != "account_restricted" || !blockedOK || blocked.Code != "account_restricted" || opens != 1 {
		t.Fatalf("decision at log boundary: first=%v subsequent=%v opens=%d", err, observed, opens)
	}
}
