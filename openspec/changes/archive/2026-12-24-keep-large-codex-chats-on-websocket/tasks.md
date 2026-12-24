## 1. Behavior

- [x] 1.1 Read the announced message size and use it for routing and for the hint to Codex
- [x] 1.2 Send large messages in bounded frames with a bound per frame and for the whole upload
- [x] 1.3 Send a large message that ChatGPT did not take over HTTP once and pause large uploads
- [x] 1.4 Answer a lost ChatGPT connection with `previous_response_not_found` on WebSocket
- [x] 1.5 Log lost connections, the announced size and failed large uploads without identities

## 2. Verification

- [x] 2.1 Adapter tests: frames, control frames during an upload, stall, refusal, uncertain failure, announced size
- [x] 2.2 Route tests: a chat above 14 MiB returns to deltas after a lost connection; money and owner stay correct
- [x] 2.3 Installed Codex against a loopback provider with a history of 40 MiB or more, before and after the change
- [x] 2.4 All repository gates
