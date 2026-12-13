## Why

Codex distinguishes the combined audio limit from a single oversized recording using the exact message accompanying `audio_too_large`. The current proxy replaces that message with `Upstream request failed`, preventing the client from recognizing when history can be shortened.

## What Changes

- Preserve the client-recognized audio size rejection for ChatGPT Responses over HTTP, SSE and WebSocket.
- Keep generic errors for unknown messages and leave retries, ownership and usage settlement unchanged.

## Capabilities

### Modified Capabilities

- `go-runtime` — public Responses errors for audio input.

## Impact

Only the error envelope for recognized audio limits changes. No storage, configuration or deployment protocol changes.
