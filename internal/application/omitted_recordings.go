package application

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"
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

// recordingChat is one conversation of a key. A sub-agent has the session of
// its main chat; a fork has its own and is asked once.
type recordingChat struct{ keyID, session, subAgent, model string }

// scopes are the memories that hold for a chat. A sub-agent starts from the
// history of its main chat, so it goes on without the same recordings. What a
// sub-agent went on without is its own: the main chat may have heard it.
func (chat recordingChat) scopes() []recordingChat {
	if chat.subAgent == "" {
		return []recordingChat{chat}
	}
	main := chat
	main.subAgent = ""
	return []recordingChat{chat, main}
}

type recordingSum [sha256.Size]byte

type omittedChat struct {
	until time.Time
	sums  map[recordingSum]bool
}

func (identity conversationIdentity) recordings(keyID, model string) recordingChat {
	chat := recordingChat{keyID: keyID, session: identity.SessionID, subAgent: identity.ThreadID, model: model}
	if chat.session == "" {
		chat.session = identity.ThreadID
	}
	if chat.subAgent == chat.session { // Codex names a session after its main thread.
		chat.subAgent = ""
	}
	return chat
}

// each calls visit with the current memories of a chat, under the lock.
func (o *omittedRecordings) each(chat recordingChat, now time.Time, visit func(*omittedChat)) {
	o.mu.Lock()
	defer o.mu.Unlock()
	for _, scope := range chat.scopes() {
		if entry := o.chats[scope]; entry != nil && entry.until.After(now) {
			visit(entry)
		}
	}
}

func (o *omittedRecordings) known(chat recordingChat, now time.Time) (known bool) {
	o.each(chat, now, func(*omittedChat) { known = true })
	return known
}

// touch keeps a used memory. It does not add recordings: another request of the
// chat may have got one accepted in the meantime.
func (o *omittedRecordings) touch(chat recordingChat, now time.Time) {
	o.each(chat, now, func(entry *omittedChat) { entry.until = now.Add(omittedRecordingTTL) })
}

func (o *omittedRecordings) has(chat recordingChat, sum recordingSum, now time.Time) (found bool) {
	o.each(chat, now, func(entry *omittedChat) { found = found || entry.sums[sum] })
	return found
}

// remember is the step "the chat went on without these recordings".
func (o *omittedRecordings) remember(chat recordingChat, sums []recordingSum, now time.Time) {
	if len(sums) == 0 || chat.session == "" { // Without a session every chat of the key would share it.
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
		o.each(chat, now, func(entry *omittedChat) { delete(entry.sums, sum) })
		return false
	})
}

// apply puts the notes back into a request that still carries recordings its
// chat went on without, and reports whether it did.
func (o *omittedRecordings) apply(chat recordingChat, request *responseRequest, now time.Time) (bool, error) {
	if !request.RequiresAudio || !o.known(chat, now) {
		return false, nil
	}
	if err := request.loadInput(); err != nil {
		return false, err
	}
	items, omitted, err := o.replace(chat, request.Input, request.CompactionTrigger, now)
	if err != nil || len(omitted) == 0 {
		return false, nil // Unreadable audio is for the provider to judge.
	}
	o.touch(chat, now)
	request.Input, request.WireClean = items, false
	request.Object["input"], err = json.Marshal(items)
	request.RequiresAudio = containsAudioInput(items)
	return true, err
}

// applyCompaction does the same for a compaction, where no audio is new.
func (o *omittedRecordings) applyCompaction(chat recordingChat, body json.RawMessage, now time.Time) json.RawMessage {
	if !o.known(chat, now) || !jsonContainsType(body, "input_audio") {
		return body
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(body, &object) != nil {
		return body
	}
	items, err := responseInput(object["input"])
	if err != nil {
		return body
	}
	items, omitted, err := o.replace(chat, items, true, now)
	if err != nil || len(omitted) == 0 {
		return body
	}
	o.touch(chat, now)
	object["input"], _ = json.Marshal(items)
	encoded, err := json.Marshal(object)
	if err != nil {
		return body
	}
	return encoded
}

// noteInline is applied before a compaction is trimmed, so that recordings
// that are not sent take no room. Uploaded ones wait for their file owner.
func (o *omittedRecordings) noteInline(chat recordingChat, items []json.RawMessage, now time.Time) []json.RawMessage {
	if !o.known(chat, now) {
		return items
	}
	items = slices.Clone(items)
	for i, item := range items {
		if len(collectFileIDs(item)) != 0 {
			continue
		}
		if noted, omitted, err := o.replace(chat, items[i:i+1], true, now); err == nil && len(omitted) != 0 {
			items[i] = noted[0]
		}
	}
	return items
}

// replace notes the known recordings, except those the model has not been
// offered yet: in the current message and in tool results without an answer.
func (o *omittedRecordings) replace(chat recordingChat, items []json.RawMessage, allOld bool, now time.Time) ([]json.RawMessage, []recordingSum, error) {
	known := func(sum recordingSum) bool { return o.has(chat, sum, now) }
	if allOld {
		return noteAudio(items, known)
	}
	current, unanswered := newAudioItem(items), unansweredFrom(items)
	result, omitted := slices.Clone(items), []recordingSum(nil)
	for i, item := range items {
		if i == current || i >= unanswered && strings.HasSuffix(compactItemType(item), "_call_output") {
			continue
		}
		noted, sums, err := noteAudio(items[i:i+1], known)
		if err != nil {
			return nil, nil, err
		}
		result[i], omitted = noted[0], append(omitted, sums...)
	}
	return result, omitted, nil
}

// unansweredFrom is the index behind the last model output.
func unansweredFrom(items []json.RawMessage) int {
	for i, raw := range slices.Backward(items) {
		var item struct{ Type, Role string }
		_ = json.Unmarshal(raw, &item)
		if modelOutput(item.Type, item.Role) {
			return i + 1
		}
	}
	return 0
}
