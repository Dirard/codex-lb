## Why

A current Codex chat stops when its account runs out of quota. The replay rules do not know the items that Codex sends today: tools in a `namespace`, messages between agents, and a compacted past. They treat such a chat as bound to its account and answer 409 `quota_failover_requires_context`. On production on 2026-12-17 two accounts ran out of quota; about 50 active chats got this answer, 320 times in total, and did not continue. In a sample of live chats on 2026-12-21, 23 of 52 could not have moved, all of them current Codex chats.

## What Changes

- The replay rules accept the Codex items that carry their whole content, including `compaction` and encrypted `agent_message`. ChatGPT accounts read each other's encrypted items of these kinds: checked with the owner's approval on 2026-12-21 with a code word on two accounts.
- When the stored history of a named response is missing or cannot be rebuilt, the client is asked for the whole conversation instead of getting a final error.
- A complete request is judged by its own content, not by what an earlier response of the chat was bound to. The same holds for a compaction without `previous_response_id`.
- The refusal names what keeps the conversation on its account.

## Capabilities

### Modified Capabilities

- `go-runtime`: a new requirement for portable Codex conversations.

## Impact

- After a quota refusal or an audio refusal, more chats move to another permitted account. Files, stored items, provider conversations, connectors and conversations of model sources with encrypted items still stay.
- No schema, settings or API changes.
