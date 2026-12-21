## ADDED Requirements

### Requirement: The record of a chat's account outlives its history

The records that bind a thread, a session or a turn state to an account SHALL be kept for 24 hours after the last accounted turn. When stored histories exceed 128 MiB, only the oldest records that hold a history SHALL be removed. The runtime SHALL keep at most 32768 records and remove the oldest beyond that. A record MUST NOT be removed by the request that saves it, and neither the search for the oldest history nor the retention of reservations may read all records.

#### Scenario: Other chats fill the space of histories
- **WHEN** a chat pauses while other chats store more than 128 MiB of histories
- **THEN** its next complete turn within 24 hours goes to the account that answered it before
- **AND** a request that names a response whose history was removed receives `previous_response_not_found`

#### Scenario: Upgrade from schema 57
- **WHEN** a runtime with schema 58 opens a database of schema 57
- **THEN** it adds two indexes while the previous version may still serve, and keeps every record

## MODIFIED Requirements

### Requirement: Preserve active owner continuity and distinguish quota errors

A permitted established Codex continuation SHALL remain on its owner when quota telemetry reports zero remaining but upstream has not rejected it for quota. This exception MUST NOT make new sessions eligible or bypass authorization, revocation or account policy. Active cross-account continuation SHALL occur only after a classified upstream quota failure or a classified upstream refusal of audio input, or when the key can no longer use the owner's account, and only with safe reconstructible context inside the allowed key/group/model scope. Local capacity errors, transport timeouts and arbitrary HTTP 429 responses MUST NOT be treated as quota proof. Account-scoped files, turn state and previous-response IDs MUST NOT be reused under a different owner.

The key can no longer use an account that is outside the key's current scope, paused, deactivated, without credentials or replaced by another incarnation or route. A conversation of such an owner SHALL be treated as one without an owner in every Codex operation, except that a Responses turn or a compaction SHALL select only accounts of the same provider. The new account SHALL receive the complete request without the former account's turn state and encrypted reasoning, and otherwise as the client sent it. Records of such accounts SHALL be ignored before owners are compared. A request that names `previous_response_id` of such an owner SHALL receive 409 `previous_response_not_found`. A request that refers to files or other state of the former account, or that names a response bound to it, SHALL receive 409 `previous_response_owner_unavailable`; a file of another usable account SHALL decide the account. A storage error during this check SHALL reach the client as it is. A conversation that requires a capability SHALL stay with its owner, also in a direct compaction.

The same SHALL apply to a request for a model or service tier that the owner's plan does not serve, and to a switch of the conversation to a separately metered model while the owner is blocked for that model, except that a sticky-only owner SHALL keep the conversation on such a switch. The conversation SHALL NOT be sent back to an owner that lacks the model or tier. An owner that the model catalog does not cover, for example because its quota is exhausted, SHALL NOT count as lacking them.

A quota mark of a conversation SHALL count only while its account is blocked for the requested model, judged like the selection of new requests, purchased credits and separate quotas included.

A turn state that the proxy made for a connection SHALL NOT conflict with the record of the thread, session or named response; that record SHALL win.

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

#### Scenario: The account of a chat is gone
- **GIVEN** the account that owns a chat was paused, deactivated or removed from the key
- **WHEN** the next complete turn or compaction of the chat arrives
- **THEN** another permitted account of the same provider answers it without the former account's turn state and encrypted reasoning
- **AND** the chat stays on that account, also after the former one returns

#### Scenario: A WebSocket turn names a response of a gone account
- **WHEN** a turn names a response whose account the key can no longer use
- **THEN** the client receives `previous_response_not_found` before any dispatch and its complete conversation is answered by another account

#### Scenario: The plan of the account does not include the model
- **GIVEN** the plan of the account that owns a chat was downgraded, or the user picks a model or tier that it does not include
- **WHEN** another permitted account of the same provider serves the request
- **THEN** that account answers the next complete turn or compaction of the chat

#### Scenario: The catalog forgets an exhausted account
- **GIVEN** the account of a chat is out of quota and a catalog refresh read only the active accounts
- **WHEN** the next turn of the chat arrives
- **THEN** it is sent to that account, whose refusal moves the chat or, for a sticky-only account, reaches the client

#### Scenario: The only account recovers from a quota refusal
- **GIVEN** the only permitted account refused a chat for quota
- **WHEN** the account becomes active again or gets usable credits
- **THEN** the next turn of the chat is sent to it

