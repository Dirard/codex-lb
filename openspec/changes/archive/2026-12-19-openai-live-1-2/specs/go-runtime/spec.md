## ADDED Requirements

### Requirement: OpenAI GPT-Live 1.2 sessions use an external Live source

The Go runtime SHALL expose OpenAI API GPT-Live 1.2 through an authenticated `POST /v1/live/sessions` route. The selected source MUST be an enabled OpenAI-compatible ModelSource with an encrypted API key, an HTTPS base URL and an enabled `gpt-live-1.2` model. The route SHALL preserve the existing ChatGPT subscription `/v1/live/calls` transport.

#### Scenario: OpenAI WebRTC session is created
- **WHEN** an API-key holder submits a bounded WebRTC SDP offer for `gpt-live-1.2`
- **THEN** the runtime sends the offer to the configured OpenAI-compatible source with its server-side bearer key and returns the upstream 201 session and SDP answer
- **AND** the created session is bound to the calling key and current source account incarnation

#### Scenario: Sideband usage is finalized safely
- **WHEN** the server-side sideband receives `session.closed` with final `usage.seconds`
- **THEN** the Live reservation is settled once from the reported duration and a `live_session` usage event is recorded
- **AND** when the sideband ends without `session.closed`, the reservation remains held for reconciliation instead of being charged as zero

#### Scenario: Subscription Live remains isolated
- **WHEN** a caller uses the existing ChatGPT subscription Live route
- **THEN** codex-lb keeps its quicksilver subscription transport and never sends the ChatGPT credential to the OpenAI API source
