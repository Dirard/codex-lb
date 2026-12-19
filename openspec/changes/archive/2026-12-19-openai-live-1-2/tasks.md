## 1. Source capability

- [x] 1.1 Persist and expose supportsLive on external sources and verify JSON round trip.
- [x] 1.2 Add admin source form controls and a gpt-live-1.2 model mapping example.

## 2. OpenAI Live runtime

- [x] 2.1 Add a dedicated /v1/live/sessions application route and select a permitted Live source.
- [x] 2.2 Create the OpenAI WebRTC session and attach a bounded sideband observer.
- [x] 2.3 Reserve and settle Live usage from session.closed, retaining unknown outcomes for reconciliation.
- [x] 2.4 Add local HTTP and WebSocket contract tests while keeping subscription Live tests unchanged.

## 3. Verification

- [x] 3.1 Run focused tests, web checks and OpenSpec validation. Full gates remain to be run before release.
- [x] 3.2 Synchronize the runtime context and archive the change.
