package application

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
)

const maxReplayBytes = 8 << 20

var (
	errAccountBound     = errors.New("it refers to files or state of its account")
	errOpaqueRequest    = errors.New("it contains items or settings that cannot be replayed")
	errIncompleteReplay = errors.New("its complete history is not known")
)

const defaultOutputTokenEstimate = 2048

type ProxyError struct {
	Code    string
	Status  int
	Message string
	Param   string
}

func (e *ProxyError) Error() string { return e.Message }

type responseRequest struct {
	Object          map[string]json.RawMessage
	Wire            json.RawMessage
	WireClean       bool
	Model           string
	ModelEnforced   bool
	Previous        string
	Tier            string
	TierEnforced    bool
	ReasoningEffort string
	NeedsPersistent bool
	Stream          bool
	MaxOutput       int64
	Input           []json.RawMessage
	DeferredInput   bool
	RequiresAudio   bool
	// Omitted are the recordings this turn replaced by a note (R12).
	Omitted []recordingSum
	// SkipAudioRefusers leaves no account rather than one known to refuse audio.
	SkipAudioRefusers bool
	// Holder is the account that holds the conversation of a moved turn: it
	// takes the turn back with the rights of an owner.
	Holder            string
	FilePinned        bool
	CompactionTrigger bool
	// ImageGeneration selects among subscription accounts without model-catalog
	// filtering: image models are not catalog models.
	ImageGeneration   bool
	PreserveReasoning bool
	ResponsesLite     bool
	PreferWebsockets  bool
}

func (request *responseRequest) loadInput() error {
	if !request.DeferredInput {
		return nil
	}
	input, err := responseInput(request.Object["input"])
	if err != nil {
		return &ProxyError{Code: "invalid_request", Status: 400, Message: "Invalid Responses request"}
	}
	request.Input, request.DeferredInput = input, false
	// Audio already found in the stored history still counts.
	request.RequiresAudio = request.RequiresAudio || containsAudioInput(input)
	return nil
}

func parseResponse(body json.RawMessage, key domain.APIKey, settings domain.RuntimeSettings, codex bool) (responseRequest, error) {
	var request responseRequest
	bad := &ProxyError{Code: "invalid_request", Status: 400, Message: "Invalid Responses request"}
	var err error
	request.Object, request.WireClean, err = decodeResponseObject(body)
	if err != nil {
		return request, bad
	}
	request.Wire = body
	if raw, ok := request.Object["model"]; !ok || json.Unmarshal(raw, &request.Model) != nil || request.Model == "" || len(request.Model) > 256 {
		return request, bad
	}
	if key.EnforcedModel != nil && (!codex || key.ApplyToCodexModel) {
		request.ModelEnforced = true
		request.Model = *key.EnforcedModel
		request.Object["model"] = jsonString(request.Model)
		request.WireClean = false
	}
	if len(key.AllowedModels) > 0 && !modelAllowed(key.AllowedModels, request.Model) {
		return request, &ProxyError{Code: "model_not_allowed", Status: 403, Message: "This key does not allow the requested model"}
	}
	for name, dst := range map[string]*string{"previous_response_id": &request.Previous, "service_tier": &request.Tier} {
		if raw, ok := request.Object[name]; ok && string(raw) != "null" && json.Unmarshal(raw, dst) != nil {
			return request, bad
		}
	}
	if raw, ok := request.Object["stream"]; ok && json.Unmarshal(raw, &request.Stream) != nil {
		return request, bad
	}
	request.MaxOutput = defaultOutputTokenEstimate
	if raw, ok := request.Object["max_output_tokens"]; ok && (json.Unmarshal(raw, &request.MaxOutput) != nil || request.MaxOutput <= 0 || request.MaxOutput > 10_000_000) {
		return request, bad
	}
	if key.EnforcedServiceTier != nil {
		request.TierEnforced = true
		request.Tier = *key.EnforcedServiceTier
		request.Object["service_tier"] = jsonString(request.Tier)
		request.WireClean = false
	}
	if settings.ProhibitFastMode && isFastTier(request.Tier) {
		request.Tier = "default"
		request.Object["service_tier"] = jsonString(request.Tier)
		request.WireClean = false
	}
	var reasoning map[string]json.RawMessage
	if raw, ok := request.Object["reasoning"]; ok && string(raw) != "null" {
		if json.Unmarshal(raw, &reasoning) != nil || reasoning == nil {
			return request, bad
		}
	}
	var effort string
	if raw, ok := reasoning["effort"]; ok && json.Unmarshal(raw, &effort) != nil {
		return request, bad
	}
	if key.EnforcedReasoningEffort != nil {
		if reasoning == nil {
			reasoning = make(map[string]json.RawMessage)
		}
		effort = *key.EnforcedReasoningEffort
		reasoning["effort"] = jsonString(effort)
		request.Object["reasoning"], _ = json.Marshal(reasoning)
		request.WireClean = false
	}
	if err := request.checkReasoningEffort(key, effort); err != nil {
		return request, err
	}
	// Translated Chat requests can still carry flat provider fields at this point.
	if domain.SupportsPersistentReasoning(request.Model) && (request.Object["reasoning_effort"] != nil || request.Object["reasoningEffort"] != nil || request.Object["thinking"] != nil) {
		if err := applyNativeReasoningAliases(request.Object, &request, key); err != nil {
			return request, err
		}
	}
	// Provider-side conversation state lives on one account; local history is
	// not the whole conversation, so the request is account-bound like a file.
	conversationBound := providerConversationBound(request.Object["conversation"])
	rawInput := request.Object["input"]
	if len(rawInput) != 0 && rawInput[0] == '"' {
		var text string
		if json.Unmarshal(rawInput, &text) != nil {
			return request, bad
		}
		// Scalar text is a user message, never a structured compact/Lite item.
		request.FilePinned = conversationBound || fileHandle(text)
		request.DeferredInput = true
		return request, nil
	}
	input, err := responseInput(request.Object["input"])
	if err != nil {
		return request, bad
	}
	request.Input = input
	request.RequiresAudio = containsAudioInput(input)
	if domain.SupportsPersistentReasoning(request.Model) {
		if err := request.applyReasoningUpdates(key); err != nil {
			return request, err
		}
	}
	request.FilePinned = conversationBound || accountBoundItems(input)
	triggerSeen, err := validateCompactTrigger(input)
	if err != nil {
		return request, err
	}
	request.CompactionTrigger = triggerSeen && codex
	request.ResponsesLite = inputUsesResponsesLite(input)
	request.Input, request.DeferredInput = nil, true
	return request, nil
}

func containsAudioInput(items []json.RawMessage) bool {
	for _, item := range items {
		if jsonContainsType(item, "input_audio") {
			return true
		}
	}
	return false
}

func jsonContainsType(raw json.RawMessage, wanted string) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	if decoder.Decode(&value) != nil {
		return false
	}
	var visit func(any) bool
	visit = func(value any) bool {
		switch value := value.(type) {
		case map[string]any:
			if kind, ok := value["type"].(string); ok && kind == wanted {
				return true
			}
			for _, child := range value {
				if visit(child) {
					return true
				}
			}
		case []any:
			for _, child := range value {
				if visit(child) {
					return true
				}
			}
		}
		return false
	}
	return visit(value)
}

func validateCompactTrigger(input []json.RawMessage) (bool, error) {
	triggerSeen := false
	for index, item := range input {
		var object struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(item, &object)
		if object.Type != "compaction_trigger" {
			continue
		}
		if triggerSeen || index != len(input)-1 {
			return false, &ProxyError{Code: "invalid_request_error", Status: 400, Message: "compaction_trigger must appear exactly once as the final top-level input item", Param: "input"}
		}
		triggerSeen = true
	}
	return triggerSeen, nil
}

func jsonString(value string) json.RawMessage { encoded, _ := json.Marshal(value); return encoded }

// providerConversationBound reports a present, non-null, non-empty-string
// `conversation`: any such reference names state held by one provider account.
func providerConversationBound(raw json.RawMessage) bool {
	value := bytes.TrimSpace(raw)
	return len(value) != 0 && !bytes.Equal(value, []byte("null")) && !bytes.Equal(value, []byte(`""`))
}

func canonicalModel(model string) string {
	// Model aliases used for policy are deliberately narrower than pricing globs:
	// a similarly prefixed, unrecognized model must not inherit another's access.
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "gpt-5.6" {
		return "gpt-5.6-sol"
	}
	for _, base := range pricing.Models() {
		if strings.HasPrefix(model, base+"-") {
			suffix := strings.TrimPrefix(model, base+"-")
			if len(suffix) == 10 && suffix[4] == '-' && suffix[7] == '-' {
				if _, err := time.Parse("2006-01-02", suffix); err == nil {
					return base
				}
			}
		}
	}
	return model
}

func responseInput(raw json.RawMessage) ([]json.RawMessage, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || bytes.Equal(raw, []byte("null")) {
		return nil, errors.New("input is required")
	}
	if raw[0] == '"' {
		var text string
		if err := json.Unmarshal(raw, &text); err != nil {
			return nil, err
		}
		item, err := json.Marshal(struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		}{"user", text})
		return []json.RawMessage{item}, err
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil || items == nil {
		return nil, errors.New("input must be text or an array")
	}
	for _, item := range items {
		// Unmarshal above already validated every value, including nested JSON.
		// Only its top-level kind remains to check, not another full object parse.
		if value := bytes.TrimSpace(item); len(value) == 0 || value[0] != '{' {
			return nil, errors.New("input items must be objects")
		}
	}
	return items, nil
}

type responseContext struct {
	Items []json.RawMessage `json:"items"`
}

func (request *responseRequest) includeHistoryAudio(history responseContext) {
	request.RequiresAudio = request.RequiresAudio || containsAudioInput(history.Items)
}

// accountBoundItems reports whether any item references account-owned state
// or is not valid JSON.
func accountBoundItems(items []json.RawMessage) bool {
	for _, raw := range items {
		if accountBoundItem(raw) {
			return true
		}
	}
	return false
}

// accountBoundItem skips the generic decode for valid JSON without a marker.
func accountBoundItem(raw json.RawMessage) bool {
	if !mayContainMarker(raw, accountBoundMarkers) && json.Valid(raw) {
		return false
	}
	return accountBoundDecoded(raw)
}

// accountBoundDecoded is the exact walk the prefilter must agree with.
func accountBoundDecoded(raw json.RawMessage) bool {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()
	var value any
	return decoder.Decode(&value) != nil || accountBoundValue(value)
}

func accountBoundValue(value any) bool {
	switch value := value.(type) {
	case map[string]any:
		if value["type"] == "additional_tools" || value["type"] == "tool_search_output" {
			if boundTools(value["tools"]) {
				return true
			}
			value = maps.Clone(value)
			delete(value, "tools")
		}
		for key, child := range value {
			if key == "file_id" || key == "file_ids" || key == "container_id" || key == "vector_store_id" || key == "vector_store_ids" || key == "call_id" && value["type"] == "input_audio" {
				return true
			}
			if key == "type" && child == "item_reference" || accountBoundValue(child) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(value, accountBoundValue)
	case string:
		return fileHandle(value)
	}
	return false
}

// fileHandle recognizes the ID of an uploaded file. Texts, tools and paths may
// start with the same words.
func fileHandle(value string) bool {
	tail, found := strings.CutPrefix(value, "file-")
	if !found {
		tail, found = strings.CutPrefix(value, "file_")
	}
	return found && len(tail) >= 16 && !strings.ContainsFunc(tail, func(r rune) bool {
		return (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z')
	})
}

// ownBody is the complete conversation for the account that already holds it.
// Unlike replayBody it keeps that account's encrypted and bound items.
func ownBody(request responseRequest, history responseContext) (json.RawMessage, error) {
	return wholeBody(request, history, true)
}

// newBody is a complete request for an account that takes over a conversation
// whose owner cannot serve it. There is no way back to that owner, so unlike
// replayBody it leaves items that this version does not know to the provider.
func newBody(request responseRequest) (json.RawMessage, error) {
	return wholeBody(request, responseContext{}, false)
}

func wholeBody(request responseRequest, history responseContext, own bool) (json.RawMessage, error) {
	if err := request.loadInput(); err != nil {
		return nil, err
	}
	if providerConversationBound(request.Object["conversation"]) {
		return nil, errInvalidStoredContinuation // The provider would add the history once more.
	}
	items := append(slices.Clone(history.Items), request.Input...)
	kept := make([]json.RawMessage, 0, len(items))
	for index, raw := range items {
		var item map[string]json.RawMessage
		if json.Unmarshal(raw, &item) != nil {
			return nil, errInvalidStoredContinuation
		}
		switch kind := compactString(item["type"]); kind {
		case "reasoning":
			if encrypted := compactString(item["encrypted_content"]) != ""; encrypted && !own || !encrypted && !request.PreserveReasoning {
				continue // Of another account, or only the ID of what the provider did not store.
			}
		case "compaction_trigger":
			if index != len(items)-1 {
				continue // That compaction is finished.
			}
		case "", "message", "function_call", "custom_tool_call", "apply_patch_call":
			if _, found := item["id"]; found {
				delete(item, "id") // May name reasoning dropped above.
				raw, _ = json.Marshal(item)
			}
		}
		kept = append(kept, raw)
	}
	object := maps.Clone(request.Object)
	delete(object, "previous_response_id")
	delete(object, "turn_state")
	object["input"], _ = json.Marshal(kept)
	return json.Marshal(object)
}

// replayBody carries complete, answered tool history, never old provider state.
// It is only used after explicit quota refusal before any visible output.
func replayBody(request responseRequest, history responseContext) (json.RawMessage, error) {
	if err := request.loadInput(); err != nil {
		return nil, err
	}
	if providerConversationBound(request.Object["conversation"]) {
		return nil, errAccountBound
	}
	items := append(slices.Clone(history.Items), request.Input...)
	if accountBoundItems(items) {
		return nil, errAccountBound
	}
	prepared := make([]json.RawMessage, 0, len(items))
	pending, answered := map[[2]string]bool{}, map[[2]string]bool{}
	for index, item := range items {
		var object map[string]json.RawMessage
		if json.Unmarshal(item, &object) != nil {
			return nil, errors.New("invalid replay item")
		}
		var kind, callID string
		_ = json.Unmarshal(object["type"], &kind)
		_ = json.Unmarshal(object["call_id"], &callID)
		callKind, isOutput := compactCallKind(kind)
		pair := [2]string{callKind, callID}
		encrypted := false
		switch kind {
		case "reasoning":
			// Encrypted reasoning is account-bound. The full messages and completed
			// tool exchanges below are the reconstructible conversation context.
			if !request.PreserveReasoning || len(object["encrypted_content"]) > 0 {
				continue
			}
		case "", "message":
			if len(object["role"]) == 0 {
				return nil, errors.New("opaque replay item")
			}
		case "additional_tools":
			if !replayLiteBundle(object) {
				return nil, errors.New("account-bound Lite tools cannot be replayed")
			}
		case "function_call", "custom_tool_call", "apply_patch_call":
			if kind == "apply_patch_call" && !replayPatchCall(object) {
				return nil, errors.New("opaque apply-patch call cannot be replayed")
			}
			if callID == "" || pending[pair] {
				return nil, errors.New("ambiguous tool replay")
			}
			pending[pair] = true
		case "function_call_output", "custom_tool_call_output", "apply_patch_call_output":
			if replayCodexItem(kind, object) {
				break
			}
			// A script of Codex may add outputs to its call after the first one.
			if !isOutput || !pending[pair] && !answered[pair] {
				return nil, errors.New("tool output without retained call")
			}
			delete(pending, pair)
			answered[pair] = true
		case "compaction_trigger":
			if index != len(items)-1 {
				return nil, errors.New("a finished compaction cannot be replayed")
			}
		default:
			if !replayCodexItem(kind, object) {
				return nil, fmt.Errorf("%.40q items cannot be replayed", kind)
			}
			encrypted = encryptedContext(kind, item)
			if encrypted && request.PreserveReasoning {
				return nil, errors.New("encrypted context of a model source cannot be replayed")
			}
		}
		if kind != "image_generation_call" { // Its ID is required and names no stored item.
			delete(object, "id")
		}
		if !encrypted {
			delete(object, "encrypted_content")
		}
		encoded, err := json.Marshal(object)
		if err != nil {
			return nil, err
		}
		prepared = append(prepared, encoded)
	}
	if len(pending) != 0 {
		return nil, errors.New("unanswered tool calls cannot be replayed")
	}
	object := make(map[string]json.RawMessage, len(request.Object))
	for key, value := range request.Object {
		object[key] = value
	}
	delete(object, "previous_response_id")
	delete(object, "conversation")
	delete(object, "turn_state")
	if _, _, _, err := stripResponsesLiteMarker(object); err != nil {
		return nil, err
	}
	object["input"], _ = json.Marshal(prepared)
	return json.Marshal(object)
}
