package workbuddy

import (
	"fmt"
	"time"
)

// riskEvent is the minimal structured observation contract. It deliberately
// excludes account, session, credential and prompt values.
type riskEvent struct {
	Operation    string
	Site         string
	Model        string
	Decision     string
	UpstreamCode string
	WaitSeconds  int64
	DurationMs   int64
	Count        int
	TraceID      string
}

func riskTraceID() string {
	return fmt.Sprintf("risk-%x", time.Now().UnixNano())
}

func emitRiskEvent(call func(string, []byte) ([]byte, error), callbackID string, event riskEvent) {
	if call == nil {
		return
	}
	fields := map[string]any{
		"operation": event.Operation,
		"decision":  event.Decision,
		"trace_id":  event.TraceID,
	}
	if event.Site != "" {
		fields["site"] = event.Site
	}
	if event.Model != "" {
		fields["model"] = event.Model
	}
	if event.UpstreamCode != "" {
		fields["upstream_code"] = event.UpstreamCode
	}
	if event.WaitSeconds > 0 {
		fields["wait_seconds"] = event.WaitSeconds
	}
	if event.DurationMs >= 0 {
		fields["duration_ms"] = event.DurationMs
	}
	if event.Count > 0 {
		fields["count"] = event.Count
	}
	emitHostLog(call, callbackID, "info", "WorkBuddy risk decision", fields)
}

func riskErrorCode(err error) string {
	if detail, ok := err.(*Error); ok && detail != nil {
		return detail.Code
	}
	return "internal_error"
}
