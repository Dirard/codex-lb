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

// withoutCachedWebSearch leaves out web_search tools that forbid live access.
// Codex declares one in every request by default, so a source without a cached
// search must not refuse the whole request for it, nor search the live web.
// A request that insists on the search is refused.
func withoutCachedWebSearch(body json.RawMessage) (json.RawMessage, error) {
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
		if json.Unmarshal(raw, &tool) == nil && tool.Type == hostedWebSearch && tool.Live != nil && !*tool.Live {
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
