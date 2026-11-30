package workbuddy_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"cpa-workbuddy/internal/workbuddy"
)

func TestChatKeepsLaterWaitAndRequiresReviewForVeryLongWait(t *testing.T) {
	for _, tc := range []struct {
		name              string
		header            []string
		first, hint, next string
	}{
		{"conflict", []string{"7", "45"}, "rate_limit_exceeded", "45", "local_cooldown"},
		{"long", []string{"86401"}, "retry_review_required", "", "retry_review_required"},
		{"overflow", []string{"18446744073709551616"}, "retry_review_required", "", "retry_review_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := workbuddy.New()
			t.Cleanup(s.Close)
			request := chatWireRequest(parsedIdentity(t, "workbuddy", ""), false)
			opens := 0
			call := func(method string, _ []byte) ([]byte, error) {
				switch method {
				case "host.http.do_stream":
					opens++
					return json.Marshal(map[string]any{"ok": true, "result": map[string]any{"status_code": 429, "headers": map[string][]string{"Retry-After": tc.header}, "stream_id": "retry"}})
				case "host.http.stream_read":
					return []byte(`{"ok":true,"result":{"done":true}}`), nil
				case "host.http.stream_close", "host.log":
					return []byte(`{"ok":true,"result":{}}`), nil
				}
				return nil, errors.New("unexpected callback")
			}
			_, err := invoke(s, context.Background(), "executor.execute", request, call)
			first, ok := errors.AsType[*workbuddy.Error](err)
			if !ok || first.Code != tc.first || first.RetryAfter != tc.hint {
				t.Fatalf("first error: %+v (detail=%#v)", err, first)
			}
			_, err = invoke(s, context.Background(), "executor.execute", request, call)
			second, ok := errors.AsType[*workbuddy.Error](err)
			if !ok || second.Code != tc.next || opens != 1 {
				t.Fatalf("next error: %v opens=%d", err, opens)
			}
		})
	}
}

func TestBillingKeepsLaterWaitAndBlocksImmediateResubmission(t *testing.T) {
	for _, tc := range []struct {
		name, header, first, hint, next string
	}{
		{"conflict", `"7","45"`, "upstream_error", "45", "local_cooldown"},
		{"long", `"86401"`, "retry_review_required", "", "retry_review_required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := workbuddy.New()
			defer s.Close()
			h := newFakeHostHarness(t, []workbuddy.AuthData{parsedIdentity(t, "workbuddy", "")})
			opens := 0
			call := func(method string, raw []byte) ([]byte, error) {
				if method == "host.http.do" {
					opens++
					return []byte(`{"ok":true,"result":{"StatusCode":429,"Headers":{"Retry-After":[` + tc.header + `]}}}`), nil
				}
				return h.call(method, raw)
			}
			for _, want := range []string{tc.first, tc.next} {
				_, err := s.FetchAccountQuota(context.Background(), "cb", call, "workbuddy-a", nil)
				detail, ok := errors.AsType[*workbuddy.Error](err)
				if !ok || detail.Code != want || detail.RetryAfter != tc.hint || opens != 1 {
					t.Fatalf("error = %#v; HTTP calls = %d; want %s/%q and 1 call", detail, opens, want, tc.hint)
				}
			}
		})
	}
}

func TestLoginPollHonorsUpstreamWaitWithoutChangingPendingShape(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		s := workbuddy.New()
		defer s.Close()
		reads := 0
		call := host(t, func(req httpRequest) ([]byte, error) {
			if req.Method == "POST" {
				return success(stateReply("workbuddy"))
			}
			reads++
			return []byte(`{"ok":true,"result":{"StatusCode":429,"Headers":{"Retry-After":["12"]}}}`), nil
		})
		flow := begin(t, s, "workbuddy", call)
		pollOnce := func(wantReads int) {
			if res := poll(t, s, context.Background(), flow.State, call); res.Status != "pending" || reads != wantReads {
				t.Fatalf("poll=%#v HTTP calls=%d; want pending and %d calls", res, reads, wantReads)
			}
		}
		pollOnce(1)
		time.Sleep(3 * time.Second)
		pollOnce(1)
		time.Sleep(9 * time.Second)
		pollOnce(2)
	})
}
