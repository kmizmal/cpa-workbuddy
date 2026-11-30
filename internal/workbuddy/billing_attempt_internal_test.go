package workbuddy

import "testing"

func TestDailyWriteMayHaveSentDistinguishesPreSendFailures(t *testing.T) {
	for _, test := range []struct {
		name string
		err  error
		want bool
	}{
		{name: "success", err: nil, want: true},
		{name: "risk state", err: riskUnavailable(), want: false},
		{name: "account restricted", err: failure("account_restricted", "restricted", 403), want: false},
		{name: "host unavailable", err: failure("host_unavailable", "unavailable", 503), want: false},
		{name: "host callback failure", err: failure("host_http_failed", "failed", 502), want: true},
		{name: "upstream response", err: &apiCallError{status: 500, message: "upstream"}, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := dailyWriteMayHaveSent(test.err); got != test.want {
				t.Fatalf("dailyWriteMayHaveSent(%v) = %v; want %v", test.err, got, test.want)
			}
		})
	}
}
