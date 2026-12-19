## Context

The current Live implementation is subscription-specific. It sends SDP to the ChatGPT Codex realtime/calls endpoint with quicksilver=v2, then observes a subscription sideband. Generic model sources already store an encrypted external API key and model mappings, but they have no Live capability.

## Goals / Non-Goals

**Goals**

- Support OpenAI GA WebRTC creation with POST /v1/live/sessions.
- Keep API keys encrypted at rest and never expose an OpenAI project key to the browser.
- Bind the created session to the caller's codex-lb key and external source.
- Meter final audio duration from the OpenAI sideband session.closed event and keep unknown finalization reserved for reconciliation.
- Preserve the current subscription Live route and billing behavior.

**Non-Goals**

- SIP or outbound telephony.
- A new browser client. The caller continues to create an SDP offer and applies the returned SDP answer.
- Automatic fallback between OpenAI sources after a session may have started.
- Passing an OpenAI project key through an existing ChatGPT account.

## Decisions

1. Reuse ModelSource for OpenAI API credentials. A source gains supportsLive in its provider configuration, and the admin UI exposes it as a protocol capability. This avoids a second credential store and keeps source allowlists and encrypted credentials consistent.
2. Add a dedicated /v1/live/sessions route and application method. Do not overload /v1/live/calls, because that route intentionally speaks the subscription alpha protocol.
3. The provider creates the session with session.model, transport.type=webrtc and transport.sdp. It returns only the OpenAI JSON envelope to the client. A background observer connects immediately to wss://.../v1/live/sessions/{id}/attach using the same source credential.
4. Reserve a bounded initial Live amount before creation. On session.closed, settle seconds at the OpenAI active audio rate. If the sideband never emits a terminal event, mark the reservation for reconciliation.
5. Store the session owner in the existing codex resource ownership table with a new openai_live_session resource type. Existing API-key and source-route checks prevent a session from being used by another key or after a source route change.

## Risks / Trade-offs

- OpenAI can change Live event schemas. The observer accepts only bounded JSON frames, recognizes session.usage.updated and session.closed, and treats an unrecognized terminal condition as unknown usage.
- The client may close the primary WebRTC connection before the sideband receives session.closed. The reservation remains held for reconciliation instead of being silently released.
- The Live capability is stored in existing provider JSON and defaults off, so no schema migration is required.

## Migration Plan

Existing model sources remain unchanged and have Live disabled. Administrators edit an OpenAI-compatible source, enable Live, add gpt-live-1.2, and store an OpenAI project key. No existing subscription Live session changes.
