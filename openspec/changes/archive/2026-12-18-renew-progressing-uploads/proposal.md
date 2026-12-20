## Why

Codex falls back to HTTP for large histories. Six uploads in two conversations hit the two-minute body deadline before provider dispatch, and the error described a stalled connection even when bytes kept arriving.

## What Changes

- Renew the upload window for model requests after measurable progress on the wire.
- Keep the idle timeout, a finite lifetime, the old deadline for size-limited operations and existing memory checks.
- Distinguish an idle timeout from an expired upload window in the 408 message.

## Capabilities

### Modified Capabilities

- `go-runtime` — HTTP request-body deadlines for large model requests.

## Impact

The shared HTTP body reader, route tests and operating notes change. WebSocket, provider, SQLite and update protocols stay unchanged.
