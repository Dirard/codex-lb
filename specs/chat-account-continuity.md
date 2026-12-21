# A chat keeps its account, and leaves it only when the account cannot answer

- Last edited with skill pack: `0.2.2`

## Title and scope

A chat is bound to the account that answered it. Two faults break this in opposite directions. The binding is lost after two or three minutes, because records are evicted together with the stored histories. And when the account runs out of quota, a current Codex chat cannot move, because the replay rules do not know the items that Codex sends, so the chat dies. This spec makes chats movable first, then keeps the binding for its full 24 hours, and makes sure that a kept binding never traps a chat.

## Planning anchor

- Entrypoints:
  - existing `internal/application/response_request.go#replayBody` and `internal/application/response_lite_replay.go#replayLiteBundle`, which decide whether a conversation can move;
  - existing `internal/adapters/sqlite/continuation.go#saveContinuationTx`, which evicts the oldest records;
  - existing `internal/application/conversation_identity.go#resolveConversation`, which finds the owner of a chat.
- Owner decision (2026-12-21, «Да, исправь»): fix the lost binding by removing old histories first and keeping the record of the account.
- Evidence from production, 2026-12-21, read-only:
  - the table held 109 records and 133.5 MB; the oldest was 2 minutes old, although a record is valid for 24 hours and the limit is 4096 records;
  - on 2026-12-17 two accounts ran out of quota; about 50 active chats got `insufficient_quota`, then 320 answers `quota_failover_requires_context`, and did not continue;
  - of 52 sampled live chats 23 could not move, every one because of a `namespace` tool bundle, 14 of them also because of `agent_message`;
  - 132 answers `previous_response_owner_unavailable` in a week, each series lasting the 2 to 3 minutes until the record was evicted;
  - a prompt cache survives a pause: 82% of chats still hit it after 30 to 60 minutes, 73% after 1 to 3 hours.
- Owner-approved check (2026-12-21, 5 requests, two accounts): the second account read a code word that only the first account's `compaction` item contained, and another one from an encrypted `agent_message`. Encrypted reasoning is different: after a move the input shrinks by its size, so the new account ignores it.
- Changed assumptions:
  - «A `compaction` item belongs to its account». ChatGPT accounts read each other's compaction items and agent messages.
  - «A record that outlives its history only helps». A record also pins the chat to an account that may be gone or out of quota.
- Non-local: replay rules for turns and compaction, continuation storage and one additive migration, owner resolution for every Codex operation, OpenSpec, AGENTS.md and release notes.
- OpenSpec changes: `move-codex-chats-on-quota` (use case 1) and `keep-chat-account` (use cases 2 and 3).
- Impacted specs in `specs/`:
  - `specs/audio-capable-routing.md`: chats that could not move now can; its rules are unchanged. Action: `reuse`.
  - `specs/sticky-only-accounts.md`: a sticky-only owner still keeps its chats when its quota ends. Action: `reuse`.
  - `specs/hot-path-writes.md`: still one write job per turn. Action: `reuse`.

## Connected groups or observed existing logic

### Connected groups

1. Replay rules
   - `accountBoundItems` marks a request as pinned (`FilePinned`); `replayBody` rebuilds a complete conversation without account state; `compactNeutralItems` is the stricter gate of compaction.
   - A pinned request never moves, neither after a quota refusal nor after an audio refusal.
2. Owner records
   - A turn saves one response record with its history and, for the thread and the turn state, aliases without a history.
   - Eviction removes the oldest rows of any kind until both limits hold, so aliases go although they hold no bytes.
3. Owner checks
   - `ScopedAccountForOwner` tells whether the key may still use the account. A changed account has another generation or route revision.
   - `MarkContinuationQuotaRefused` marks the alias; a marked owner is skipped by selection until the record ends.
4. Client
   - Codex answers `previous_response_not_found` by resending the whole conversation. Any other failure costs it a retry.

## Use cases

### 1. Move a current Codex chat when its account is out of quota

turn on an exhausted account --receive the quota refusal--> refused attempt --rebuild the complete conversation--> portable conversation [another permitted account remains --send the turn there--> answered turn, the history cannot be rebuilt --ask for the whole conversation--> 409 `previous_response_not_found`, the conversation holds account state --explain it--> 409 `quota_failover_requires_context`]

Requirements:

  R1:
A conversation SHALL be portable between ChatGPT accounts when it contains only messages, answered tool calls, self-contained tool bundles and the Codex items listed here.
- `agent_message` with text and encrypted parts.
- `compaction`, `compaction_summary` and `context_compaction` with their encrypted content.
- `configuration_update`, `web_search_call`, `tool_search_call`, `tool_search_output` and `image_generation_call`.
- `function_call_output` with a name and without a call, which Codex uses for untrusted context.
- Several outputs of one answered call, which a Codex script adds with `notify`.

The encrypted parts of agent messages and compaction items SHALL be kept. Encrypted reasoning SHALL be dropped as before. Conversations of a model source SHALL NOT move with encrypted items, because the check covered only ChatGPT accounts.

  R2:
A tool declaration SHALL be treated as data, whatever its type and settings, in a tool bundle and in a tool search result. Only a declaration that names a file store, a container, a file or an MCP connector SHALL bind the conversation to its account. A text, a name or a path that begins like a file ID SHALL NOT bind it.

  R3:
A complete request SHALL be judged by its own content. An earlier response that was bound to its account SHALL bind only a request that names it in `previous_response_id`.

  R4:
When the owner refuses quota for a request that names `previous_response_id`, and the conversation cannot be rebuilt from the stored history, the client SHALL receive 409 `previous_response_not_found`, unless the request or that response is bound to the account.

  R5:
A compaction request without `previous_response_id` SHALL be treated as the complete conversation and judged like a turn. After a quota refusal it SHALL move with the same prepared input that the first account received, including its tools and other request settings. R3 and R4 apply to compaction as well.

  R12:
When the account lost only its session, the turn SHALL be rebuilt for the same account with its own encrypted reasoning.

Files And Functions:
 - existing: internal/application/response_lite_replay.go#replayLiteBundle - namespaces
 - existing: internal/application/response_lite_replay.go#{boundTools,replayCodexItem} - bound tools and portable items
 - existing: internal/application/response_request.go#{replayBody,accountBoundDecoded} - keep portable items
 - existing: internal/application/compact_replay_shape.go#compactNeutralItems - the same list, current fields
 - existing: internal/application/compact_replay.go#CodexOperations.compactReplay - complete requests
 - existing: internal/application/proxy.go#Proxy.Respond - R4
 - existing: internal/application/response_ownership.go#Proxy.continuationPlan - R3

Tests:
internal/adapters/httpapi/codex_chat_move_test.go
 - description: a chat with a namespace bundle, an agent message, a compaction item and a configuration update moves after a quota refusal; the second account gets all of them without the reasoning, and the next turn stays there
   requirements: R1, R2
 - description: a WebSocket turn with `previous_response_id` and no stored history gets `previous_response_not_found`, and the full resend is answered by the second account
   requirements: R4
 - description: a mid-turn compaction of such a chat moves after a quota refusal, also with tools and request settings
   requirements: R5
 - description: an answer that was bound to its account binds neither a later complete turn nor a complete compaction
   requirements: R3
 - description: a lost upstream session is replayed on the same account with its reasoning
   requirements: R12
internal/application/response_policy_test.go
 - description: each portable item is kept, and unknown items, empty compaction items, foreign bundles and encrypted items of a model source are refused
   requirements: R1, R2

### 2. Keep the record of the account

settled turn --save its record and aliases--> stored records --measure the stored histories--> usage [histories exceed their limit --remove the oldest records that hold a history--> records of accounts kept, records exceed their limit --remove the oldest records--> bounded table]

Requirements:

  R6:
When the stored histories exceed 128 MiB, only the oldest records that hold a history SHALL be removed. Records without a history, which bind a thread or a turn state to its account, SHALL stay for 24 hours after the last turn.

  R7:
The table SHALL hold at most 32768 records; beyond that the oldest SHALL be removed. Finding the oldest record with a history, and finding the reservations that records still name, SHALL NOT scan all records.

Tables:
 - existing: continuations - new partial index `idx_continuations_context` on `(created_at, response_id, key_id)` where `context_encrypted` is not null, and `idx_continuations_reservation` on `reservation_rowid`; migration 58, additive

Files And Functions:
 - existing: internal/adapters/sqlite/continuation.go#saveContinuationTx - eviction
 - planned: internal/adapters/sqlite/continuation_context_schema.go - migration 58
 - existing: internal/application/proxy.go, codex_operations_accounting.go - one shared limit

Tests:
internal/adapters/sqlite/continuation_alias_test.go
 - description: large histories evict only histories; the alias of the first chat still names its account; the record limit still holds
   requirements: R6, R7
 - description: the eviction queries and the retention of reservations use their indexes
   requirements: R7
internal/adapters/httpapi/chat_account_test.go
 - description: a chat returns to its account after other chats filled the history limit
   requirements: R6

### 3. Never trap a chat on its account

next request of a chat --look up its owner--> owner record [the account can serve the request --send the turn there--> answered turn, the account cannot serve it --forget the binding--> new choice within the same provider, the account refused quota and recovered --use it again--> answered turn]

Requirements:

  R8:
When the key can no longer use the owner's account, or the account was replaced, a request without `previous_response_id` SHALL be treated as a request without an owner.
- It SHALL be sent to an account of the same provider, without the encrypted reasoning and the turn state of the former account. Everything else SHALL stay as the client sent it, because there is no way back to the former account.
- The next record SHALL bind the chat to the new account.
- When only another provider serves the requested model, the client SHALL receive 400 `model_not_available` as for a live owner.

This applies to turns, compaction and the other Codex operations. A storage error, a busy account or an exhausted quota SHALL NOT count as gone. A request that refers to files or other state of the former account SHALL get 409 `previous_response_owner_unavailable` as before; a file of another usable account SHALL decide the account. A conversation that requires a capability SHALL stay with its owner, in a direct compaction as well. When the new account refuses quota or audio, the search SHALL go on with the same request.

  R9:
A request that names `previous_response_id` of such an owner SHALL get 409 `previous_response_not_found`, so that the client resends the conversation, unless that response is bound to the account.

  R10:
R8 and R9 SHALL also apply when the owner's plan does not serve the requested model or tier; the chat SHALL NOT be sent back to that account. They SHALL apply to a switch to a separately metered model when the owner is blocked for that model; a sticky-only account SHALL keep the chat. An owner that is missing from the model catalog SHALL be kept, because the catalog is read from active accounts only and says nothing about an exhausted one.

  R11:
A quota mark SHALL hold only while the account is blocked for the requested model, judged by the evidence that selection uses, credits and separate quotas included. After that the chat SHALL return to its account.

  R13:
Records of accounts that are gone SHALL be ignored before owners are compared. When a turn state made by the proxy and the record of the thread name different accounts, the record of the thread SHALL win.

Files And Functions:
 - existing: internal/application/conversation_identity.go#resolveConversation - R8, R9, R13
 - existing: internal/application/sticky_accounts.go#Proxy.currentOwner - R11
 - existing: internal/application/response_request.go#newBody - R8
 - existing: internal/application/model_catalog_policy.go#ModelCatalogService.FilterAccounts - owners that the catalog does not cover (R10)
 - existing: internal/application/proxy.go#Proxy.Respond, codex_compact.go#CodexOperations.CompactWithOptions - selection and rebuild

Tests:
internal/adapters/httpapi/chat_account_test.go
 - description: after the account leaves the key or is paused, the next turn and compaction are answered by another account, also with unknown items; the chat stays there; a file of the former account gets 409, a file of the new one is served
   requirements: R8
 - description: over WebSocket the turn that names `previous_response_id` gets `previous_response_not_found`
   requirements: R9
 - description: a downgraded plan, another model and a tier that only the second account serves move turns and compactions
   requirements: R9, R10
 - description: the only account refuses quota and recovers, or gets credits; the chat goes on there
   requirements: R11
 - description: a second socket of the same chat follows it to the new account
   requirements: R13
internal/application/chat_account_test.go
 - description: no turn state and no reasoning travel along, a failed check releases nothing, the provider stays the same
   requirements: R8
 - description: a switch to the metered model stays on the account while its quota allows, and always on a sticky-only account; the mark of the metered model ends with its quota
   requirements: R10, R11
 - description: an exhausted owner that is missing from the catalog keeps its chat; a chat does not return to an account that lacks its model
   requirements: R10
internal/adapters/httpapi/capability_proxy_test.go
 - description: a conversation that requires a capability stays with its gone owner, in turns and in a direct compaction
   requirements: R8

## Implementation checklist

1. [x] OpenSpec change `move-codex-chats-on-quota`; replay rules (R1, R2, R3) with tests.
2. [x] `previous_response_not_found` for a missing history (R4) and complete compactions (R5) with route tests.
3. [x] OpenSpec change `keep-chat-account`; migration 58 and eviction (R6, R7) with tests.
4. [x] Gone owners, metered models and lapsed marks (R8 to R11) with route tests.
5. [x] New tests proven against the previous code; two reviews; gates.
6. [x] AGENTS.md invariant, release notes, go-v1.25.3.
7. [ ] After the owner updates the server: check that records live for hours and that a quota refusal moves Codex chats.

## Open questions

None.

## Decision log

- 2026-12-21: Response records keep their old eviction, as a whole. Keeping them without a history would add an attempt that is bound to fail on a closed upstream session, and an error row in the request log, where the client today is asked for the whole conversation at once.
- 2026-12-21: A gone owner is dropped at resolution, so that turns, compaction, voice and control operations follow one rule. An owner whose plan lacks the model is dropped after its selection failed, because only the catalog knows that.
- 2026-12-21: A sticky-only account also releases its chats when it is gone. The option forbids a move at the end of a quota; a removed account cannot serve the chat at all.
- 2026-12-21: Unknown item types still stop a move after a quota refusal. A silent loss of context is worse than an explicit refusal, the refusal now names the item, and the chat returns to its account when the quota does. A chat of a gone account has no such way back, so its items go along unchanged.
- 2026-12-21: Unknown tools do not stop a move. The former allow list was outdated by a new Codex version without anyone noticing, and a provider refuses a tool that it does not know before anything runs.
- 2026-12-21: The first review (4 reviewers, 4 skeptics) confirmed 32 of 38 findings, several of them twice. The fixes replaced single exceptions with R8 to R10 as they stand. Refuted or left as they are: a running turn whose account was deleted still fails once, one session ID for unrelated conversations keeps one account, and transcription in a chat of a model source is unchanged.
- 2026-12-21: The second review (2 reviewers, 2 skeptics) confirmed all 7 findings on the reworked code, among them the catalog that forgets exhausted accounts. On origin/main the same gap refused every chat of an exhausted account with 409 `previous_response_owner_unavailable` after the next catalog refresh.
- 2026-12-21: The installed Codex 0.177.3 ran a task with a tool call against a local stub whose first account ran out of quota in the middle of the turn. On origin/main it reconnected five times over WebSocket and five times over HTTP and ended with 409 `quota_failover_requires_context`, exactly as on production on 2026-12-17. With this change the task finished on the second account, both with the stored history and without it (`previous_response_not_found`, then a full resend).
- 2026-12-21: Migration 58 took 0.18 s on 4096 records with 130 MB of histories read from disk.
