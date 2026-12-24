## ADDED Requirements

### Requirement: An account that gets a substituted model is recognized and avoided

ChatGPT can answer a model name with a weaker model on some accounts. The runtime SHALL recognize this by `top_p` in the response object of successful answers: a value of 1 or more is full, a lower one is reduced. Only answers of ChatGPT accounts with output tokens SHALL count. Requests with audio, also in their history, requests whose earlier turns only the provider knows, and requests that set `top_p` SHALL NOT count.

The runtime SHALL store the latest value per account, account generation and model, judged by when the request was sent, and since when it has been full or reduced. A failure to store it SHALL NOT affect the answer, its accounting or its ownership. An account gets a substitute for a model when its latest value is reduced, not older than 24 hours and of its current generation, and some account, itself included, answered the same model with a full value within the last 30 days. An older value or one of a former generation says nothing about the account. Without such an answer from any account nothing SHALL be reported.

The setting `avoidSubstitutedModels` SHALL be on by default. While it is on, the following SHALL hold for models whose name ends in `-astra`:

- New work SHALL NOT select an account that gets a substitute while another eligible account with free capacity remains. This SHALL come before manual priorities, resets, affinity and the routing strategy, and SHALL NOT refuse or delay a request.
- A turn of a chat whose account gets a substitute SHALL be sent to an account whose latest value is full, not older than 24 hours and of its current generation, when one within the reallocation thresholds of sticky sessions is free at once. The conversation SHALL be rebuilt by the rules of a quota replay before anything is sent. A request that was sent SHALL NOT be repeated because of a substitution.
- The chat SHALL stay on its account when that account is sticky-only, when the request or the response it names is bound to the account, when the conversation requires a capability, when the turn is a compaction, or when the conversation cannot be rebuilt. It SHALL also stay when its account is not eligible for new work itself, so that a turn refused by the other account can return, and SHALL NOT move to a sticky-only account or, with audio, to one known to refuse audio.
- A moved turn that the other account refuses SHALL be able to return to the account that holds the chat with that account's admission rights, recovery reserve included.
- When a moved turn fails without a refusal of quota or audio, the chat SHALL stay on its account for five minutes, so that the client's retry is answered there, and no other chat SHALL be moved to the account that failed.
- No chat SHALL be moved to an account that a chat left because of a substitute within the last three hours, so that values that change back and forth do not move chats each time.
- An active account that got a substitute, has subscription quota or purchased credits left, and has not answered the model for three hours SHALL get one short text request, accounted like a warm-up. A failed one SHALL NOT be repeated for 30 minutes. Other accounts SHALL NOT be asked.

Models with other names SHALL only be reported.

The dashboard SHALL mark an account that gets a substitute in the accounts table with the names of the models, whatever the setting is. The detail sheet SHALL show since when and when each was last seen. The routing settings SHALL offer the setting as a switch.

#### Scenario: A new chat
- **GIVEN** two accounts, one of which answered `gpt-6.3-astra` with a reduced value and the other with a full one
- **WHEN** a new chat asks for `gpt-6.3-astra`
- **THEN** the account with the full value answers it, whatever the routing strategy prefers

#### Scenario: A chat that already runs on the affected account
- **WHEN** the next turn names the previous response of the affected account
- **THEN** the account with the full value receives the whole conversation once, without the encrypted reasoning of the former account
- **AND** the chat stays there

#### Scenario: Nobody else can answer
- **WHEN** every permitted account gets a substitute, or the others are exhausted or busy
- **THEN** the affected account answers without an error and without waiting for the others

#### Scenario: The other account fails
- **GIVEN** a chat on the affected account
- **WHEN** its next turn is sent to the account with the full value and fails there with 503
- **THEN** the client's retry is answered by the affected account

#### Scenario: The value changes back and forth
- **WHEN** two accounts answer in turn with a full and a reduced value every few minutes
- **THEN** a chat moves once and then stays on the second account

#### Scenario: The mark in the dashboard
- **WHEN** an account answers `gpt-6.2-sol` with a reduced value after a full one of the same or another account
- **THEN** the accounts table marks it with `gpt-6.2-sol`, although requests for that model are not steered

#### Scenario: The model never answers with a full value
- **WHEN** every account answers a model with a reduced value
- **THEN** no account is reported and routing does not change

#### Scenario: OpenAI restores the model
- **GIVEN** an affected account that gets no Astra requests any more
- **WHEN** the request after three hours is answered with a full value
- **THEN** the mark disappears and the account gets new Astra chats again

#### Scenario: Upgrade from schema 58
- **WHEN** a runtime with schema 59 opens a database of schema 58
- **THEN** it adds the table and the setting while the previous version may still serve, and the setting is on

## MODIFIED Requirements

### Requirement: Preserve active owner continuity and distinguish quota errors

A permitted established Codex continuation SHALL remain on its owner when quota telemetry reports zero remaining but upstream has not rejected it for quota. This exception MUST NOT make new sessions eligible or bypass authorization, revocation or account policy. Active cross-account continuation SHALL occur only after a classified upstream quota failure or a classified upstream refusal of audio input, when the key can no longer use the owner's account, or before dispatch when that account gets a substituted Astra model and another one the genuine model, and only with safe reconstructible context inside the allowed key/group/model scope. Local capacity errors, transport timeouts and arbitrary HTTP 429 responses MUST NOT be treated as quota proof. Account-scoped files, turn state and previous-response IDs MUST NOT be reused under a different owner.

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

### Requirement: The account list is read in a fixed number of statements

`GET /api/accounts` SHALL be built from one batch read of the non-deleted accounts with their current quotas, purchased-credit status, additional quotas, group memberships, lifetime usage totals, quota refusal times and token ciphertexts, the last 7 days of usage per account, the settings and the shell status, with a number of SQL statements independent of the number of accounts. It SHALL keep every field it returned before with the same name, type and value, and SHALL add per account `groups` (the ids of the account's groups in id order), `usage7d` (`requests`, `totalTokens` as input plus output tokens, and `costUsd` over the 7 × 24 hours ending at the read, counting the requests the reports count) and `resetCreditsObservedAt` (when the in-memory reset-credit snapshot of the account was taken, or null), `subscription` (the account's in-memory subscription read with `activeUntil`, `willRenew` and `observedAt`, or null) and `substitutedModels` (the models for which the account gets a substitute, each with `model`, `since` and `checkedAt`), and at the top level `shell` (the shell status). Usage of the last 7 days SHALL be read from the account usage rollups (UTC-day rows for whole days, hour rows at the edges) combined with raw partial hours, the unfolded tail, the journal and folded legacy hours, and while the rollups are unusable from raw events of the window, with identical results. The response SHALL decrypt only the access, refresh and ID token ciphertexts whose state and expiry it returns, SHALL NOT read or decrypt external API keys, SHALL send `Server-Timing` and MUST NOT call a provider.

#### Scenario: Statement count does not grow with the installation

- **WHEN** `GET /api/accounts` is served for 9 and for 100 accounts
- **THEN** both reads execute the same number of SQL statements

#### Scenario: Existing fields are unchanged

- **WHEN** an account has quotas in every window, an expired primary window, purchased credits, additional quotas, a quota refusal, tokens with and without expiry, an unreadable token, no stored credential, an alias or none, and a reset-credit snapshot
- **THEN** every field the per-account reads produced is present with the same value, and `groups`, `usage7d`, `resetCreditsObservedAt`, `subscription`, `substitutedModels` and `shell` are added

#### Scenario: Rollups and raw events agree

- **WHEN** the last 7 days are read while the rollups are folded, the folder stopped at a random cursor, or journal rows are pending
- **THEN** every account's `usage7d` equals the evaluation of the raw events and folded legacy hours of the same window

#### Scenario: No provider request

- **WHEN** `GET /api/accounts` is served
- **THEN** no request reaches the ChatGPT usage, reset-credit, subscription or token endpoints
