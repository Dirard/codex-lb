## Why

codex-lb currently exposes GPT-Live only through the ChatGPT subscription transport. OpenAI API now provides GPT-Live 1.2 through the GA Live WebRTC API, and clients need to use it with an OpenAI project API key while retaining server-side usage accounting and authorization.

## What Changes

- Add an explicit Live capability to external model sources and allow an OpenAI-compatible source to expose gpt-live-1.2.
- Add /v1/live/sessions for OpenAI Live WebRTC session creation using the source's encrypted API key.
- Attach a server-side OpenAI Live sideband, bind the session to the API key and source, and settle duration from session.closed.
- Preserve /v1/live/calls and the existing ChatGPT subscription quicksilver transport.
- Add admin-visible source configuration and contract tests without making real provider calls.

## Capabilities

### New Capabilities

- openai-live-sessions: OpenAI API GPT-Live WebRTC sessions, sideband metering and source routing.

### Modified Capabilities

- go-runtime: expose the Live capability on external sources and keep existing subscription Live behavior.

## Impact

The domain model source contract, encrypted external credentials, application Live use case, provider HTTP/WebSocket adapters, admin model-source forms, SQLite persistence, embedded dashboard and OpenSpec runtime contract.
