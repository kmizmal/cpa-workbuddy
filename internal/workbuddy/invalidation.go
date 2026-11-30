package workbuddy

import (
	"encoding/json"
	"regexp"
	"strings"
)

// Accept a single Bearer challenge with unambiguous auth-params. The quoted
// value alternative keeps commas and escaped quotes inside one parameter.
var bearerParameter = regexp.MustCompile(`^[ \t]*([A-Za-z][A-Za-z0-9_-]*)[ \t]*=[ \t]*("(?:[^"\\\x00-\x1f\x7f]|\\[ -~])*"|[A-Za-z0-9._~+\-]+)[ \t]*`)

func bearerChallengeError(value string) string {
	if len(value) > 4096 || !safeValue(value) {
		return ""
	}
	value = strings.TrimSpace(value)
	end := strings.IndexAny(value, " \t")
	if end < 0 || !strings.EqualFold(value[:end], "Bearer") {
		return ""
	}
	var result string
	seen := make(map[string]bool)
	for rest := value[end:]; ; {
		parts := bearerParameter.FindStringSubmatch(rest)
		if len(parts) != 3 {
			return ""
		}
		key := strings.ToLower(parts[1])
		if seen[key] {
			return ""
		}
		seen[key] = true
		if key == "error" && (parts[2] == "invalid_token" || parts[2] == `"invalid_token"`) {
			result = "invalid_token"
		}
		rest = rest[len(parts[0]):]
		if rest == "" {
			return result
		}
		if rest[0] != ',' {
			return ""
		}
		rest = rest[1:]
	}
}

func authenticationReason(status int, headers map[string][]string, body []byte) string {
	if status < 400 || status >= 500 {
		return ""
	}
	var challenge string
	if status == 401 {
		seen := false
		for key, values := range headers {
			if !strings.EqualFold(key, "WWW-Authenticate") {
				continue
			}
			if seen || len(values) != 1 {
				return ""
			}
			seen = true
			challenge = bearerChallengeError(values[0])
		}
	}
	// A trusted header can stand on its own, but do not parse an oversized
	// response or accept a JSON response with contradictory auth evidence.
	if len(body) > chatErrorLimit {
		return challenge
	}
	root, duplicate := decodeChatObject(body)
	detail, duplicateDetail := decodeChatObject(root["error"])
	if duplicate || duplicateDetail {
		return ""
	}
	name := func(raw json.RawMessage) string {
		var value string
		_ = json.Unmarshal(raw, &value)
		if value == "token_revoked" {
			return "revoked"
		}
		return value
	}
	codeName, typeName := name(detail["code"]), name(detail["type"])
	if codeName != "" && typeName != "" && codeName != typeName {
		return ""
	}
	bodyReason := name(root["error"])
	if bodyReason == "" {
		bodyReason = codeName
		if bodyReason == "" {
			bodyReason = typeName
		}
	}
	if status == 401 && (string(root["code"]) == "12153" || string(root["code"]) == `"12153"`) {
		if bodyReason != "" && bodyReason != "invalid_grant" {
			return ""
		}
		bodyReason = "invalid_grant"
	}
	if challenge != "" {
		if bodyReason != "" && bodyReason != challenge {
			return ""
		}
		return challenge
	}
	switch bodyReason {
	case "invalid_grant", "revoked":
		return bodyReason
	case "invalid_token":
		if status == 401 {
			return bodyReason
		}
	}
	return ""
}
