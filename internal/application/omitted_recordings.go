package application

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"sync"
	"time"
)

const (
	omittedRecordingTTL = 7 * 24 * time.Hour // After the last use.
	maxOmittedChats     = 4096
	maxOmittedPerChat   = 4096
)

// omittedRecordings remembers the recordings a chat went on without, as
// hashes. Codex sends the raw recordings in every request, and each would be
// offered to the accounts again although the model already works without it
// (specs/audio-capable-routing.md R12). The memory belongs to one worker.
type omittedRecordings struct {
	mu    sync.Mutex
	chats map[recordingChat]*omittedChat
}

// recordingChat is one conversation of a key. Sub-agents share the session of
// their chat; a fork has its own and is asked once.
type recordingChat struct{ keyID, session, model string }

type recordingSum [sha256.Size]byte

type omittedChat struct {
	until time.Time
	sums  map[recordingSum]bool
}

func (identity conversationIdentity) recordings(keyID, model string) recordingChat {
	session := identity.SessionID
	if session == "" {
		session = identity.ThreadID
	}
	return recordingChat{keyID, session, model}
}

func (o *omittedRecordings) known(chat recordingChat, now time.Time) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	entry := o.chats[chat]
	return entry != nil && entry.until.After(now)
}

func (o *omittedRecordings) has(chat recordingChat, sum recordingSum) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	entry := o.chats[chat]
	return entry != nil && entry.sums[sum]
}

// remember is the step "the chat went on without these recordings".
func (o *omittedRecordings) remember(chat recordingChat, sums []recordingSum, now time.Time) {
	if len(sums) == 0 {
		return
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	entry := o.chats[chat]
	if entry == nil || !entry.until.After(now) {
		o.makeRoom(now)
		entry = &omittedChat{sums: map[recordingSum]bool{}}
		o.chats[chat] = entry
	}
	entry.until = now.Add(omittedRecordingTTL)
	for _, sum := range sums {
		if len(entry.sums) < maxOmittedPerChat {
			entry.sums[sum] = true
		}
	}
}

// makeRoom drops expired chats and, when the memory is full, the one that was
// not used for the longest time. That chat is only asked once more.
func (o *omittedRecordings) makeRoom(now time.Time) {
	if o.chats == nil {
		o.chats = map[recordingChat]*omittedChat{}
	}
	if len(o.chats) < maxOmittedChats {
		return
	}
	var oldest recordingChat
	var until time.Time
	for chat, entry := range o.chats {
		if !entry.until.After(now) {
			delete(o.chats, chat)
		} else if until.IsZero() || entry.until.Before(until) {
			oldest, until = chat, entry.until
		}
	}
	if len(o.chats) >= maxOmittedChats {
		delete(o.chats, oldest)
	}
}

// forget lets the model keep the recordings that an account just accepted.
func (o *omittedRecordings) forget(chat recordingChat, items []json.RawMessage, now time.Time) {
	if !o.known(chat, now) {
		return
	}
	_, _, _ = noteAudio(items, func(sum recordingSum) bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		if entry := o.chats[chat]; entry != nil {
			delete(entry.sums, sum)
		}
		return false
	})
}

// apply puts the notes back into a request that still carries recordings its
// chat went on without. Audio in the current message counts as new.
func (o *omittedRecordings) apply(chat recordingChat, request *responseRequest, now time.Time) error {
	if !request.RequiresAudio || !o.known(chat, now) {
		return nil
	}
	if err := request.loadInput(); err != nil {
		return err
	}
	items, omitted, err := o.replace(chat, request.Input, request.CompactionTrigger)
	if err != nil || len(omitted) == 0 {
		return nil // Unreadable audio is for the provider to judge.
	}
	request.Input, request.WireClean, request.Omitted = items, false, omitted
	request.Object["input"], err = json.Marshal(items)
	request.RequiresAudio = containsAudioInput(items)
	return err
}

// applyCompaction does the same for a compaction, where no audio is new.
func (o *omittedRecordings) applyCompaction(chat recordingChat, body json.RawMessage, now time.Time) (json.RawMessage, []recordingSum) {
	if !o.known(chat, now) || !jsonContainsType(body, "input_audio") {
		return body, nil
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil {
		return body, nil
	}
	items, err := responseInput(object["input"])
	if err != nil {
		return body, nil
	}
	items, omitted, err := o.replace(chat, items, true)
	if err != nil || len(omitted) == 0 {
		return body, nil
	}
	object["input"], _ = json.Marshal(items)
	encoded, err := json.Marshal(object)
	if err != nil {
		return body, nil
	}
	return encoded, omitted
}

func (o *omittedRecordings) replace(chat recordingChat, items []json.RawMessage, allOld bool) ([]json.RawMessage, []recordingSum, error) {
	current := -1
	if !allOld {
		current = newAudioItem(items)
	}
	known := func(sum recordingSum) bool { return o.has(chat, sum) }
	if current < 0 {
		return noteAudio(items, known)
	}
	before, omitted, err := noteAudio(items[:current], known)
	if err != nil {
		return nil, nil, err
	}
	after, more, err := noteAudio(items[current+1:], known)
	if err != nil {
		return nil, nil, err
	}
	return slices.Concat(before, items[current:current+1], after), append(omitted, more...), nil
}
