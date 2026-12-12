package application

import (
	"bytes"
	"encoding/json"
	"slices"

	"codex-lb/internal/domain"
)

func reasoningEffortNotAllowed() error {
	return &ProxyError{Code: "reasoning_effort_not_allowed", Status: 403, Message: "This key does not allow the requested reasoning effort"}
}

// Keep the original effort until routing. An earlier update can require the
// subscription alias even if a later one changes the effective effort.
func (request *responseRequest) checkReasoningEffort(key domain.APIKey, effort string) error {
	allowed := key.AllowedReasoningEfforts
	if allowed != nil && effort != "" && !slices.Contains(allowed, effort) {
		if effort != "disabled" || !domain.SupportsPersistentReasoning(request.Model) || !slices.Contains(allowed, "persistent") {
			return reasoningEffortNotAllowed()
		}
		request.NeedsPersistent = true
	}
	request.ReasoningEffort = effort
	return nil
}

// Only the subscription interprets Codex's disabled as Persistent.
func (request *responseRequest) resolveReasoningEffort(kind domain.AccountKind) error {
	if kind != domain.AccountChatGPT || !domain.SupportsPersistentReasoning(request.Model) {
		if request.NeedsPersistent {
			return reasoningEffortNotAllowed()
		}
		return nil
	}
	if request.ReasoningEffort == "disabled" {
		request.ReasoningEffort = "persistent"
	}
	return nil
}

// Codex can pin the initial effort and append changes to the input history.
func (request *responseRequest) applyReasoningUpdates(key domain.APIKey) error {
	changed := false
	for index, raw := range request.Input {
		if !bytes.Contains(raw, []byte("configuration_update")) && !bytes.Contains(raw, unicodeEscape) {
			continue
		}
		var item map[string]json.RawMessage
		var kind string
		if json.Unmarshal(raw, &item) != nil || json.Unmarshal(item["type"], &kind) != nil || kind != "configuration_update" {
			continue
		}
		var reasoning map[string]json.RawMessage
		var effort string
		if json.Unmarshal(item["reasoning"], &reasoning) != nil || json.Unmarshal(reasoning["effort"], &effort) != nil || effort == "" {
			return &ProxyError{Code: "invalid_request", Status: 400, Message: "Invalid configuration_update reasoning effort", Param: "input"}
		}
		if key.EnforcedReasoningEffort != nil {
			effort = *key.EnforcedReasoningEffort
			reasoning["effort"] = jsonString(effort)
			item["reasoning"], _ = json.Marshal(reasoning)
			request.Input[index], _ = json.Marshal(item)
			changed = true
		}
		if err := request.checkReasoningEffort(key, effort); err != nil {
			return err
		}
	}
	if changed {
		request.Object["input"], _ = json.Marshal(request.Input)
		request.WireClean = false
	}
	return nil
}
