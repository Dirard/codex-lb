package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/coder/websocket"

	"codex-lb/internal/application"
	"codex-lb/internal/domain"
)

// OpenAI Live session setup and sideband messages are JSON protocol payloads,
// rather than Responses payloads. Keep their limits independent from the
// larger generic operation response bound so a malformed provider cannot make
// the proxy retain an unbounded session envelope or event frame.
const (
	maxOpenAILiveJSONBytes  = 1 << 20
	maxOpenAILiveEventBytes = 1 << 20
)

// CreateOpenAILiveSession creates a GA OpenAI Live WebRTC session on an
// external model source. The returned session ID is read from the bounded
// upstream JSON envelope. The response itself is returned unchanged (apart
// from credential redaction) so the application can relay OpenAI's SDP answer
// and headers without teaching this adapter the public envelope shape.
func (a *Adapter) CreateOpenAILiveSession(ctx context.Context, target application.CodexOperationTarget, body []byte) (application.CodexOperationResult, string, error) {
	if target.Account.Kind != domain.AccountExternal {
		return application.CodexOperationResult{}, "", providerFailure("live_source_unavailable", 0, false)
	}
	if len(body) == 0 || len(body) > maxOpenAILiveJSONBytes || !json.Valid(body) {
		return application.CodexOperationResult{}, "", providerFailure("invalid_request", http.StatusBadRequest, false)
	}
	source, key, err := a.externalTarget(ctx, target.Account)
	if err != nil {
		return application.CodexOperationResult{}, "", err
	}
	if source.Kind != domain.ModelSourceOpenAICompatible || !source.Enabled || !(source.SupportsLive || source.ProviderConfig.Live) || strings.TrimSpace(key) == "" {
		return application.CodexOperationResult{}, "", providerFailure("live_source_unavailable", 0, false)
	}
	endpoint, err := openAILiveSessionsURL(source.BaseURL)
	if err != nil {
		return application.CodexOperationResult{}, "", providerFailure("invalid_upstream_endpoint", 0, false)
	}
	ctx, release, err := a.beginSource(ctx, source)
	if err != nil {
		return application.CodexOperationResult{}, "", err
	}
	defer release()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()

	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+key)
	headers.Set("Accept", "application/json")
	result, err := a.openAILiveHTTP(ctx, http.MethodPost, endpoint, body, headers, key)
	if err != nil {
		return result, "", err
	}
	if result.Status < 200 || result.Status >= 300 || result.Failed {
		return result, "", nil
	}
	sessionID, err := parseOpenAILiveSessionID(result.Body)
	if err != nil {
		return result, "", providerFailure("invalid_upstream_response", http.StatusBadGateway, true)
	}
	return result, sessionID, nil
}

// ObserveOpenAILiveSession attaches codex-lb's read-only sideband to an
// OpenAI Live session. Only bounded, valid JSON lifecycle events are delivered
// to observe. Unknown event types are ignored. session.closed terminates a
// successful observation, while a socket close before it remains an
// incomplete observation for the application to reconcile.
func (a *Adapter) ObserveOpenAILiveSession(ctx context.Context, target application.CodexOperationTarget, sessionID string, observe func([]byte)) error {
	if target.Account.Kind != domain.AccountExternal || !validOpenAILiveSessionID(sessionID) {
		return providerFailure("live_sideband_unavailable", http.StatusBadRequest, false)
	}
	source, key, err := a.externalTarget(ctx, target.Account)
	if err != nil {
		return err
	}
	if source.Kind != domain.ModelSourceOpenAICompatible || !source.Enabled || !(source.SupportsLive || source.ProviderConfig.Live) || strings.TrimSpace(key) == "" {
		return providerFailure("live_sideband_unavailable", 0, false)
	}
	endpoint, err := openAILiveAttachURL(source.BaseURL, sessionID)
	if err != nil {
		return providerFailure("invalid_upstream_endpoint", 0, false)
	}
	headers := http.Header{}
	headers.Set("Authorization", "Bearer "+key)
	upstream, response, err := websocket.Dial(ctx, endpoint, &websocket.DialOptions{HTTPClient: a.config.HTTPClient, HTTPHeader: headers})
	if err != nil {
		status := http.StatusBadGateway
		if response != nil {
			status = response.StatusCode
			if response.Body != nil {
				_ = response.Body.Close()
			}
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return err
		}
		return providerFailure("live_sideband_unavailable", status, true)
	}
	defer upstream.CloseNow()
	upstream.SetReadLimit(maxOpenAILiveEventBytes)

	for {
		messageType, reader, err := upstream.Reader(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if websocket.CloseStatus(err) == websocket.StatusMessageTooBig {
				return providerFailure("live_event_too_large", http.StatusBadGateway, true)
			}
			return providerFailure("live_sideband_incomplete", http.StatusBadGateway, true)
		}
		if messageType != websocket.MessageText {
			continue
		}
		data, err := io.ReadAll(io.LimitReader(reader, maxOpenAILiveEventBytes+1))
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if websocket.CloseStatus(err) == websocket.StatusMessageTooBig {
				return providerFailure("live_event_too_large", http.StatusBadGateway, true)
			}
			return providerFailure("live_sideband_incomplete", http.StatusBadGateway, true)
		}
		if len(data) > maxOpenAILiveEventBytes {
			return providerFailure("live_event_too_large", http.StatusBadGateway, true)
		}
		eventType, valid := openAILiveLifecycleEvent(data)
		if !valid {
			return providerFailure("live_event_invalid", http.StatusBadGateway, true)
		}
		if eventType != "session.usage.updated" && eventType != "session.closed" {
			continue
		}
		if observe != nil {
			observe(append([]byte(nil), data...))
		}
		if eventType == "session.closed" {
			return nil
		}
	}
}

// openAILiveSessionsURL normalizes https://api.openai.com and
// https://api.openai.com/v1 forms while preserving a configured path prefix.
func openAILiveSessionsURL(base string) (string, error) {
	parsed, err := url.Parse(strings.TrimSpace(base))
	if err != nil || parsed.Host == "" || parsed.Scheme != "https" || parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return "", errors.New("invalid OpenAI Live base URL")
	}
	path := strings.TrimRight(parsed.Path, "/")
	if !strings.HasSuffix(path, "/v1") {
		path += "/v1"
	}
	parsed.Path = path + "/live/sessions"
	parsed.RawPath = ""
	return parsed.String(), nil
}

func openAILiveAttachURL(base, sessionID string) (string, error) {
	sessions, err := openAILiveSessionsURL(base)
	if err != nil {
		return "", err
	}
	parsed, err := url.Parse(sessions)
	if err != nil {
		return "", err
	}
	parsed.Path += "/" + url.PathEscape(sessionID) + "/attach"
	if parsed.Scheme == "https" {
		parsed.Scheme = "wss"
	} else {
		parsed.Scheme = "ws"
	}
	return parsed.String(), nil
}

func (a *Adapter) openAILiveHTTP(ctx context.Context, method, endpoint string, body []byte, headers http.Header, credential string) (application.CodexOperationResult, error) {
	request, err := http.NewRequestWithContext(ctx, method, endpoint, bytes.NewReader(body))
	if err != nil {
		return application.CodexOperationResult{}, providerFailure("invalid_upstream_endpoint", 0, false)
	}
	request.Header = headers.Clone()
	request.Header.Set("Content-Type", "application/json")
	response, err := a.config.HTTPClient.Do(request)
	if err != nil {
		if ctx.Err() != nil || errors.Is(err, context.Canceled) {
			return application.CodexOperationResult{}, err
		}
		return application.CodexOperationResult{}, providerFailure("upstream_unavailable", http.StatusBadGateway, true)
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(io.LimitReader(response.Body, maxOpenAILiveJSONBytes+1))
	if err != nil {
		return application.CodexOperationResult{}, providerFailure("upstream_unavailable", http.StatusBadGateway, true)
	}
	if len(payload) > maxOpenAILiveJSONBytes {
		return application.CodexOperationResult{}, providerFailure("upstream_response_too_large", http.StatusBadGateway, true)
	}
	payload = redactCredential(payload, credential)
	result := application.CodexOperationResult{
		Status: response.StatusCode, Body: payload, ContentType: response.Header.Get("Content-Type"),
		Headers: forwardedOpenAILiveHeaders(response.Header),
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		result.Failed = true
		result.ErrorCode = upstreamHTTPCode(response.StatusCode, payload)
	}
	return result, nil
}

func forwardedOpenAILiveHeaders(headers http.Header) map[string][]string {
	forwarded := make(map[string][]string)
	for _, name := range []string{
		"Cache-Control", "ETag", "Last-Modified", "Location", "Openai-Processing-Ms", "Request-Id", "X-Request-Id",
	} {
		if values := headers.Values(name); len(values) != 0 {
			forwarded[name] = append([]string(nil), values...)
		}
	}
	return forwarded
}

func parseOpenAILiveSessionID(body []byte) (string, error) {
	var payload struct {
		ID      string `json:"id"`
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}
	if len(body) == 0 || json.Unmarshal(body, &payload) != nil {
		return "", errors.New("invalid OpenAI Live session envelope")
	}
	if payload.Session.ID != "" {
		payload.ID = payload.Session.ID
	}
	if !validOpenAILiveSessionID(payload.ID) {
		return "", errors.New("invalid OpenAI Live session envelope")
	}
	return payload.ID, nil
}

func validOpenAILiveSessionID(id string) bool {
	if id == "" || id == "." || id == ".." || len(id) > 256 || strings.TrimSpace(id) != id || strings.ContainsAny(id, "/\\") || strings.IndexFunc(id, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
		return false
	}
	return true
}

func openAILiveLifecycleEvent(data []byte) (string, bool) {
	if len(data) == 0 || !json.Valid(data) {
		return "", false
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(data, &object) != nil || object == nil {
		return "", false
	}
	var eventType string
	if raw, ok := object["type"]; !ok || json.Unmarshal(raw, &eventType) != nil || strings.TrimSpace(eventType) == "" {
		return "", false
	}
	return eventType, true
}
