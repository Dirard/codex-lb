## Why

Codex chats with audio stop answering when they land on some accounts. A test approved by the owner on 2026-12-21 sent the same short request to the four Pro accounts of one group: one answered, three refused with "Audio input is not supported by this model." The catalog advertises audio for all of them, so the refusal is the only signal. go-v1.24.1 to go-v1.24.4 changed the upstream transport, which does not decide it.

go-v1.24.4 also loads stored history for requests that already carry the whole conversation. The stored context doubles every turn, and such a chat can no longer move to another account when its quota runs out.

## What Changes

- An explicit audio refusal before any output is settled uncharged and moves the turn to another permitted account, for Responses and compaction.
- Accounts that refused audio for a model are avoided for audio requests for 1 hour. GitHub reports show the refusal appearing and disappearing on one account within hours.
- When no account accepts audio, old audio in the conversation is replaced by a note and the chat continues; new audio in the current message still gets the error (owner decision, 2026-12-21).
- `codex.rate_limits` and `codex.response.metadata` no longer count as visible output; they are buffered with the response prelude.
- Stored history is combined only with requests that name `previous_response_id`.

## Capabilities

### Modified Capabilities

- `go-runtime`: one added requirement for audio refusals; the owner-continuity and stored-audio requirements are modified.

## Impact

- No schema, settings or dashboard change.
- The failover rule in AGENTS.md is extended: an audio refusal joins the quota refusal as a proof that nothing ran.
