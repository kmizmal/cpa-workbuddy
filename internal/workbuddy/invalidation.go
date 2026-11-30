package workbuddy

import (
	"encoding/json"
	"strings"
)

// bearerChallengeError reads only the `error` parameter of a Bearer challenge
// and ignores parameter-looking text inside quoted descriptions.
func bearerChallengeError(value string) string {
	value = strings.TrimSpace(value)
	scheme, rest, found := strings.Cut(value, " ")
	if !found || !strings.EqualFold(scheme, "Bearer") {
		return ""
	}
	for part := range strings.SplitSeq(rest, ",") {
		key, raw, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "error") {
			continue
		}
		raw = strings.Trim(strings.TrimSpace(raw), `"`)
		if strings.EqualFold(raw, "invalid_token") {
			return "invalid_token"
		}
	}
	return ""
}

func authenticationReason(status int, headers map[string][]string, body []byte) string {
	if status < 400 || status >= 500 {
		return ""
	}
	if status == 401 {
		for key, values := range headers {
			if !strings.EqualFold(key, "WWW-Authenticate") {
				continue
			}
			for _, value := range values {
				if bearerChallengeError(value) == "invalid_token" {
					return "invalid_token"
				}
			}
		}
	}
	var response struct {
		Code  json.RawMessage `json:"code"`
		Error json.RawMessage `json:"error"`
	}
	if json.Unmarshal(body, &response) != nil {
		return ""
	}
	if status == 401 && (string(response.Code) == "12153" || string(response.Code) == `"12153"`) {
		return "invalid_grant"
	}
	var name string
	if json.Unmarshal(response.Error, &name) != nil {
		var detail struct {
			Type string `json:"type"`
			Code string `json:"code"`
		}
		if json.Unmarshal(response.Error, &detail) != nil {
			return ""
		}
		name = detail.Code
		if name == "" {
			name = detail.Type
		}
	}
	switch name {
	case "invalid_grant":
		return "invalid_grant"
	case "revoked", "token_revoked":
		return "revoked"
	case "invalid_token":
		if status == 401 {
			return "invalid_token"
		}
	}
	return ""
}
