## 1. Implementation

- [ ] 1.1 Combine stored history only with requests that name `previous_response_id`.
- [ ] 1.2 Classify the audio refusal, buffer Codex telemetry events and settle the refusal uncharged.
- [ ] 1.3 Move refused turns and avoid refusing accounts for Responses.
- [ ] 1.4 The same for compaction.

## 2. Verification

- [ ] 2.1 Unit and route tests, including the upstream WebSocket path with telemetry events.
- [ ] 2.2 Gates, strict OpenSpec validation and release notes.
