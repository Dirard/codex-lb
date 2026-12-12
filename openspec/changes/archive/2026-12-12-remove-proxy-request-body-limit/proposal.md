## Why

Requests that fit the available body budget still fail at 32 MiB. Translation to Chat Completions can reject a Responses request at 16 MiB. These checks prevent large contexts and media uploads even on hosts provisioned for them.

## What Changes

- Admit model request bodies and Responses WebSocket messages against the shared byte budget and key share without a separate fixed size ceiling.
- Remove duplicate ceilings in Responses parsing, replay construction, compaction and upstream preparation. Keep the existing rules for safe replay, compact history, individual fields, audio and specialized operations.
- Keep local capacity errors, deadlines, authentication limits and upstream response limits.

## Capabilities

### Modified Capabilities

- `go-runtime` covers proxy body admission, Responses WebSocket messages, image requests and video generation.

## Impact

A request above the old threshold can now proceed. Insufficient capacity still returns 503 `local_capacity_exceeded`. Large bodies and their decoded or prepared copies can increase peak memory use. No CLI, storage or dashboard schema changes.
