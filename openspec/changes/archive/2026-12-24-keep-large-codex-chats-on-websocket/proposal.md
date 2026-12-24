## Why

A Codex chat with a long history stays slow for good after one lost connection. While its connection lives, Codex sends only the new part of the conversation. After a loss it has to send the whole history once. codex-lb tells Codex that a WebSocket message may have at most 14 MiB, so a longer history goes over HTTP for five minutes, then the same happens again. Every step sends the whole history. On production one chat took 28 to 71 seconds per step this way instead of 7.

ChatGPT itself announces 128 MiB in the same handshake header (`x-codex-websocket-max-message-bytes: 134217728`). codex-lb ignores it. It also sends a message as one frame that must be written within thirty seconds, while Codex uses frames of at most 1 MiB. Uploads that failed for these reasons are the likely origin of the repeated `connection_error` that led to the 14 MiB threshold.

A chat whose ChatGPT connection was lost gets 502 `continuation_not_found`, although the documented answer is `previous_response_not_found`, on which a client sends its complete conversation.

## What Changes

- codex-lb reads the message size that ChatGPT announces, routes by it and passes it on to Codex, but never more than the memory share of a key.
- Messages above 1 MiB are sent in frames of at most 1 MiB. The thirty-second bound applies to each frame, a whole upload has five minutes.
- When ChatGPT provably did not take a large message, the same attempt goes over HTTP once, and large messages use HTTP for the next five minutes. Repeated errors on large histories cannot return.
- A WebSocket client whose ChatGPT connection was lost receives 409 `previous_response_not_found`, unless codex-lb can rebuild the conversation itself. A continuation that ChatGPT provably did not take is handled the same way.
- The log names the close code when ChatGPT closes a connection that a chat still needs, changes of the announced size, and failed large uploads.

## Capabilities

### Modified Capabilities

- `go-runtime`: the HTTP transport policy, the bound of a WebSocket write, and a new requirement for large WebSocket messages.

## Impact

- No schema, setting, route or price changes. Clients that ignore the header are not affected.
- Compression of client messages stays off. Audio in Base64 shrinks by a quarter, but compressing and decompressing takes longer than sending the difference on lines faster than about 5 MB/s.
