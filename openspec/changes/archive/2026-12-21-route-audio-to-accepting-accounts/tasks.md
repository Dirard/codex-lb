## 1. Implementation

- [x] 1.1 Combine stored history only with requests that name `previous_response_id`.
- [x] 1.2 Classify the audio refusal, buffer Codex telemetry events and settle the refusal uncharged.
- [x] 1.3 Move refused turns and avoid refusing accounts for Responses.
- [x] 1.4 The same for compaction.

## 2. Verification

- [x] 2.1 Unit and route tests, including the upstream WebSocket path with telemetry events.
- [x] 2.2 Gates, strict OpenSpec validation and release notes.
