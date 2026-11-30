package workbuddy

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"sync"
	"time"
)

// ExecutorResponse follows CPA's non-streaming executor response schema.
type ExecutorResponse struct {
	Payload  []byte
	Headers  map[string][]string
	Metadata map[string]any
}

type executorStreamResponse struct {
	Headers map[string][]string `json:"headers"`
}

type streamReference struct {
	StreamID string `json:"stream_id"`
	Error    string `json:"error,omitempty"`
}

type chatLease struct {
	call       func(string, []byte) ([]byte, error)
	upstream   string
	downstream string
	callbackID string
	upOnce     sync.Once
	upErr      error
	downOnce   sync.Once
	downErr    error
}

func hostRPC(call func(string, []byte) ([]byte, error), method string, req, target any) error {
	if call == nil {
		return failure("host_unavailable", "host callback is unavailable", 503)
	}
	raw, err := json.Marshal(req)
	if err != nil {
		return failure("internal_error", "cannot encode host callback request", 500)
	}
	reply, err := call(method, raw)
	if err != nil {
		return failure("host_callback_failed", "host callback failed", 502)
	}
	var envelope struct {
		OK     bool            `json:"ok"`
		Result json.RawMessage `json:"result"`
	}
	if json.Unmarshal(reply, &envelope) != nil || !envelope.OK || (target != nil && json.Unmarshal(envelope.Result, target) != nil) {
		return failure("host_callback_failed", "host returned an invalid callback response", 502)
	}
	return nil
}

func (lease *chatLease) closeUpstream() error {
	lease.upOnce.Do(func() {
		lease.upErr = hostRPC(lease.call, "host.http.stream_close", streamReference{StreamID: lease.upstream}, nil)
	})
	return lease.upErr
}

func (lease *chatLease) closeDownstream(err error) error {
	if lease.downstream == "" {
		return nil
	}
	lease.downOnce.Do(func() {
		ref := streamReference{StreamID: lease.downstream}
		if err != nil {
			ref.Error = err.Error()
		}
		lease.downErr = hostRPC(lease.call, "host.stream.close", ref, nil)
	})
	return lease.downErr
}

func (lease *chatLease) reportCleanup(stage string, cleanupErr error) {
	request := struct {
		HostCallbackID string            `json:"host_callback_id"`
		Level          string            `json:"level"`
		Message        string            `json:"message"`
		Fields         map[string]string `json:"fields"`
	}{lease.callbackID, "error", "WorkBuddy stream cleanup failed", map[string]string{"stage": stage, "error": cleanupErr.Error()}}
	if err := hostRPC(lease.call, "host.log", request, nil); err != nil {
		// The host diagnostic channel failed too; stderr is the last available sink.
		log.Print("WorkBuddy stream diagnostic callback failed: ", err, "; cleanup: ", cleanupErr)
	}
}

func (lease *chatLease) read(ctx context.Context) ([]byte, bool, error) {
	if ctx.Err() != nil {
		return nil, true, failure("request_cancelled", "WorkBuddy request was cancelled or expired", 408)
	}
	var chunk struct {
		Payload []byte `json:"payload"`
		Error   string `json:"error"`
		Done    bool   `json:"done"`
	}
	if err := hostRPC(lease.call, "host.http.stream_read", streamReference{StreamID: lease.upstream}, &chunk); err != nil {
		return nil, true, err
	}
	if ctx.Err() != nil {
		return nil, true, failure("request_cancelled", "WorkBuddy request was cancelled or expired", 408)
	}
	if chunk.Error != "" {
		return nil, true, failure("upstream_stream_failed", "WorkBuddy response stream failed", 502)
	}
	return chunk.Payload, chunk.Done, nil
}

func (s *Service) execute(ctx context.Context, method string, raw []byte, call func(string, []byte) ([]byte, error)) (any, error) {
	if method == "executor.identifier" {
		var req struct{}
		if err := decode(raw, &req); err != nil {
			return nil, err
		}
		return map[string]string{"identifier": provider}, nil
	}
	if method == "executor.count_tokens" || method == "executor.http_request" {
		return nil, failure("unsupported_operation", "WorkBuddy does not provide token counting or arbitrary HTTP forwarding", 501)
	}
	var req executorRequest
	if err := decode(raw, &req); err != nil {
		return nil, err
	}
	streaming := method == "executor.execute_stream"
	if streaming && req.StreamID == "" {
		return nil, failure("invalid_request", "streaming execution requires a host stream ID", 400)
	}
	target, err := s.validateChatTarget(req)
	if err != nil {
		return nil, err
	}
	eventStart := time.Now()
	eventTrace := riskTraceID()
	ctx, finish, err := s.begin(ctx, 1200*time.Second)
	if err != nil {
		return nil, err
	}
	reportRejection := func(err error) {
		emitRiskEvent(call, req.HostCallbackID, riskEvent{Operation: "chat", Site: target.site.id, Decision: riskErrorCode(err), DurationMs: time.Since(eventStart).Milliseconds(), TraceID: eventTrace})
	}
	if err := s.risk.check(req.AuthID); err != nil {
		reportRejection(err)
		finish()
		return nil, err
	}
	waitForChat := func() error {
		return s.cooldown.wait(time.Now(), cooldownChatRouteKey, cooldownAccountKey(req.AuthID), cooldownModelKey(target.site.id, target.model))
	}
	if err := waitForChat(); err != nil {
		reportRejection(err)
		finish()
		return nil, err
	}
	release, err := s.admission.admitChat(s.Config(), req.AuthID, time.Now())
	if err != nil {
		reportRejection(err)
		finish()
		return nil, err
	}
	prepared, err := prepareChat(req, target)
	if err != nil {
		release()
		finish()
		return nil, err
	}
	if ctx.Err() != nil {
		release()
		finish()
		return nil, failure("request_cancelled", "WorkBuddy request was cancelled or expired", 408)
	}
	if err := waitForChat(); err != nil {
		reportRejection(err)
		release()
		finish()
		return nil, err
	}
	// A submitted chat is never rewritten or replayed after any response.
	var opened struct {
		StatusCode int                 `json:"status_code"`
		Headers    map[string][]string `json:"headers"`
		StreamID   string              `json:"stream_id"`
	}
	// This last-hop check shares the account restriction's linearization
	// lock. Operations already admitted here own their callback lifecycle.
	if err := s.risk.check(req.AuthID); err != nil {
		reportRejection(err)
		release()
		finish()
		return nil, err
	}
	if ctx.Err() != nil {
		release()
		finish()
		return nil, failure("request_cancelled", "WorkBuddy request was cancelled or expired", 408)
	}
	if err := hostRPC(call, "host.http.do_stream", prepared.request, &opened); err != nil {
		release()
		finish()
		return nil, err
	}
	if opened.StreamID == "" {
		release()
		finish()
		return nil, failure("host_callback_failed", "host returned no upstream stream ID", 502)
	}
	lease := &chatLease{call: call, upstream: opened.StreamID, callbackID: req.HostCallbackID}
	if streaming {
		lease.downstream = req.StreamID
	}
	cancelled := make(chan struct{})
	stopCancel := context.AfterFunc(ctx, func() {
		defer close(cancelled)
		cancelErr := failure("request_cancelled", "WorkBuddy request was cancelled or expired", 408)
		if err := lease.closeUpstream(); err != nil {
			lease.reportCleanup("upstream", err)
		}
		if err := lease.closeDownstream(cancelErr); err != nil {
			lease.reportCleanup("downstream", err)
		}
	})
	cleanup := func() error {
		upErr := lease.closeUpstream()
		if !stopCancel() {
			<-cancelled
		}
		return upErr
	}
	if opened.StatusCode < 200 || opened.StatusCode >= 300 {
		// Error contents stay bounded and private, including the first 401.
		var body []byte
		var readErr error
		complete := false
		const maxErrorReads = 128
		for range maxErrorReads {
			chunk, done, err := lease.read(ctx)
			if err != nil {
				readErr = err
				break
			}
			if len(chunk) > chatErrorLimit-len(body) {
				break
			}
			body = append(body, chunk...)
			if done {
				complete = true
				break
			}
		}
		if !complete {
			body = nil
		}
		fault := chatHTTPFailure(opened.StatusCode, opened.Headers, body)
		firstDecision := true
		if fault.Code == "account_restricted" {
			var recordErr error
			firstDecision, recordErr = s.risk.restrict(req.AuthID, time.Now())
			if recordErr != nil {
				fault = riskUnavailable()
			}
		}
		fault = s.applyChatWait(req.AuthID, target.site.id, target.model, fault, opened.Headers, time.Now())
		if firstDecision {
			waitSeconds := int64(0)
			if wait, ok := retryDelay(fault.RetryAfter, time.Now()); ok {
				waitSeconds = int64((wait + time.Second - 1) / time.Second)
			}
			emitRiskEvent(call, req.HostCallbackID, riskEvent{
				Operation:    "chat",
				Site:         prepared.siteID,
				Decision:     fault.Code,
				UpstreamCode: fault.UpstreamCode,
				WaitSeconds:  waitSeconds,
				DurationMs:   time.Since(eventStart).Milliseconds(),
				TraceID:      eventTrace,
			})
		}
		closeErr := cleanup()
		if closeErr != nil {
			lease.reportCleanup("upstream", closeErr)
		}
		release()
		finish()
		return nil, errors.Join(fault, readErr, closeErr)
	}
	if ctx.Err() != nil {
		closeErr := cleanup()
		release()
		finish()
		return nil, errors.Join(failure("request_cancelled", "WorkBuddy request was cancelled or expired", 408), closeErr)
	}

	prepared.request.Body = nil
	read := func() ([]byte, bool, error) { return lease.read(ctx) }
	startedAt := time.Now()
	siteID := prepared.siteID
	factor := s.lookupModelCreditFactor(siteID, req.Model)
	if !streaming {
		payload, parseErr := prepared.consume(read, nil)
		closeErr := cleanup()
		release()
		finish()
		status := "success"
		var errText string
		if parseErr != nil || closeErr != nil {
			status = "error"
			errText = errors.Join(parseErr, closeErr).Error()
		}
		tokUsage, _ := extractTokenUsageFromPayload(payload)
		estCredits := 0.0
		if status == "success" {
			estCredits = factor
		}
		s.usage.record(UsageEvent{
			AuthIndex:        req.AuthID,
			Site:             siteID,
			Model:            req.Model,
			Streaming:        false,
			Status:           status,
			DurationMs:       time.Since(startedAt).Milliseconds(),
			Usage:            tokUsage,
			CreditFactor:     factor,
			EstimatedCredits: estCredits,
			Error:            errText,
		})
		if parseErr != nil || closeErr != nil {
			return nil, errors.Join(parseErr, closeErr)
		}
		return ExecutorResponse{Payload: payload, Headers: map[string][]string{"Content-Type": {"application/json"}}}, nil
	}
	downstreamID := req.StreamID
	go func() {
		defer finish()
		defer release()
		var streamUsage TokenUsage
		_, streamErr := prepared.consume(read, func(payload []byte) error {
			if ctx.Err() != nil {
				return failure("request_cancelled", "WorkBuddy request was cancelled or expired", 408)
			}
			if u, ok := extractTokenUsageFromPayload(payload); ok {
				streamUsage = mergeTokenUsage(streamUsage, u)
			}
			return hostRPC(call, "host.stream.emit", struct {
				StreamID string `json:"stream_id"`
				Payload  []byte `json:"payload"`
			}{downstreamID, payload}, nil)
		})
		if closeErr := lease.closeDownstream(streamErr); closeErr != nil {
			streamErr = errors.Join(streamErr, closeErr)
			lease.reportCleanup("downstream", closeErr)
		}
		if closeErr := cleanup(); closeErr != nil {
			streamErr = errors.Join(streamErr, closeErr)
			lease.reportCleanup("upstream", closeErr)
		}
		status := "success"
		var errText string
		estCredits := factor
		if streamErr != nil {
			status = "error"
			errText = streamErr.Error()
			estCredits = 0
		}
		s.usage.record(UsageEvent{
			AuthIndex:        req.AuthID,
			Site:             siteID,
			Model:            req.Model,
			Streaming:        true,
			Status:           status,
			DurationMs:       time.Since(startedAt).Milliseconds(),
			Usage:            streamUsage,
			CreditFactor:     factor,
			EstimatedCredits: estCredits,
			Error:            errText,
		})
	}()
	return executorStreamResponse{Headers: map[string][]string{"Content-Type": {"text/event-stream"}}}, nil
}
