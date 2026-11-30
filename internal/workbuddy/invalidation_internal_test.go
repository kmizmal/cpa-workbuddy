package workbuddy

import "testing"

func TestBearerChallengeParsesOnlyErrorParameter(t *testing.T) {
	for _, tc := range []struct{ value, want string }{
		{`Bearer error="invalid_token"`, "invalid_token"},
		{`Bearer realm="workbuddy", error="invalid_token"`, "invalid_token"},
		{`Bearer error_description="invalid_token"`, ""},
		{`Bearer realm="error=invalid_token"`, ""},
		{`Basic error="invalid_token"`, ""},
		{`Bearer error="invalid_grant"`, ""},
	} {
		if got := bearerChallengeError(tc.value); got != tc.want {
			t.Fatalf("%q => %q, want %q", tc.value, got, tc.want)
		}
	}
}
