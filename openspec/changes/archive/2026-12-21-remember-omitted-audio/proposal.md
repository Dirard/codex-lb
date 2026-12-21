## Why

A chat that goes on without its old recordings is asked about them again every hour, because Codex sends the raw recordings in every request and the memory of a refusal lasts an hour. On production on 2026-12-21 one chat of 720 thousand tokens lost 50 seconds to three refusals in 72 minutes. The same recordings also make the chat an audio request, which steers it away from the account that holds its prompt cache. Neither helps: the model already works without these recordings.

## What Changes

- The worker remembers which recordings a chat went on without, and puts the note in their place before it chooses an account.
- New recordings are offered to the accounts as before.

## Capabilities

### Modified Capabilities

- `go-runtime`: the audio refusal requirement.

## Impact

- When OpenAI accepts audio again, a chat does not get its old recordings back; the user sends them again (accepted by the owner, 2026-12-21).
- No schema or settings change. The memory belongs to a worker: after a restart a chat is asked once more.
