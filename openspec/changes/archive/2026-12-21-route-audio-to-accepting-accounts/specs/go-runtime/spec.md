## ADDED Requirements

### Requirement: An audio refusal moves the turn to an account that accepts audio

An upstream error with status 400 or 422, or with no status, code `invalid_value` and the exact message `Audio input is not supported by this model.` SHALL be classified as an audio refusal by that account; `type` and `param`, when present, SHALL be `invalid_request_error` and `input`. Any other message SHALL keep its existing handling and MUST NOT be relayed to the client.

An audio refusal without visible output or reported usage SHALL be settled at once as an uncharged error with code `audio_input_unsupported`, SHALL NOT change account health or quota state and SHALL NOT be held for reconciliation. The turn SHALL then be sent to another account permitted for the key, never to one that already refused it. A request without an owner SHALL be resent unchanged; a request with an owner SHALL be rebuilt under the rules of a quota replay. File-pinned and provider-bound requests and conversations of a sticky-only owner SHALL NOT move. A local capacity or storage error during the search SHALL reach the client as it is; a missing security-work authorization is not such an error and leaves the turn on its account. Compaction SHALL follow the same rules.

When the turn cannot move, or a quota refusal leaves no other account for it, audio SHALL count as new only in the last user message while no model output follows it; in a compaction no audio is new. A compaction item is model output, and messages that Codex records behind the prompt under the user role are not user messages. Every other `input_audio` part SHALL then be replaced by an `input_text` part saying that the audio was omitted, and the turn SHALL be sent once more to the account that refused the audio first, keeping its owner, service tier, encrypted state and the rest of the conversation unchanged. The stored conversation SHALL be the one that was sent, without the encrypted reasoning of a former account, and a client that still sends the recording SHALL be recognized as the same conversation. A turn bound to a provider-side `conversation` MUST NOT be stored as a complete conversation. While every permitted account has a current refusal entry, a turn without new audio SHALL be sent that way at once.

When the turn has new audio and cannot move, the client SHALL receive status 400 with code `invalid_value`, `param` `input` and the exact message. When only the stored history is missing for a WebSocket request that names `previous_response_id`, the client SHALL receive 409 `previous_response_not_found`.

A refusal SHALL be remembered per account, account generation and model for 1 hour in the worker's memory. While another candidate remains, a request whose input or stored history contains `input_audio` SHALL NOT select an account with a current entry; when every candidate has one, all SHALL stay eligible. An accepted audio request SHALL remove the entry. Requests without audio SHALL be selected as before.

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

#### Scenario: A sticky-only owner refuses audio
- **WHEN** the owner of the conversation is sticky-only and refuses a recording in the current message
- **THEN** the client receives the refusal and no other account is asked

## MODIFIED Requirements

### Requirement: Preserve active owner continuity and distinguish quota errors

A permitted established Codex continuation SHALL remain on its owner when quota telemetry reports zero remaining but upstream has not rejected it for quota. This exception MUST NOT make new sessions eligible or bypass authorization, revocation or account policy. Active cross-account continuation SHALL occur only after a classified upstream quota failure or a classified upstream refusal of audio input, and only with safe reconstructible context inside the allowed key/group/model scope. Local capacity errors, transport timeouts and arbitrary HTTP 429 responses MUST NOT be treated as quota proof. Account-scoped files, turn state and previous-response IDs MUST NOT be reused under a different owner.

#### Scenario: Shared process identity is not shared logical-thread ownership
- **WHEN** separate logical Thread-Id values share a process Session_id
- **THEN** new work SHALL NOT inherit a sibling thread's hard owner solely from that process identity
- **AND** each confirmed logical thread SHALL retain its independent owner, while bare-session clients keep their compatible owner contract

#### Scenario: Explicit and synthesized turn states remain distinguishable
- **WHEN** a client presents an unknown explicit turn state without another proven hard owner
- **THEN** the request SHALL fail before provider dispatch
- **AND** known conflicting hard aliases SHALL fail closed, while a proxy-generated downstream token SHALL never be forwarded as an upstream turn-state token
- **AND** a new hard alias SHALL be established only after a successful accounted response

#### Scenario: Client turn alias follows a quota-authorized replay
- **WHEN** a successful quota-authorized replay changes the conversation owner
- **THEN** its retained client turn-state alias SHALL resolve to the replacement only as a proxy-side anchor
- **AND** the former account's opaque upstream token SHALL NOT be forwarded to the replacement

#### Scenario: Zero remaining is not an upstream refusal
- **GIVEN** a permitted continuation has a known owner with zero reported remaining quota
- **WHEN** upstream still accepts that continuation
- **THEN** the response proceeds on the same owner without a local quota denial

#### Scenario: Quota failover is possible
- **GIVEN** upstream rejects the active owner for quota before incompatible downstream output and a safe eligible replacement exists
- **WHEN** the proxy retries the reconstructible request
- **THEN** it clears owner-specific anchors, preserves complete valid context and uses the replacement without leaking another key's state

#### Scenario: Safe replay is impossible
- **WHEN** the request has an unresolved tool delta, owner-bound file or uncertain already-executed operation
- **THEN** the proxy reports a truthful continuation failure instead of fabricating context or blindly repeating tool actions

#### Scenario: A quota-blocked account reaches a confirmed new window
- **GIVEN** an account is blocked only by a prior quota/rate-limit outcome
- **WHEN** a fresh usage fetch confirms that an elapsed window has advanced by at least one minute to a future reset and all retained governing windows are available
- **THEN** the account may return to active without sending a paid probe
- **AND** this recovery cannot overwrite a newer provider outcome, operator pause, deactivation, reauthentication requirement or unresolved required-egress decision
- **AND** telemetry exhaustion alone still cannot disable an established owner

#### Scenario: An older quota refusal arrives after a newer same-account turn
- **WHEN** a failed reservation attempts to mark a logical session already saved by a newer reservation on the same account
- **THEN** the older refusal SHALL NOT change that session's quota flag
- **AND** the current generation's failed reservation can still mark quota refusal after settlement, but another key/account or an unsettled reservation cannot do so

### Requirement: Stored audio history influences subscription transport

For a request that names `previous_response_id`, the proxy MUST inspect the
established owner's authorized stored Responses history for `input_audio` before
selecting an automatic ChatGPT subscription transport. A request without
`previous_response_id` carries its complete conversation: its own input alone
MUST decide, and stored history MUST NOT be added to it for replay or for the
next stored context, even when a thread alias names its owner. A missing stored
context MUST NOT keep such a request from moving to another account. When stored history contains audio and the
operator did not explicitly select HTTP, the proxy MUST use upstream WebSocket.

#### Scenario: Text continuation with audio in stored history

- **GIVEN** the current input contains only text
- AND the established owner's stored history contains an `input_audio` item
- AND transport selection is automatic
- WHEN the proxy prepares the upstream request
- THEN it uses upstream WebSocket
- AND it keeps the requested model unchanged

#### Scenario: Explicit HTTP overrides stored audio

- **GIVEN** the established owner's stored history contains an `input_audio` item
- AND `upstream_stream_transport=http` is explicitly configured
- WHEN the proxy prepares the upstream request
- THEN it uses upstream HTTP

#### Scenario: Complete requests of one thread keep a single history

- **GIVEN** a Codex client sends its complete conversation on every turn without `previous_response_id`
- WHEN several turns of the same thread complete
- THEN the stored context holds every conversation item once
- AND a later quota refusal can still move the conversation to another account
