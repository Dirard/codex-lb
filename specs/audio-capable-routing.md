# A chat with audio moves to an account that accepts audio

- Last edited with skill pack: `0.2.2`

## Title and scope

A Codex chat that contains audio stops answering when it lands on a ChatGPT account whose `gpt-6.3-astra` refuses audio («Audio input is not supported by this model»). codex-lb moves such a turn to another permitted account before the client sees anything, remembers which accounts refuse audio, and records the refusal as an uncharged error instead of `usage_reconciliation_required`. The same slice stops doubling the stored history of self-contained Codex requests, because a moved turn is rebuilt from that history.

## Planning anchor

- Entrypoints:
  - failing request `req_AMV67D2NHCP2JU6IPBDJRSQOX5` on prod (2026-12-21 07:55:27 CET), `POST /backend-api/codex/responses`;
  - existing `internal/application/proxy.go#Proxy.Respond` replay branch, which moves a turn only after a quota refusal;
  - existing `internal/application/codex_compact.go#CodexOperations.CompactWithOptions`, the same rule for compaction.
- Evidence, 2026-12-21:
  - one identical request with a second of silence per account of the group «GrowthTeam Артем», sent with the owner's approval through the production provider adapter over WebSocket: `0f25b477` answered, while `0b80f112`, `9f6ee091` and `3241176f` refused with 400 `invalid_value`, `param: input`;
  - all four accounts are Pro, and the catalog advertises `audio` for the model, so neither the plan nor the catalog predicts the refusal;
  - go-v1.24.1 to go-v1.24.4 changed only the upstream transport; the chat kept failing after them.
- Changed assumptions:
  - «Only a quota refusal moves a turn to another account». An explicit refusal of audio input proves the same thing: nothing ran, and this account cannot answer.
  - «Every upstream event except `response.created` and `response.in_progress` is visible output». The refusal follows `codex.rate_limits` and `codex.response.metadata`, which carry no model output.
- Regression in go-v1.24.4 (`cdec18a9`): the owner's stored history is loaded even when the request has no `previous_response_id`. Such a request already holds the whole conversation, so the stored context doubles every turn (prod: 805 items, up to five copies), and a later quota replay fails on duplicate tool calls.
- Non-local: provider error classification, response output buffering, account selection, Responses and compaction replay, stored history, OpenSpec, the AGENTS.md failover invariant and release notes.
- OpenSpec change `route-audio-to-accepting-accounts`: ADDED «An audio refusal moves the turn to an account that accepts audio»; MODIFIED «Preserve active owner continuity and distinguish quota errors» and «Stored audio history influences subscription transport».
- Impacted specs in `specs/`:
  - `specs/sticky-only-accounts.md`: a sticky-only account still keeps its conversations. Action: `reuse`.
  - `specs/upstream-transport-reliability.md`: transport selection is unchanged. Action: `reuse`.

## Connected groups or observed existing logic

### Connected groups

1. Provider classification
   - `internal/adapters/provider/chatgpt_request.go#chatGPTAudioLimit` recognizes audio size errors by exact message and joins the failure with a client-safe `ProxyError`.
   - `internal/adapters/provider/compact.go` returns the error envelope in `result.Body`.
2. Entry and orchestration
   - `Proxy.Respond` computes `safeZero` from an explicit quota refusal without visible output or usage, settles uncharged, excludes the account and replays through `replayBody`.
   - `internal/application/response_stream.go#responseOutput` buffers only `response.created` and `response.in_progress`.
3. Loaders and resolvers
   - `resolveOwner` finds an owner by `previous_response_id` or by the thread alias. With an alias and no `previous_response_id` the request body is complete.
   - `accountCandidates` is the only selector for new work, shared with compaction through `selectCompact`.
4. Persistence
   - A later reservation may move a thread alias to another account (`saveContinuationTx`). No schema change is needed.
5. Client
   - Codex 0.177.3 does not retry `invalid_value`. Over WebSocket it answers `previous_response_not_found` by resending the whole conversation.
6. Specs
   - `openspec/specs/go-runtime/spec.md` holds the owner-continuity and audio-transport requirements.

## Use cases

### 1. Move a refused audio turn

audio request on an account --dispatch it--> upstream refusal of audio input --recognize it and settle it uncharged--> refused attempt [another permitted account remains --send the turn there--> answered turn, none remains or the conversation may not move --pass on the refusal--> truthful client error]

Requirements:

  R1:
An upstream error with status 400 or 422 or no status, code `invalid_value` and the exact message `Audio input is not supported by this model.` SHALL be classified as an audio refusal. `type` and `param`, when present, SHALL be `invalid_request_error` and `input`. Any other text SHALL keep its current handling.

  R2:
An audio refusal before visible output, without reported usage, SHALL be settled at once as an uncharged error with code `audio_input_unsupported`. It SHALL NOT change account health or quota state and SHALL NOT wait for reconciliation.

  R3:
The turn SHALL then be sent to another account permitted for the key, excluding every account that already refused it.
- A request without an owner SHALL be resent unchanged, because it was never bound to the refusing account.
- A request with an owner SHALL be rebuilt like a quota replay, without the former owner's turn state, session or encrypted reasoning.
- File-pinned and provider-bound requests, and conversations of a sticky-only owner, SHALL stay.

Every request SHALL be sent to an account at most once for this reason.

  R4:
When the turn cannot move, the client SHALL receive status 400, code `invalid_value`, `param: input` and the exact message. When only the stored history is missing for a WebSocket request with `previous_response_id`, the client SHALL receive 409 `previous_response_not_found`, so that Codex resends the whole conversation.

  R5:
`codex.rate_limits` and `codex.response.metadata` that arrive before any other output SHALL be buffered with the response prelude. They SHALL reach the client in order with the first later event, and SHALL be discarded with an attempt that is sent elsewhere.

  R6:
Compaction SHALL follow R2 to R4 for its own request. A compaction with an owner SHALL be rebuilt under the existing compaction replay rules, which SHALL accept inline `input_audio` (a `data:audio/` URL) and still reject uploaded files.

Files And Functions:
 - planned: internal/application/audio_routing.go - refusal check and memory
 - existing: internal/application/response_ports.go#ProviderFailure - add `AudioRefused`
 - existing: internal/adapters/provider/chatgpt_request.go - classification for Responses
 - existing: internal/adapters/provider/compact.go - classification for compaction
 - existing: internal/application/response_stream.go#responseOutput.send - telemetry in the prelude
 - existing: internal/application/proxy.go#Proxy.Respond - uncharged settlement and move
 - existing: internal/application/codex_compact.go, codex_operations_accounting.go - the same for compaction

Tests:
internal/adapters/httpapi/audio_routing_test.go
 - description: over an upstream WebSocket that sends both telemetry events and then refuses, the turn is answered by the second account; one uncharged `audio_input_unsupported` row, no pending reservation, both accounts active
   requirements: R1, R2, R3, R5
 - description: a continuation with `previous_response_id` moves with its history exactly once
   requirements: R3
 - description: with no accepting account, and for a sticky-only owner, the client gets the exact 400 and each account is asked once
   requirements: R3, R4
 - description: missing stored history over WebSocket answers `previous_response_not_found`, and the full resend is answered
   requirements: R4
 - description: a different `invalid_value` message neither moves nor changes settlement
   requirements: R1
 - description: compaction moves after an audio refusal
   requirements: R6

### 2. Prefer accounts that accept audio

new audio request --list the permitted accounts--> candidates --drop the accounts known to refuse audio for the model--> accepting candidates --select as usual--> selected account

Requirements:

  R7:
An audio refusal SHALL be remembered per account, account generation and model for 6 hours in the worker's memory. A request whose input or stored history contains `input_audio` SHALL NOT select an account with a current entry while another candidate remains. When every candidate has an entry, all SHALL stay eligible, so that a changed account is noticed. An accepted audio request SHALL remove the entry. Requests without audio SHALL be unaffected.

Tests:
internal/application/audio_routing_test.go
 - description: entries expire, are separate per model and generation, never empty the candidate list, and end after an accepted request
   requirements: R7
internal/adapters/httpapi/audio_routing_test.go
 - description: a second new chat with audio goes straight to the accepting account, while a text chat still uses the refusing one
   requirements: R7

### 3. Keep one copy of a self-contained conversation

request with an owner --check for `previous_response_id`--> [continuation --load the stored history--> tail with its history, complete request --use its own input only--> single conversation]

Requirements:

  R8:
Stored history SHALL be combined with a request only when the request names `previous_response_id`. A request without it SHALL be treated as the complete conversation for audio detection, replay and the next stored context, even when a thread alias names its owner.

Tests:
internal/adapters/httpapi/audio_routing_test.go
 - description: three complete turns of one thread store each item once, and a quota refusal on the next turn still moves the chat
   requirements: R8

## Implementation checklist

1. [ ] OpenSpec change `route-audio-to-accepting-accounts` and the AGENTS.md failover invariant.
2. [ ] Stored history only with `previous_response_id` (R8), with the regression test.
3. [ ] Classification, prelude and settlement (R1, R2, R5).
4. [ ] Move and selection for Responses (R3, R4, R7).
5. [ ] Compaction (R6).
6. [ ] Review, gates, release notes `go-v1.25.0`, archive the OpenSpec change, merge and publish. The owner updates the server.

## Open questions

None blocking.

## Decision log

- 2026-12-21: the refusal is learned from upstream, not configured or read from the catalog. The catalog advertises audio for accounts that refuse it.
- 2026-12-21: the memory is per worker and not stored. A new worker relearns it with one refused attempt of about a second per account, which needs no schema change.
- 2026-12-21: 6 hours bounds how long an account stays avoided after OpenAI enables audio on it.
- 2026-12-21: a sticky-only account keeps its audio chats although it cannot answer them, because the option promises that a conversation never moves.
- 2026-12-21: `server_is_overloaded` refusals are out of scope. Their failover awaits the owner's decision.
