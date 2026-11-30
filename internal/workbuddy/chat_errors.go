package workbuddy

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const chatErrorLimit = 64 << 10

type upstreamFailure struct {
	code, authReason      string
	restricted, ambiguous bool
}

// decodeChatObject decodes only one object at this level. Inspecting keys before
// storing them avoids the last-member-wins behavior of json.Unmarshal on a map.
func decodeChatObject(body []byte) (map[string]json.RawMessage, bool) {
	if !utf8.Valid(body) {
		return nil, false
	}
	d := json.NewDecoder(bytes.NewReader(body))
	if token, err := d.Token(); err != nil || token != json.Delim('{') {
		return nil, false
	}
	fields := make(map[string]json.RawMessage)
	duplicate := false
	for d.More() {
		token, err := d.Token()
		if err != nil {
			return nil, false
		}
		key, ok := token.(string)
		if !ok {
			return nil, false
		}
		var value json.RawMessage
		if d.Decode(&value) != nil {
			return nil, false
		}
		if _, exists := fields[key]; exists {
			duplicate = true
		}
		fields[key] = value
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return nil, false
	}
	if _, err := d.Token(); err != io.EOF {
		return nil, false
	}
	return fields, duplicate
}

func readUpstreamFailure(body []byte) upstreamFailure {
	root, duplicate := decodeChatObject(body)
	nested, nestedDuplicate := decodeChatObject(root["error"])
	if duplicate || nestedDuplicate {
		return upstreamFailure{ambiguous: true}
	}
	top, inner := chatErrorCode(root["code"]), chatErrorCode(nested["code"])
	for _, alternative := range []string{chatErrorCode(root["internal_code"]), chatErrorCode(root["error_code"])} {
		if top != "" && alternative != "" && top != alternative {
			return upstreamFailure{ambiguous: true}
		}
	}
	internal := chatErrorCode(nested["internal_code"])
	// Native Messages already recognizes this exact signature error envelope.
	if (inner == "400001" || inner == "") && internal == "11159" {
		inner = internal
	} else if internal != "" && internal != inner && inner != "" {
		return upstreamFailure{ambiguous: true}
	}
	if top != "" && inner != "" && top != inner {
		return upstreamFailure{ambiguous: true}
	}
	res := upstreamFailure{code: top}
	if res.code == "" && len(root["code"]) == 0 {
		// These nested forms are covered by existing Chat/Messages fixtures.
		// In particular, an unverified nested restriction never sets account state.
		switch inner {
		case "context_length_exceeded", "context_window_exceeded", "11159":
			res.code = inner
		}
	}
	if top == "11140" {
		var msg, message string
		_ = json.Unmarshal(root["msg"], &msg)
		_ = json.Unmarshal(root["message"], &message)
		msg, message = normalizeChatDisplay(msg), normalizeChatDisplay(message)
		if len(root["msg"]) != 0 && len(root["message"]) != 0 && msg != message {
			return upstreamFailure{ambiguous: true}
		}
		if msg == "" {
			msg = message
		}
		switch msg {
		case "account has been restricted due to unusual activity", "账号存在异常行为", "帳號存在異常行為":
			res.restricted = true
		}
	}
	kind := chatErrorCode(nested["type"])
	for _, candidate := range []string{inner, kind, chatErrorCode(root["error"])} {
		switch candidate {
		case "invalid_token", "invalid_grant", "revoked", "token_revoked":
			if candidate == "token_revoked" {
				candidate = "revoked"
			}
			if res.authReason != "" && res.authReason != candidate {
				return upstreamFailure{ambiguous: true}
			}
			res.authReason = candidate
		}
	}
	// Business and credential evidence must not be mixed in one envelope.
	if res.code != "" && res.authReason != "" && res.code != "12153" {
		return upstreamFailure{ambiguous: true}
	}
	return res
}

func normalizeChatDisplay(value string) string {
	if len(value) > 512 {
		return ""
	}
	return strings.ToLower(strings.Join(strings.Fields(value), " "))
}

func chatErrorCode(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		var number json.Number
		if json.Unmarshal(raw, &number) != nil {
			return ""
		}
		value = number.String()
	}
	if len(value) > 64 {
		return ""
	}
	for _, c := range value {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return ""
		}
	}
	return value
}

func chatHTTPFailure(status int, headers map[string][]string, body []byte) *Error {
	upstream := readUpstreamFailure(body)
	code, message := "upstream_http_failed", "WorkBuddy request failed"
	var matched string
	if len(upstream.code) <= 9 {
		if _, err := strconv.ParseUint(upstream.code, 10, 32); err == nil {
			matched = upstream.code
		}
	}
	html := strings.HasPrefix(strings.ToLower(chatHeader(headers, "Content-Type")), "text/html") ||
		bytes.HasPrefix(bytes.TrimSpace(body), []byte("<"))
	switch {
	case upstream.ambiguous:
		code, message = "upstream_error_ambiguous", "WorkBuddy returned conflicting error evidence"
	case status == http.StatusPaymentRequired || (status >= 400 && status < 500 && upstream.code == "14018"):
		code, message = "credit_package_exhausted", "WorkBuddy requires an active credit package with available balance"
	case status == http.StatusUnauthorized && (authenticationReason(status, headers, nil) != "" || upstream.code == "12153" || upstream.authReason != ""):
		code, message = "invalid_token", "WorkBuddy rejected the credential"
	case status == http.StatusUnauthorized || status == http.StatusForbidden && html:
		code, message, status, matched = "gateway_rejected", "WorkBuddy gateway rejected the request", http.StatusBadGateway, ""
	case status == http.StatusRequestTimeout || status == http.StatusGatewayTimeout:
		code, message = "upstream_timeout", "WorkBuddy request timed out"
	case status >= 500 && status <= 599:
		code, message = "upstream_unavailable", "WorkBuddy service is temporarily unavailable"
	case status < 400 || status > 599:
		status, matched = http.StatusBadGateway, ""
	case upstream.authReason == "invalid_grant" || upstream.authReason == "revoked":
		code, message, status = "invalid_token", "WorkBuddy rejected the credential", http.StatusUnauthorized
	case upstream.code == "10085":
		code, message, status = "client_version_rejected", "WorkBuddy rejected the client version", http.StatusBadGateway
	case upstream.code == "11140" && upstream.restricted && (status == http.StatusBadRequest || status == http.StatusForbidden):
		code, message = "account_restricted", "WorkBuddy restricted this account; account review is required"
	case upstream.code == "11140":
		code, message = "policy_reject", "WorkBuddy rejected this request under its content policy"
	case upstream.code == "11159":
		code, message = "thinking_signature_rejected", "WorkBuddy rejected a Messages thinking signature"
	case upstream.code == "11153":
		code, message = "tool_continuation_rejected", "WorkBuddy rejected the tool continuation shape"
	case upstream.code == "11128":
		code, message = "channel_rejected", "WorkBuddy rejected the client channel"
	case upstream.code == "6004":
		code, message = "soft_rate_limit", "WorkBuddy temporarily limited this account"
	case upstream.code == "14003":
		code, message = "model_busy", "The WorkBuddy model is temporarily busy"
	case upstream.code == "6020" || upstream.code == "6021" || upstream.code == "6022":
		code, message = "upstream_queue_pending", "WorkBuddy did not complete the queued request"
	case upstream.code == "context_length_exceeded" || upstream.code == "context_window_exceeded":
		code, message = "context_length_exceeded", "WorkBuddy rejected a request exceeding the model context limit"
	case status == http.StatusForbidden:
		code, message = "upstream_permission_denied", "WorkBuddy denied the request"
	case status == http.StatusTooManyRequests:
		code, message = "rate_limit_exceeded", "WorkBuddy rate limit exceeded"
	}
	if matched != "" {
		message += " (upstream code " + matched + ")"
	}
	return &Error{Code: code, Message: message, HTTPStatus: status, UpstreamCode: matched, RetryAfter: safeRetryAfter(chatHeader(headers, "Retry-After"))}
}

func safeRetryAfter(value string) string {
	value = strings.TrimSpace(value)
	if len(value) == 0 || len(value) > 128 || !safeValue(value) {
		return ""
	}
	if seconds, err := strconv.ParseUint(value, 10, 64); err == nil && seconds <= uint64((1<<63-1)/time.Second) {
		return value
	}
	if _, err := http.ParseTime(value); err == nil {
		return value
	}
	return ""
}
