package upstream

import (
	"context"
	"encoding/json"
	"time"

	"github.com/coder/websocket"

	"codex-lb/internal/adapters/wirejson"
)

func (a *HTTPAdapter) streamResponsesWebSocket(ctx context.Context, target Target, req responsesWireRequest, emit func(Event) error) (Result, error) {
	create, err := websocketCreateFrame(req, target.Capabilities)
	if err != nil {
		return Result{}, err
	}

	session, rejected, err := a.sessions.acquire(ctx, target, req.PreviousResponseID, a.client, websocketReuseFence{a.websocketReuseProbeAfter, a.websocketReuseProbeTimeout})
	// Scalars only below: the message must not stay in memory during the answer.
	size, previousID := len(create), req.PreviousResponseID
	mayUseHTTP := target.AllowHTTPFallback && !target.RequiredCapability && previousID == ""
	if err != nil {
		if failure := handshakeFailure(err); failure != nil && mayUseHTTP && size > SafeWebSocketMessageBytes && ctx.Err() == nil {
			failure.RejectedBeforeExecution, failure.WebSocketHTTPFallback = true, true
			a.sessions.pauseLargeUploads(target.ProviderID)
		}
		return rejected, err
	}
	keep, responseID := false, ""
	defer func() { a.sessions.release(session, keep, responseID, true) }()
	a.sessions.mu.Lock()
	priorID := session.latest
	a.sessions.mu.Unlock()
	limit := a.sessions.limitFor(session)
	large := size > min(limit, SafeWebSocketMessageBytes)
	httpFallback := large && mayUseHTTP
	if httpFallback && size > limit {
		// Nothing was written. Keep the connection unless a new one takes more.
		keep = size > a.WebSocketMessageLimit(target.ProviderID)
		return Result{}, notAccepted("The message exceeds the WebSocket message size of the provider", "", true)
	}
	connection := session.connection
	lease := session.arm()
	defer session.disarm(lease)
	if a.sessions.isLost(session) { // Closed since acquire; nothing was written.
		return Result{}, notAccepted("The provider closed the connection", previousID, httpFallback)
	}

	sentAt, answered := time.Now(), false
	defer func() {
		if large && !answered && ctx.Err() == nil {
			a.sessions.pauseLargeUploads(target.ProviderID)
			a.sessions.log().Warn("large WebSocket message was not answered", "provider", target.ProviderID,
				"bytes", size, "elapsed_ms", time.Since(sentAt).Milliseconds(), "pause_ms", largeUploadPause.Milliseconds())
		}
	}()
	if partial, err := a.writeMessage(ctx, connection, create); err != nil {
		if partial && ctx.Err() != nil {
			return Result{}, cancelledBeforeCreate(ctx)
		}
		if !closedHere(err) {
			lease.awaitLoss()
		}
		if partial {
			return Result{}, notAccepted(err.Error(), previousID, httpFallback)
		}
		return Result{}, wrapContext(ctx, &Error{Code: ErrorCodeConnection, Message: err.Error()})
	}
	probeErrors, stopProbe := a.probeWebSocket(ctx, session)
	defer stopProbe()
	var interrupts chan string
	if target.OnInterruptReady != nil {
		interrupts = make(chan string, 1)
		target.OnInterruptReady(interrupts)
		defer target.OnInterruptReady(nil)
	}
	stopInterrupts := func() error {
		if interrupts == nil {
			return nil
		}
		// Unregister under the ingress lock before draining, so no sender can race release.
		target.OnInterruptReady(nil)
		queue := interrupts
		interrupts = nil
		select {
		case id := <-queue:
			return emit(interruptFailureEvent(id, "response_already_ended", "The response ended before interruption was sent"))
		default:
			return nil
		}
	}
	currentID, sentInterrupt, pendingInterrupt := "", "", ""
	var terminal *Event
	var result Result
	var ackTimer *time.Timer
	var ackTimeout <-chan time.Time
	defer func() {
		if ackTimer != nil {
			ackTimer.Stop()
		}
	}()
	finish := func(reuse bool) (Result, error) {
		if err := emit(*terminal); err != nil {
			return result, err
		}
		keep, responseID = reuse, result.ResponseID
		return result, nil
	}
	missingAck := func() (Result, error) {
		if err := emit(interruptFailureEvent(pendingInterrupt, "interrupt_acknowledgement_missing", "The response ended without an interruption acknowledgement")); err != nil {
			return result, err
		}
		return finish(false)
	}

	received := 0
	for {
		var frame websocketFrame
		select {
		case id := <-interrupts:
			if currentID == "" || id != currentID || sentInterrupt != "" {
				if err := emit(interruptFailureEvent(id, "response_interrupt_unavailable", "The response cannot accept this interruption")); err != nil {
					return result, err
				}
				continue
			}
			writeCtx, stopWrite := context.WithTimeout(ctx, a.websocketWriteTimeout)
			err := connection.Write(writeCtx, websocket.MessageText, mustJSON(struct {
				Type       string `json:"type"`
				ResponseID string `json:"response_id"`
				Mode       string `json:"mode"`
			}{"response.interrupt", id, "discard_partial_items"}))
			stopWrite()
			if err != nil {
				return result, wrapContext(ctx, &Error{Code: ErrorCodeConnection, Message: "Could not send response interruption"})
			}
			sentInterrupt, pendingInterrupt = id, id
			continue
		case frame = <-lease.frames:
		case <-session.readerDone:
			// The unbuffered hand-off delivered every frame the reader read.
			if terminal != nil {
				return missingAck()
			}
			return result, &Error{Code: ErrorCodeStreamIncomplete, Message: "Upstream WebSocket closed before a terminal event"}
		case <-ctx.Done():
			return result, ctx.Err()
		case <-ackTimeout:
			return missingAck()
		case err := <-probeErrors:
			if terminal != nil {
				return missingAck()
			}
			return result, wrapContext(ctx, err)
		}
		data, err := frame.data, frame.err
		if err != nil {
			if terminal != nil {
				return missingAck()
			}
			if large && !answered && websocket.CloseStatus(err) == websocket.StatusMessageTooBig {
				return result, notAccepted("The provider refused the size of the message", previousID, httpFallback)
			}
			if websocket.CloseStatus(err) != -1 {
				err = &Error{Code: ErrorCodeStreamIncomplete, Message: "upstream WebSocket closed before a terminal event"}
			}
			return result, wrapContext(ctx, err)
		}
		if frame.kind != websocket.MessageText {
			return result, &Error{Code: ErrorCodeInvalidStream, Message: "Expected a text WebSocket event"}
		}
		answered = true
		if len(data) > maxSSEEventBytes {
			return result, &Error{Code: ErrorCodeInvalidStream, Message: "upstream WebSocket event exceeds bounded size"}
		}
		if received += len(data); received > maxStreamBytes {
			return result, streamTooLarge()
		}
		// conn.Read returns a fresh buffer per frame; events forward it without copying.
		header, err := decodeEventHeader(data)
		if err != nil {
			return result, err
		}
		eventType := header.Type
		if eventType == "" {
			return result, &Error{Code: ErrorCodeInvalidStream, Message: "upstream WebSocket event omitted its type"}
		}
		if eventType == "response.interrupt.accepted" || eventType == "response.interrupt.failed" {
			var ack struct {
				ResponseID *string `json:"response_id"`
			}
			if json.Unmarshal(data, &ack) != nil || ack.ResponseID == nil || pendingInterrupt == "" || *ack.ResponseID != pendingInterrupt {
				return result, &Error{Code: ErrorCodeInvalidStream, Message: "Unexpected response interruption acknowledgement"}
			}
			pendingInterrupt = ""
			if err := emit(Event{Type: eventType, Data: data}); err != nil {
				return result, err
			}
			if terminal != nil {
				return finish(true)
			}
			continue
		}
		if eventType == "error" || header.Error != nil {
			if terminal != nil {
				return missingAck()
			}
			var envelope struct {
				Status int `json:"status"`
			}
			_ = json.Unmarshal(data, &envelope)
			result, _ := rejectedResult(envelope.Status, data, target.Capabilities.Protocol)
			return result, responseEventError(data)
		}
		switch eventType {
		case "response.created", "response.in_progress":
			var announced struct {
				Response struct {
					ID string `json:"id"`
				} `json:"response"`
			}
			_ = json.Unmarshal(data, &announced)
			response := announced.Response
			if response.ID != "" && (response.ID == priorID || currentID != "" && response.ID != currentID) {
				return result, &Error{Code: ErrorCodeInvalidStream, Message: "Upstream event belongs to another response"}
			}
			if eventType == "response.created" {
				currentID = response.ID
			}
		case "response.completed", "response.failed", "response.incomplete":
			if terminal != nil {
				return result, &Error{Code: ErrorCodeInvalidStream, Message: "Upstream sent a second terminal response while awaiting interruption acknowledgement"}
			}
			terminalResult, err := terminalFromResponsesEvent(eventType, data, target.Capabilities.AllowMissingUsage)
			if err != nil {
				return terminalResult, err
			}
			// A terminal for another response must not settle this request.
			if terminalResult.ResponseID == priorID || currentID != "" && terminalResult.ResponseID != currentID {
				return result, &Error{Code: ErrorCodeInvalidStream, Message: "Upstream terminal belongs to another response"}
			}
			result = terminalResult
			if sentInterrupt != "" && result.ResponseID != sentInterrupt {
				return result, &Error{Code: ErrorCodeInvalidStream, Message: "Interruption terminal belongs to another response"}
			}
			if err := stopInterrupts(); err != nil {
				return result, err
			}
			terminal = &Event{Type: eventType, Data: data}
			if pendingInterrupt != "" {
				ackTimer = time.NewTimer(5 * time.Second)
				ackTimeout = ackTimer.C
				continue
			}
			return finish(true)
		}
		if err := emit(Event{Type: eventType, Data: data}); err != nil {
			return result, err
		}
	}
}

func interruptFailureEvent(responseID, code, message string) Event {
	return Event{Type: "response.interrupt.failed", Data: mustJSON(struct {
		Type       string            `json:"type"`
		ResponseID string            `json:"response_id"`
		Error      map[string]string `json:"error"`
	}{"response.interrupt.failed", responseID, map[string]string{"code": code, "message": message}})}
}

// websocketCreateFrame builds the response.create frame for req from the same
// single parse the HTTP passthrough body uses, re-assembling validated values
// verbatim.
func websocketCreateFrame(req responsesWireRequest, cap Capabilities) (json.RawMessage, error) {
	object, _, err := passthroughObject(req, cap)
	if err != nil {
		return nil, err
	}
	return websocketResponseCreate(object)
}

func websocketResponseCreate(object map[string]json.RawMessage) (json.RawMessage, error) {
	var background bool
	if raw, ok := object["background"]; ok && (json.Unmarshal(raw, &background) != nil || background) {
		return nil, &Error{Code: ErrorCodeUnsupportedCapability, Message: "Background Responses are not supported over WebSocket"}
	}
	delete(object, "background")
	delete(object, "stream")
	object["type"] = json.RawMessage(`"response.create"`)
	return wirejson.EncodeObject(object), nil
}
