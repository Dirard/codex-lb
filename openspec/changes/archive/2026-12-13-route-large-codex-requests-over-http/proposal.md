## Why

After a long-lived upstream socket expires, Codex sends the full history again. Large histories can repeatedly fail on WebSocket while the same conversation works over HTTP. The existing HTTP transport selector already uses a 14 MiB threshold, but WebSocket ingress bypasses it.

## What Changes

- Advertise the existing threshold to native Codex before upload. Preserve authorization and conversation identity on HTTP.
- Stream large independent subscription creates that still arrive over WebSocket through HTTP on their original account. Protect stateful deltas and WebSocket-only work.

## Capabilities

### Modified Capabilities

- `go-runtime` — Responses transport policy and compatibility with HTTP-only external sources.

## Impact

The change affects the Responses upgrade and pre-dispatch routing. No schema, setting, body budget, pricing or update protocol changes.
