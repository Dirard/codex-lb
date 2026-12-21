## MODIFIED Requirements

### Requirement: An audio refusal moves the turn to an account that accepts audio

An upstream error with status 400 or 422, or with no status, code `invalid_value` and the exact message `Audio input is not supported by this model.` SHALL be classified as an audio refusal by that account; `type` and `param`, when present, SHALL be `invalid_request_error` and `input`. Any other message SHALL keep its existing handling and MUST NOT be relayed to the client.

An audio refusal without visible output or reported usage SHALL be settled at once as an uncharged error with code `audio_input_unsupported`, SHALL NOT change account health or quota state and SHALL NOT be held for reconciliation. The turn SHALL then be sent to another account permitted for the key, never to one that already refused it. A request without an owner SHALL be resent unchanged; a request with an owner SHALL be rebuilt under the rules of a quota replay. File-pinned and provider-bound requests and conversations of a sticky-only owner SHALL NOT move. A local capacity or storage error during the search SHALL reach the client as it is; a missing security-work authorization is not such an error and leaves the turn on its account. Compaction SHALL follow the same rules.

When the turn cannot move, or a quota refusal leaves no other account for it, audio SHALL count as new only in the last user message while no model output follows it; in a compaction no audio is new. A compaction item is model output, and messages that Codex records behind the prompt under the user role are not user messages. Every other `input_audio` part SHALL then be replaced by an `input_text` part saying that the audio was omitted, and the turn SHALL be sent once more to the account that refused the audio first, keeping its owner, service tier, encrypted state and the rest of the conversation unchanged. The stored conversation SHALL be the one that was sent, without the encrypted reasoning of a former account, and a client that still sends the recording SHALL be recognized as the same conversation. A turn bound to a provider-side `conversation` MUST NOT be stored as a complete conversation. While every permitted account has a current refusal entry, a turn without new audio SHALL be sent that way at once.

When the turn has new audio and cannot move, the client SHALL receive status 400 with code `invalid_value`, `param` `input` and the exact message. When only the stored history is missing for a WebSocket request that names `previous_response_id`, the client SHALL receive 409 `previous_response_not_found`.

A refusal SHALL be remembered per account, account generation and model for 1 hour in the worker's memory. While another candidate remains, a request whose input or stored history contains `input_audio` SHALL NOT select an account with a current entry; when every candidate has one, all SHALL stay eligible. An accepted audio request SHALL remove the entry. Requests without audio SHALL be selected as before.

A recording that a chat went on without SHALL stay omitted in that chat: after a successful turn or compaction with a note in its place, the worker SHALL remember it for the key, session and model for 7 days after its last use, and later requests that still carry it as old audio SHALL be sent with the note from the start. Such a recording alone SHALL NOT make the request an audio request: it neither asks an account about audio nor affects the choice of account or transport. What a main chat went on without SHALL hold for its sub-agents; what a sub-agent went on without SHALL hold only for that sub-agent. The same recording in the current message or in a tool result without a model answer SHALL be offered again, and SHALL be forgotten when an account accepts it, also when the answer then breaks off. An omitted recording SHALL NOT count toward the size limits of a compaction or of the transport. A request without a session or thread identity SHALL NOT be remembered. The memory SHALL be bounded and SHALL hold no audio content.

`codex.rate_limits` and `codex.response.metadata` that arrive before any other output SHALL be buffered with the response prelude, delivered in order with the first later event, and discarded with an attempt that is sent elsewhere. Once both telemetry and `response.created` have arrived, the buffered events SHALL be delivered at once, so that a client can interrupt the response before its first output. When telemetry exceeds the prelude limit, the buffered events SHALL be delivered at once instead of failing the turn.

#### Scenario: One account of the group accepts audio
- **WHEN** a chat with audio is sent to an account that answers with `codex.rate_limits`, `codex.response.metadata` and then the audio refusal, and another permitted account accepts audio
- **THEN** the client receives only the second account's answer
- **AND** the refused attempt is recorded as an uncharged `audio_input_unsupported` error with no reservation left open

#### Scenario: The next chat with audio avoids the refusing account
- **WHEN** a new chat with audio starts after such a refusal
- **THEN** it is sent to an accepting account without asking the refusing one again
- **AND** chats without audio still use both accounts

#### Scenario: No permitted account accepts audio
- **WHEN** the current message contains a recording and every permitted account refuses the audio
- **THEN** each is asked at most once with the audio and the client receives 400 `invalid_value` with the exact message

#### Scenario: Old audio does not block the chat
- **WHEN** every permitted account refuses audio and the user sends a text message in a chat that contains an earlier recording
- **THEN** the turn is answered, the provider receives a note in place of the recording, and the next turn of the chat asks no account about audio

#### Scenario: The only other account is out of quota
- **WHEN** one account refuses the audio of an earlier message and the other permitted account refuses the turn for quota
- **THEN** the first account answers the turn with a note in place of the recording
- **AND** a turn with a new recording gets 400 `invalid_value` with the exact message

#### Scenario: Codex adds a skill to a recording
- **WHEN** a recording in the current message is followed by a user-role message with a Codex skill, and no permitted account accepts audio
- **THEN** the client receives the refusal and the recording is not silently replaced

#### Scenario: A chat that went on without its recording is not asked again
- **WHEN** a chat was answered with a note in place of a recording and its next requests still carry that recording, also after the hour of the refusal has passed or after its owner record is gone
- **THEN** every one of them is sent once, with the note, to the account that a text request would use
- **AND** a new recording in the same chat is offered to the accounts as before

#### Scenario: A sticky-only owner refuses audio
- **WHEN** the owner of the conversation is sticky-only and refuses a recording in the current message
- **THEN** the client receives the refusal and no other account is asked
