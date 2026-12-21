package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"codex-lb/internal/adapters/upstream"
	"codex-lb/internal/adapters/wirejson"
	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

var codexCompatibilityMetadataHeaders = [...]string{
	"x-codex-turn-metadata", "x-openai-subagent", "x-codex-parent-thread-id", "x-codex-window-id",
}

func (a *Adapter) callChatGPT(ctx context.Context, target *upstream.Target, body json.RawMessage, clientStream, trustedLite bool, emit func(application.ResponseEvent) error, firstUpstreamEvent func()) (application.ResponseResult, error) {
	started := time.Now()
	send := func() (application.ResponseResult, error) {
		normalized, err := a.chatGPTWireBody(target, body, trustedLite)
		if err != nil {
			return application.ResponseResult{}, err
		}
		consume := emit
		var output responseOutput
		if !clientStream {
			consume = func(event application.ResponseEvent) error {
				if event.Type != "response.output_item.done" {
					return nil
				}
				var item struct {
					Index *int            `json:"output_index"`
					Item  json.RawMessage `json:"item"`
				}
				if json.Unmarshal(event.Data, &item) != nil {
					return providerFailure("invalid_upstream_response", 502, true)
				}
				return output.add(item.Index, item.Item)
			}
		}
		result, err := a.call(ctx, *target, normalized, true, consume, firstUpstreamEvent)
		if result.Failed && result.ErrorCode == "audio_too_large" {
			return result, chatGPTAudioLimit(err, result.Response)
		}
		if err == nil && !result.Failed && !clientStream {
			result.Response, err = output.fill(result.Response)
		}
		if err != nil || result.Failed {
			err = chatGPTAudioRefusal(err, result.Response)
		}
		return result, err
	}
	result, callErr := send()
	var failure *application.ProviderFailure
	uncharged := !result.UsageKnown && !result.UsageReported || result.UsageKnown && result.Usage.InputTokens == 0 && result.Usage.OutputTokens == 0
	if target.AllowHTTPFallback && target.Capabilities.StreamTransport == upstream.TransportWebSocket && !target.RequiredCapability &&
		!result.OutputObserved && uncharged && errors.As(callErr, &failure) && failure.WebSocketHTTPFallback && !failure.QuotaRefused && failure.Status != 401 {
		// Keep the effective HTTP mode for any later same-owner auth refresh.
		target.AllowHTTPFallback = false
		target.Capabilities.StreamTransport = upstream.TransportHTTP
		beforeHTTP := time.Since(started).Milliseconds()
		httpResult, httpErr := send()
		httpResult.ConnectLatencyMS += result.ConnectLatencyMS
		if httpResult.FirstEventMS > 0 {
			httpResult.FirstEventMS += beforeHTTP
		}
		return httpResult, httpErr
	}
	return result, callErr
}

// Codex uses the exact message to decide whether it may trim older recordings.
func chatGPTAudioLimit(err error, body json.RawMessage) error {
	if err == nil {
		// A response.failed terminal has no transport error or proof of zero usage.
		err = providerFailure("audio_too_large", 400, true)
	}
	var failure *application.ProviderFailure
	if !errors.As(err, &failure) || failure.Code != "audio_too_large" {
		return err
	}
	if failure.Status != 0 && failure.Status != 400 && failure.Status != 422 {
		return err
	}
	var envelope struct {
		Error struct{ Type, Code, Param, Message string }
	}
	if json.Unmarshal(body, &envelope) != nil {
		return err
	}
	detail := envelope.Error
	if detail.Code != failure.Code || (detail.Type != "" && detail.Type != "invalid_request_error") || (detail.Param != "" && detail.Param != "input") {
		return err
	}
	switch message := strings.TrimSpace(detail.Message); message {
	case "The combined audio input is too large.", "The audio input is too large.", "The audio input is too long.":
		// Keep the original failure for settlement, including uncertain in-stream usage.
		return errors.Join(err, &application.ProxyError{Status: 400, Code: failure.Code, Param: "input", Message: message})
	}
	return err
}

const audioRefusalMessage = "Audio input is not supported by this model."

// chatGPTAudioRefusal recognizes the exact refusal of audio input by one
// account (specs/audio-capable-routing.md R1). The catalog advertises audio for
// such accounts too. Other errors are returned unchanged.
func chatGPTAudioRefusal(err error, body json.RawMessage) error {
	var failure *application.ProviderFailure
	if err != nil && (!errors.As(err, &failure) || failure.Code != "invalid_value" ||
		failure.Status != 0 && failure.Status != 400 && failure.Status != 422) {
		return err
	}
	var envelope struct {
		Error struct{ Type, Code, Param, Message string }
	}
	if json.Unmarshal(body, &envelope) != nil {
		return err
	}
	detail := envelope.Error
	if detail.Code != "invalid_value" || detail.Type != "" && detail.Type != "invalid_request_error" ||
		detail.Param != "" && detail.Param != "input" || strings.TrimSpace(detail.Message) != audioRefusalMessage {
		return err
	}
	return errors.Join(
		&application.ProviderFailure{Code: application.AudioUnsupportedCode, Status: 400, Dispatched: true, AudioRefused: true},
		&application.ProxyError{Status: 400, Code: detail.Code, Param: "input", Message: audioRefusalMessage})
}

func (a *Adapter) chatGPTWireBody(target *upstream.Target, body json.RawMessage, trustedLite bool) (json.RawMessage, error) {
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil || object == nil {
		return nil, providerFailure("invalid_response_request", 400, false)
	}
	// Subscription Codex is a stateless, streaming endpoint. Public non-streaming
	// clients receive the completed response collected from that same stream.
	object["store"] = json.RawMessage("false")
	object["stream"] = json.RawMessage("true")
	// The private subscription API rejects the public Responses output cap.
	delete(object, "max_output_tokens")
	a.normalizeChatGPTReasoning(object)
	if _, ok := object["instructions"]; !ok {
		object["instructions"] = json.RawMessage(`""`)
	}
	// Decode input only when it is a string; an item array can be megabytes.
	var text string
	if input := bytes.TrimSpace(object["input"]); len(input) != 0 && input[0] == '"' && json.Unmarshal(input, &text) == nil {
		object["input"], _ = json.Marshal([]struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}{{"user", text}})
	}
	websocket := target.Capabilities.StreamTransport == upstream.TransportWebSocket
	if target.SSEToWebSocket && string(object["generate"]) == "true" {
		delete(object, "generate")
	}
	lite, err := application.NormalizeCodexResponsesLite(object, websocket, trustedLite)
	if err != nil {
		return nil, err
	}
	target.Headers.Del(application.ResponsesLiteHeader)
	if lite {
		// Lite requires an explicit false even when compaction rebuilt the request.
		object["parallel_tool_calls"] = json.RawMessage("false")
	}
	if lite && !websocket {
		target.Headers.Set(application.ResponsesLiteHeader, "true")
	}
	if websocket {
		metadata := make(map[string]json.RawMessage)
		if raw := object["client_metadata"]; len(raw) > 0 {
			// NormalizeCodexResponsesLite has already validated the metadata object.
			if err := json.Unmarshal(raw, &metadata); err != nil {
				return nil, providerFailure("invalid_response_request", 400, false)
			}
		}
		if metadata == nil {
			metadata = make(map[string]json.RawMessage)
		}
		for _, name := range codexCompatibilityMetadataHeaders {
			if _, present := metadata[name]; !present && strings.TrimSpace(target.Headers.Get(name)) != "" {
				metadata[name], _ = json.Marshal(target.Headers.Get(name))
			}
		}
		if len(metadata) != 0 {
			object["client_metadata"], _ = json.Marshal(metadata)
		}
	}
	// Values came from json.Unmarshal or json.Marshal; re-assemble them verbatim.
	return wirejson.EncodeObject(object), nil
}

// normalizeChatGPTReasoning applies subscription aliases only after account selection.
func (a *Adapter) normalizeChatGPTReasoning(object map[string]json.RawMessage) {
	var model string
	_ = json.Unmarshal(object["model"], &model)
	flat := object["reasoning_effort"]
	if flat == nil {
		flat = object["reasoningEffort"]
	}
	if flat != nil && domain.SupportsPersistentReasoning(model) {
		// Nested Responses settings, including a key override, take precedence.
		reasoning := map[string]json.RawMessage{"effort": flat}
		if raw := object["reasoning"]; len(raw) > 0 && string(raw) != "null" {
			_ = json.Unmarshal(raw, &reasoning)
		}
		object["reasoning"] = wirejson.EncodeObject(reasoning)
		delete(object, "reasoning_effort")
		delete(object, "reasoningEffort")
	}
	a.normalizeChatGPTEffort(object, model)
	if !domain.SupportsPersistentReasoning(model) || !bytes.Contains(object["input"], []byte("configuration_update")) && !bytes.Contains(object["input"], []byte(`\u`)) {
		return
	}
	var input []json.RawMessage
	if json.Unmarshal(object["input"], &input) != nil {
		return
	}
	changed := false
	for i, raw := range input {
		if !bytes.Contains(raw, []byte("configuration_update")) && !bytes.Contains(raw, []byte(`\u`)) {
			continue
		}
		var item map[string]json.RawMessage
		var kind string
		if json.Unmarshal(raw, &item) != nil || json.Unmarshal(item["type"], &kind) != nil || kind != "configuration_update" {
			continue
		}
		before := item["reasoning"]
		a.normalizeChatGPTEffort(item, model)
		if !bytes.Equal(before, item["reasoning"]) {
			input[i] = wirejson.EncodeObject(item)
			changed = true
		}
	}
	if changed {
		object["input"], _ = json.Marshal(input)
	}
}

func (a *Adapter) normalizeChatGPTEffort(object map[string]json.RawMessage, model string) {
	upstream.NormalizeWireReasoning(object)
	var reasoning map[string]json.RawMessage
	var effort string
	if json.Unmarshal(object["reasoning"], &reasoning) != nil || json.Unmarshal(reasoning["effort"], &effort) != nil {
		return
	}
	switch {
	case effort == "persistent" && domain.SupportsPersistentReasoning(model):
		effort = "disabled"
	case strings.EqualFold(strings.TrimSpace(effort), "minimal"):
		effort = "low"
		if a.config.ChatGPTReasoningFallback != nil {
			effort = upstream.WireReasoningEffort(a.config.ChatGPTReasoningFallback(model))
		}
	default:
		return
	}
	reasoning["effort"], _ = json.Marshal(effort)
	object["reasoning"], _ = json.Marshal(reasoning)
}
