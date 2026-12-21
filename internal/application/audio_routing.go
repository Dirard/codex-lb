package application

import (
	"encoding/json"
	"errors"
	"sync"
	"time"

	"codex-lb/internal/domain"
)

const (
	// AudioUnsupportedCode is recorded for an attempt whose account refused
	// audio input; the client sees the provider's own code and message.
	AudioUnsupportedCode = "audio_input_unsupported"
	// audioRefusalTTL bounds how long an account stays avoided after OpenAI
	// starts accepting audio on it.
	audioRefusalTTL = 6 * time.Hour
)

// audioInputRefused reports the provider's explicit refusal of audio input by
// this account (specs/audio-capable-routing.md R1). Nothing ran.
func audioInputRefused(err error) bool {
	var failure *ProviderFailure
	return errors.As(err, &failure) && failure.AudioRefused
}

// audioRefusals remembers which accounts refused audio for a model (R7). The
// catalog advertises audio for accounts that refuse it, so a refusal is the
// only evidence. The memory belongs to one worker; a new one learns again.
type audioRefusals struct {
	mu    sync.Mutex
	until map[audioRefusalKey]time.Time
}

type audioRefusalKey struct {
	accountID  string
	generation int64
	model      string
}

func (a *audioRefusals) remember(account domain.Account, model string, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, until := range a.until {
		if !until.After(now) {
			delete(a.until, key)
		}
	}
	if a.until == nil {
		a.until = map[audioRefusalKey]time.Time{}
	}
	a.until[audioRefusalKey{account.ID, account.Generation, model}] = now.Add(audioRefusalTTL)
}

func (a *audioRefusals) forget(account domain.Account, model string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	delete(a.until, audioRefusalKey{account.ID, account.Generation, model})
}

// accepting is the step "drop the accounts known to refuse audio for the
// model" (R7). It never empties the list: when every candidate refused, all
// stay eligible and one of them is asked again.
func (a *audioRefusals) accepting(choices []accountCandidate, model string, now time.Time) []accountCandidate {
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.until) == 0 {
		return choices
	}
	kept := make([]accountCandidate, 0, len(choices))
	for _, choice := range choices {
		if !a.until[audioRefusalKey{choice.account.ID, choice.account.Generation, model}].After(now) {
			kept = append(kept, choice)
		}
	}
	if len(kept) == 0 {
		return choices
	}
	return kept
}

// errAudioHistoryMissing means only the stored conversation is missing: the
// complete request, resent by the client, could move.
var errAudioHistoryMissing = errors.New("the stored conversation is not available")

// audioReplayBody rebuilds an owned turn for another account under the rules
// of a quota replay (R3): the stored history once, without account-bound state.
func audioReplayBody(request *responseRequest, owner *domain.Continuation, history responseContext) (json.RawMessage, error) {
	if request.FilePinned || request.Previous != "" && owner.FilePinned {
		return nil, errors.New("account-bound conversation")
	}
	if request.Previous != "" && len(owner.ContextEncrypted) == 0 {
		return nil, errAudioHistoryMissing
	}
	if err := request.loadInput(); err != nil {
		return nil, err
	}
	wire, err := replayBody(*request, history)
	if err != nil {
		return nil, err
	}
	request.ResponsesLite = request.ResponsesLite || inputUsesResponsesLite(history.Items)
	return wire, nil
}
