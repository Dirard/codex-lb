# openai-live-sessions Specification

## Purpose
Provide a secure OpenAI API GPT-Live 1.2 WebRTC path through codex-lb while preserving the existing ChatGPT subscription Live integration.

## Requirements

### Requirement: OpenAI Live source configuration

An administrator MUST be able to mark an external model source as supporting Live and map the model gpt-live-1.2. The source MUST have an encrypted API key, an HTTPS base URL, and an enabled gpt-live-1.2 model before it can serve Live. Existing sources default to Live disabled.

#### Scenario: Source is enabled for Live
- **WHEN** an administrator saves an OpenAI-compatible source with Live enabled, an API key, and an enabled gpt-live-1.2 model
- **THEN** the source is listed with supportsLive=true
- **AND** the key is never returned by source reads or model responses

#### Scenario: Incomplete source is rejected
- **WHEN** Live is enabled without an API key, HTTPS base URL or enabled gpt-live-1.2 model
- **THEN** the save fails with a validation error before any upstream request

### Requirement: OpenAI Live WebRTC sessions

The service MUST accept POST /v1/live/sessions with an authenticated API key and a JSON object containing session and transport. The transport MUST be webrtc with a bounded non-empty SDP offer. The service MUST select an allowed Live source, send the API key only to the OpenAI source, and return the upstream 201 session and SDP answer without exposing credentials.

#### Scenario: WebRTC session succeeds
- **WHEN** a caller supplies a valid SDP offer and session.model=gpt-live-1.2
- **THEN** codex-lb creates the OpenAI session and returns 201 with the session ID and SDP answer
- **AND** the request is bound to the calling API key and selected source

#### Scenario: Unsupported source or model
- **WHEN** the key has no permitted Live source or the model is not enabled on that source
- **THEN** the service returns a structured model_not_available or live_unavailable error before dispatch

#### Scenario: Provider refusal
- **WHEN** OpenAI rejects session creation
- **THEN** the status and sanitized provider error code are returned
- **AND** no session owner is stored for an uncreated session

### Requirement: Live sideband accounting

Every created OpenAI Live session MUST attach a server-side sideband promptly. The sideband MUST observe bounded session.usage.updated and session.closed events. A terminal event MUST settle the reservation exactly once using reported seconds. A missing terminal event MUST keep the reservation for reconciliation and MUST NOT be charged as zero.

#### Scenario: Session closes normally
- **WHEN** the sideband receives session.closed with final usage
- **THEN** the session reservation is settled once and a live_session usage event records the model, source, key and duration-derived cost

#### Scenario: Sideband disconnects before finalization
- **WHEN** the sideband closes without session.closed
- **THEN** the reservation is marked for reconciliation and the session is not reported as successfully settled

### Requirement: Existing subscription Live compatibility

The existing /v1/live/calls subscription route MUST continue to use the ChatGPT quicksilver=v2 transport and gpt-live-1.1-codex default. Adding OpenAI Live MUST NOT cause a ChatGPT bearer token to be sent to api.openai.com.

#### Scenario: Subscription route remains unchanged
- **WHEN** a caller uses /v1/live/calls with a ChatGPT subscription account
- **THEN** the existing call creation, sideband and accounting behavior remain in effect
