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
		{`Bearer realm="north, south", error="invalid_token"`, "invalid_token"},
		{`Bearer error="invalid_token", Error="invalid_request"`, ""},
		{`Bearer error="invalid_token", realm="incomplete`, ""},
	} {
		if got := bearerChallengeError(tc.value); got != tc.want {
			t.Fatalf("%q => %q, want %q", tc.value, got, tc.want)
		}
	}
}

func TestAmbiguousAuthEvidenceDoesNotIdentifyInvalidCredential(t *testing.T) {
	for _, body := range []string{
		`{"error":"invalid_grant","error":"invalid_token"}`,
		`{"error":{"code":"invalid_token","type":"invalid_grant"}}`,
		`{"code":12153,"error":"invalid_token"}`,
	} {
		if got := authenticationReason(401, nil, []byte(body)); got != "" {
			t.Errorf("ambiguous response returned %q", got)
		}
	}
	for _, headers := range []map[string][]string{
		{"WWW-Authenticate": {`Bearer error="invalid_token"`, `Bearer realm="another"`}},
		{"WWW-Authenticate": {`Bearer error="invalid_token"`}, "www-authenticate": {`Bearer error="invalid_request"`}},
	} {
		if got := authenticationReason(401, headers, nil); got != "" {
			t.Errorf("ambiguous challenge returned %q", got)
		}
	}
}
