## Why

ChatGPT rejected large Codex history compaction with `unsupported_value` because the outgoing Lite body lacked an explicit boolean `parallel_tool_calls: false`. Codex had already switched successfully to HTTP.

## What Changes

- Set `parallel_tool_calls` to false on the final ChatGPT request when Responses Lite is active.
- Preserve existing handling of ordinary requests and external sources.

## Capabilities

### Modified Capabilities

- `go-runtime` — Responses Lite request compatibility.

## Impact

Subscription HTTP, WebSocket, compact and replay payloads. Storage, settlement, failover checks and the client configuration remain unchanged.
