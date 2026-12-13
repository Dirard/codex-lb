## Context

The Codex Responses builder disables parallel tool calls for Lite. Triggered compaction selects a subset of the original request, so the client field can disappear before dispatch.

## Goals / Non-Goals

Match ChatGPT validation for every emitted Lite signal. Keep owner selection, request admission and normal tool policy intact.

## Decisions

Apply the flag in the ChatGPT wire adapter using the existing Lite decision. The earlier normalization is also used in compact replay preparation, where adding fields could invalidate the replay allowlist.

## Risks / Trade-offs

A client-supplied marker alone is insufficient to change behavior. Verify both positive and negative cases using a strict loopback endpoint.
