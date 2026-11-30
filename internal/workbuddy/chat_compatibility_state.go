package workbuddy

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
)

func (prepared *preparedChat) encodeBody(body map[string]json.RawMessage) error {
	payload, err := json.Marshal(body)
	if err != nil {
		return failure("invalid_request", "cannot encode WorkBuddy request", 400)
	}
	if len(payload) > maxChatPayload {
		return failure("request_too_large", "normalized WorkBuddy payload exceeds the 32 MiB limit", 413)
	}
	var compressed bytes.Buffer
	writer := gzip.NewWriter(&compressed)
	if _, err := writer.Write(payload); err != nil {
		return failure("internal_error", "cannot compress chat payload", 500)
	}
	if err := writer.Close(); err != nil {
		return failure("internal_error", "cannot finish compressed chat payload", 500)
	}
	prepared.request.Body = compressed.Bytes()
	return nil
}
