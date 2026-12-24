package application

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"sync"

	"codex-lb/internal/domain"
)

// webSocketHistoryThreshold is the size from which a complete generation may
// move to HTTP. Every ChatGPT server takes a WebSocket message up to it.
const webSocketHistoryThreshold = 14 << 20

// webSocketMessageLimit is the largest message that ChatGPT takes over a
// WebSocket now, as far as the provider knows.
func (p *Proxy) webSocketMessageLimit() int {
	if provider, ok := p.provider.(interface{ WebSocketMessageLimit() int }); ok {
		return provider.WebSocketMessageLimit()
	}
	return webSocketHistoryThreshold
}

// Bound the process-local index by the continuation store's record limit.
// Only hashes of already authorized owners are retained, never request bodies.
type statelessResponses struct {
	mu    sync.Mutex
	ids   map[[32]byte]bool
	order [][32]byte
	next  int
}

func statelessID(owner domain.Continuation) [32]byte {
	raw, _ := json.Marshal([]any{owner.KeyID, owner.AccountID, owner.AccountGeneration, owner.RouteRevision, owner.ResponseID, owner.CreatedAt.UnixMilli()})
	return sha256.Sum256(raw)
}

func (s *statelessResponses) contains(owner domain.Continuation) bool {
	id := statelessID(owner)
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ids[id]
}

func (s *statelessResponses) remember(owner domain.Continuation, limit int) {
	id := statelessID(owner)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ids == nil {
		s.ids = make(map[[32]byte]bool)
	}
	if s.ids[id] {
		return
	}
	if len(s.order) < limit {
		s.order = append(s.order, id)
	} else {
		delete(s.ids, s.order[s.next])
		s.order[s.next] = id
		s.next = (s.next + 1) % limit
	}
	s.ids[id] = true
}

// WebSocketUploadHint lets Codex choose HTTP before uploading a large history.
// The actual request still runs through the normal authorization and routing checks.
func (p *Proxy) WebSocketUploadHint(ctx context.Context, options ResponseOptions) int {
	if !options.NativeCodexClient || options.SessionID == "" && options.ThreadID == "" || len(options.CapabilityHeaderValues) != 0 {
		return 0
	}
	settings, err := p.store.LoadSettings(ctx)
	if err != nil || settings.UpstreamStreamTransport == "websocket" {
		return 0
	}
	aliases := capabilityAliases(CapabilitySignalRequest{
		SessionID: options.SessionID, ThreadID: options.ThreadID, TurnState: options.TurnState,
		ParentTaskIDs: options.ParentTaskIDs, WindowIDs: options.WindowIDs,
	}, nil, nil)
	required, err := p.store.IsCapabilityRequired(ctx, domain.TrustedCyberCapability, options.KeyID, aliases)
	if err != nil || required {
		return 0
	}
	return p.webSocketMessageLimit()
}

// requiresCapability reports a conversation that only accounts with a special
// authorization may serve.
func (p *Proxy) requiresCapability(ctx context.Context, keyID string, identity conversationIdentity, previous string) (bool, error) {
	aliases := capabilityAliases(CapabilitySignalRequest{SessionID: identity.SessionID, ThreadID: identity.ThreadID, TurnState: identity.TurnState, PreviousResponseIDs: []string{previous}}, nil, nil)
	required, err := p.store.IsCapabilityRequired(ctx, domain.TrustedCyberCapability, keyID, aliases)
	if err != nil {
		return false, capabilityUnavailable()
	}
	return required, nil
}

// NativeCodexClient recognizes transport intent, never authentication or scope.
func NativeCodexClient(userAgent, originator string) bool {
	userAgent = strings.ToLower(strings.TrimSpace(userAgent))
	for _, prefix := range []string{"codex_cli_rs", "codex-tui", "codex_exec", "codex_sdk_ts", "codex_vscode", "codex desktop", "codex "} {
		if strings.HasPrefix(userAgent, prefix) {
			return true
		}
	}
	switch strings.TrimSpace(originator) {
	case "Codex Desktop", "codex_atlas", "codex_chatgpt_desktop", "codex_cli_rs", "codex_exec", "codex_sdk_ts", "codex_vscode":
		return true
	}
	return false
}

// httpCanServe reports a generation that stateless HTTP can run as well, once
// it carries its complete conversation.
func httpCanServe(options ResponseOptions, request responseRequest, settings domain.RuntimeSettings) bool {
	generate := request.Object["generate"]
	return settings.UpstreamStreamTransport != "websocket" && !request.FilePinned && (generate == nil || string(generate) == "true") &&
		(options.CapabilityRoute == nil || !options.CapabilityRoute.RequireSecurityWorkAuthorized)
}

// webSocketUnlessTooLarge sends only large self-contained generations over
// HTTP. A response over HTTP cannot be continued: a WebSocket client sends its
// history every turn.
func webSocketUnlessTooLarge(options ResponseOptions, request responseRequest, settings domain.RuntimeSettings, wire json.RawMessage, hydrated bool, limit int) (websocket, allowHTTPFallback bool) {
	size := max(options.WebSocketMessageBytes, len(wire))
	if size > min(limit, webSocketHistoryThreshold) && (request.Previous == "" || hydrated) && httpCanServe(options, request, settings) {
		return size <= limit, size <= limit
	}
	return true, false
}

// responseTransport resolves explicit/client/catalog intent before dispatch.
// The second result permits one HTTP attempt after proof that the provider did
// not receive the generation over WebSocket. limit is webSocketMessageLimit.
func responseTransport(options ResponseOptions, request responseRequest, settings domain.RuntimeSettings, key domain.APIKey, account domain.Account, wire json.RawMessage, hydrated bool, limit int) (websocket, allowHTTPFallback bool) {
	if options.Transport == CapabilityTransportWebSocket {
		if account.Kind != domain.AccountChatGPT {
			return settings.UpstreamStreamTransport == "websocket", false
		}
		return webSocketUnlessTooLarge(options, request, settings, wire, hydrated, limit)
	}
	switch settings.UpstreamStreamTransport {
	case "http":
		return false, false
	case "websocket":
		return true, false
	}
	if account.Kind != domain.AccountChatGPT {
		return false, false
	}
	policy := settings.HTTPTransportPolicy
	if key.TransportPolicyOverride != nil {
		policy = *key.TransportPolicyOverride
	}
	// Audio continuations need the same subscription WebSocket path as direct
	// Codex even when a stale model catalog has no websocket preference yet.
	// Explicit HTTP and pinned policies remain authoritative.
	if request.RequiresAudio && policy != "always_http" && policy != "pinned" {
		return webSocketUnlessTooLarge(options, request, settings, wire, hydrated, limit)
	}
	if options.NativeCodexClient || !(request.PreferWebsockets || options.NativeTransportHint) {
		return false, false
	}
	switch policy {
	case "always_http", "pinned":
		return false, false
	case "always_websocket":
	default: // Validated smart/default policy; derived locality is not a wire signal.
		if request.RequiresAudio {
			return true, false
		}
		cache, _ := explicitPromptCacheKey(request.Object)
		sticky := !hydrated && request.Previous != "" || cache != "" || options.SessionID != "" || options.ThreadID != "" || options.TurnState != ""
		if !sticky {
			return false, false
		}
	}
	if autoTransportRequiresHTTP(wire) {
		return false, false
	}
	return true, true
}

func autoTransportRequiresHTTP(wire json.RawMessage) bool {
	if len(wire) > webSocketHistoryThreshold {
		return true
	}
	if !mayContainMarker(wire, imageMarkers) && json.Valid(wire) {
		return false
	}
	return transportRequiresHTTPDecoded(wire)
}

// transportRequiresHTTPDecoded is the exact image walk the prefilter must agree with.
func transportRequiresHTTPDecoded(wire json.RawMessage) bool {
	var value any
	decoder := json.NewDecoder(bytes.NewReader(wire))
	decoder.UseNumber()
	if decoder.Decode(&value) != nil {
		return true // Validation belongs to the existing request boundary.
	}
	return transportContainsImage(value)
}

func transportContainsImage(value any) bool {
	switch value := value.(type) {
	case map[string]any:
		kind, _ := value["type"].(string)
		if kind == "input_image" || kind == "image_url" || kind == "image_generation" {
			return true
		}
		for _, child := range value {
			if transportContainsImage(child) {
				return true
			}
		}
	case []any:
		for _, child := range value {
			if transportContainsImage(child) {
				return true
			}
		}
	}
	return false
}
