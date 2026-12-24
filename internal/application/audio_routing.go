package application

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"time"

	"codex-lb/internal/domain"
	"codex-lb/internal/domain/pricing"
)

const (
	// AudioUnsupportedCode is recorded for an attempt whose account refused
	// audio input; the client sees the provider's own code and message.
	AudioUnsupportedCode = "audio_input_unsupported"
	// AudioRefusalMessage is the provider's exact refusal of audio input.
	AudioRefusalMessage = "Audio input is not supported by this model."
	// audioRefusalTTL bounds how long an account stays avoided: accounts start
	// and stop accepting audio within hours.
	audioRefusalTTL = time.Hour
)

// audioInputRefused reports the provider's explicit refusal of audio input by
// this account (specs/audio-capable-routing.md R1). Nothing ran.
func audioInputRefused(err error) bool {
	var failure *ProviderFailure
	return errors.As(err, &failure) && failure.AudioRefused
}

// accountRefusals remembers for a while which accounts did not serve a model,
// such as the ones that refused audio (R7): the catalog advertises audio for
// accounts that refuse it, so a refusal is the only evidence. The memory
// belongs to one worker; a new one learns again.
type accountRefusals struct {
	mu    sync.Mutex
	until map[accountRefusalKey]time.Time
}

type accountRefusalKey struct {
	accountID  string
	generation int64
	model      string
}

func (a *accountRefusals) remember(account domain.Account, model string, now time.Time, ttl time.Duration) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, until := range a.until {
		if !until.After(now) {
			delete(a.until, key)
		}
	}
	if a.until == nil {
		a.until = map[accountRefusalKey]time.Time{}
	}
	a.until[accountRefusalKey{account.ID, account.Generation, model}] = now.Add(ttl)
}

func (a *accountRefusals) forget(account domain.Account, model string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.until, accountRefusalKey{account.ID, account.Generation, model})
}

func (a *accountRefusals) refused(account domain.Account, model string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.until[accountRefusalKey{account.ID, account.Generation, model}].After(now)
}

// accepting is the step "drop the accounts known to refuse audio for the
// model" (R7). When every candidate refused, all stay eligible and are asked
// again, unless strict: then the turn can go on without its audio (R10).
func (a *accountRefusals) accepting(choices []accountCandidate, model string, now time.Time, strict bool) []accountCandidate {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.until) == 0 {
		return choices
	}
	kept := make([]accountCandidate, 0, len(choices))
	for _, choice := range choices {
		if !a.until[accountRefusalKey{choice.account.ID, choice.account.Generation, model}].After(now) {
			kept = append(kept, choice)
		}
	}
	if len(kept) == 0 && !strict {
		return choices
	}
	return kept
}

// audioOmittedNote replaces audio no account accepts; the model reads it.
const audioOmittedNote = "[Audio omitted: the provider did not accept audio input for this conversation.]"

// AudioRefusal is the provider's refusal of audio input: the classification
// for the ledger and the exact answer for the client (R1, R4).
func AudioRefusal() error {
	return errors.Join(
		&ProviderFailure{Code: AudioUnsupportedCode, Status: 400, Dispatched: true, AudioRefused: true},
		&ProxyError{Status: 400, Code: "invalid_value", Param: "input", Message: AudioRefusalMessage})
}

// resendConversation asks a WebSocket client for the complete conversation.
func resendConversation() error {
	return &ProxyError{Code: "previous_response_not_found", Status: 409, Message: "Resend the full conversation without previous_response_id"}
}

// noOtherAccount reports a selection error that proves no permitted account
// is left. Capacity, storage and context errors do not: an accepting account
// may only be busy (R4).
func noOtherAccount(err error) bool {
	var local *ProxyError
	if errors.As(err, &local) {
		switch local.Code {
		case "account_stream_cap", "account_response_create_cap", "api_key_stream_fair_share", "local_capacity_exceeded":
			return false
		case "no_security_work_authorized_accounts":
			return true // Decided by the accounts' flags, not by load.
		}
		return local.Status < 500
	}
	return errors.Is(err, domain.ErrNoAccounts) || errors.Is(err, pricing.ErrUnpriced)
}

// hasNewAudio is the step "find the audio the model has not been asked about
// yet" (R9): audio in the last user message while no model output follows it.
// Messages that Codex records behind the prompt are not the user's.
func hasNewAudio(items []json.RawMessage) bool { return newAudioItem(items) >= 0 }

func newAudioItem(items []json.RawMessage) int {
	for i, raw := range slices.Backward(items) {
		var item struct{ Type, Role string }
		_ = json.Unmarshal(raw, &item)
		switch {
		case item.Role == "user":
			if jsonContainsType(raw, "input_audio") {
				return i
			}
			if !codexContextMessage(raw) {
				return -1
			}
		case modelOutput(item.Type, item.Role):
			return -1
		}
	}
	return -1
}

func modelOutput(kind, role string) bool {
	switch kind {
	case "reasoning", "compaction", "compaction_summary", "context_compaction":
		return true
	}
	return role == "assistant" || strings.HasSuffix(kind, "_call")
}

// codexContextTags open the user-role messages that Codex itself can record
// between the user's prompt and the model's answer.
var codexContextTags = []string{"<skill>", "<environment_context>", "<codex_internal_context", "<subagent_notification>", "<background_terminal_notification>", "<workflow_notification>"}

func codexContextMessage(raw json.RawMessage) bool {
	var message struct {
		Content []struct{ Type, Text string }
	}
	if json.Unmarshal(raw, &message) != nil || len(message.Content) == 0 {
		return false
	}
	for _, part := range message.Content {
		text := strings.TrimSpace(part.Text)
		if part.Type != "input_text" || !slices.ContainsFunc(codexContextTags, func(tag string) bool { return strings.HasPrefix(text, tag) }) {
			return false
		}
	}
	return true
}

// audioAsNote replaces the input_audio parts of a decoded JSON value that omit
// selects, all without omit, and reports whether it replaced one.
func audioAsNote(value any, omit func(part map[string]any) bool) (any, bool) {
	replaced := false
	switch value := value.(type) {
	case map[string]any:
		if value["type"] == "input_audio" {
			if omit != nil && !omit(value) {
				return value, false
			}
			return map[string]any{"type": "input_text", "text": audioOmittedNote}, true
		}
		for key, child := range value {
			child, changed := audioAsNote(child, omit)
			value[key], replaced = child, replaced || changed
		}
	case []any:
		for i, child := range value {
			child, changed := audioAsNote(child, omit)
			value[i], replaced = child, replaced || changed
		}
	}
	return value, replaced
}

// noteAudio returns the items with notes instead of the recordings that omit
// selects, all without omit, and the replaced recordings. Other items keep
// their exact bytes.
func noteAudio(items []json.RawMessage, omit func(recordingSum) bool) ([]json.RawMessage, []recordingSum, error) {
	items = slices.Clone(items)
	var omitted []recordingSum
	for i, raw := range items {
		if !jsonContainsType(raw, "input_audio") {
			continue
		}
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		var value any
		if err := decoder.Decode(&value); err != nil {
			return nil, nil, err
		}
		value, changed := audioAsNote(value, func(part map[string]any) bool {
			encoded, err := json.Marshal(part)
			sum := recordingSum(sha256.Sum256(encoded))
			if err != nil || omit != nil && !omit(sum) {
				return false
			}
			omitted = append(omitted, sum)
			return true
		})
		if !changed {
			continue
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return nil, nil, err
		}
		items[i] = encoded
	}
	return items, omitted, nil
}

// notedBody is a complete request body with notes instead of its recordings.
type notedBody struct {
	Wire    json.RawMessage
	Object  map[string]json.RawMessage
	Input   []json.RawMessage
	Omitted []recordingSum
}

// replaceAudio replaces every input_audio part of a complete request body with
// a note. It reports false when the body has no audio.
func replaceAudio(body json.RawMessage) (notedBody, bool) {
	var noted notedBody
	if json.Unmarshal(body, &noted.Object) != nil {
		return notedBody{}, false
	}
	items, err := responseInput(noted.Object["input"])
	if err != nil {
		return notedBody{}, false
	}
	if noted.Input, noted.Omitted, err = noteAudio(items, nil); err != nil || len(noted.Omitted) == 0 {
		return notedBody{}, false
	}
	noted.Object["input"], _ = json.Marshal(noted.Input)
	noted.Wire, err = json.Marshal(noted.Object)
	return noted, err == nil
}

// withoutAudio is the complete conversation of body with notes instead of
// audio (R9). It is also what the next stored context is built from (R11).
func (request responseRequest) withoutAudio(body json.RawMessage) (responseRequest, bool) {
	noted, ok := replaceAudio(body)
	if !ok {
		return request, false
	}
	request.Wire, request.WireClean, request.Object = noted.Wire, true, noted.Object
	request.Input, request.DeferredInput, request.Previous, request.RequiresAudio = noted.Input, false, "", false
	request.Omitted = slices.Concat(request.Omitted, noted.Omitted)
	request.ResponsesLite = request.ResponsesLite || inputUsesResponsesLite(noted.Input)
	return request, true
}
