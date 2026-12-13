## Context

The provider uses the same status, code and parameter for several audio limits. Codex recognizes its combined-input recovery path using the message. The proxy already stores a redacted diagnostic separately from the public error.

## Goals / Non-Goals

Restore the audio classification on the subscription Responses path. History edits and retry decisions belong to Codex. Provider error bodies and unrelated input errors remain private.

## Decisions

Match recognized audio input messages at the ChatGPT boundary and expose only a bounded public validation error. Preserve the existing provider failure for settlement and retry classification. Use the existing HTTP and WebSocket validation envelope and SSE error event.

## Risks / Trade-offs

A false positive could cause the client to remove useful history. Unknown variants get the existing generic fallback. Synthetic upstreams cover the incident and negative cases without sending recordings to a real provider.
