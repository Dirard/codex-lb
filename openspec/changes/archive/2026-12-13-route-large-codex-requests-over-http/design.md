## Context

Codex 0.177.3 checks the WebSocket message size advertised during upgrade before queueing each create. It can submit full context over HTTP even when the unsent frame would have contained only a delta. A proxy cannot safely turn a delta into complete history by dropping its anchor.

## Goals / Non-Goals

Avoid repeated failed uploads and preserve the selected account. Keep short turns fast. Leave the client responsible for reconstructing histories too large for the existing replay store.

## Decisions

Use the native size hint for identified Codex sessions. Rely on their thread or session without generating a competing synthetic turn alias. Retain explicit owner checks. Compare both received and prepared sizes before reservation. Relay SSE through the existing writer. A bounded worker-local index of large HTTP responses distinguishes stateless IDs on reconnect. Check the durable owner first. Store no additional conversation content.

## Risks / Trade-offs

The hint is transport advice, not a hard admission limit. A required capability cannot use HTTP. Do not retry an uncertain write, synthesize a successful warmup, store extra conversation bodies or weaken file ownership. Streaming HTTP supports cancellation but cannot carry a WebSocket interrupt.
