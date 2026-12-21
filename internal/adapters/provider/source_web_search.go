package provider

import (
	"bytes"
	"encoding/json"
	"net/http"

	"codex-lb/internal/adapters/upstream"
	"codex-lb/internal/adapters/wirejson"
)

// hostedWebSearch is the tool type of a provider's own web search.
const hostedWebSearch = "web_search"

// withoutDeclaredWebSearch leaves out the web_search tool that Codex declares
// in every request, cached or, with full access, live. A source that cannot
// search must not refuse the whole request for it. keepLive is for a source
// that searches only the live web. A request that insists on the search is
// refused.
func withoutDeclaredWebSearch(body json.RawMessage, keepLive bool) (json.RawMessage, error) {
	if !bytes.Contains(body, []byte(`"external_web_access"`)) {
		return body, nil
	}
	var object map[string]json.RawMessage
	var tools []json.RawMessage
	if json.Unmarshal(body, &object) != nil || json.Unmarshal(object["tools"], &tools) != nil {
		return body, nil // The request decoder answers for itself.
	}
	kept := make([]json.RawMessage, 0, len(tools))
	for _, raw := range tools {
		var tool struct {
			Type string `json:"type"`
			Live *bool  `json:"external_web_access"`
		}
		if json.Unmarshal(raw, &tool) == nil && tool.Type == hostedWebSearch && tool.Live != nil && (!keepLive || !*tool.Live) {
			continue
		}
		kept = append(kept, raw)
	}
	if len(kept) == len(tools) {
		return body, nil
	}
	var choice struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(object["tool_choice"], &choice) == nil && choice.Type == hostedWebSearch {
		return nil, providerFailure(upstream.ErrorCodeUnsupportedCapability, http.StatusBadRequest, false)
	}
	object["tools"] = encodeRawArray(kept)
	return wirejson.EncodeObject(object), nil
}

// withoutIdleReasoning leaves out a reasoning object of a model without
// reasoning. An effort was refused before; Codex sends the object in every
// request, also without one.
func withoutIdleReasoning(body json.RawMessage) json.RawMessage {
	if !bytes.Contains(body, []byte(`"reasoning"`)) {
		return body
	}
	var object, reasoning map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil || json.Unmarshal(object["reasoning"], &reasoning) != nil || reasoning == nil {
		return body // The request decoder answers for itself.
	}
	delete(object, "reasoning")
	return wirejson.EncodeObject(object)
}
