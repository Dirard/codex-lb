## Context

The HTTP and WebSocket readers already share a byte budget. Fixed limits also apply in the application and upstream adapters. See [solution](../../../../specs/proxy-body-admission.md).

## Goals / Non-Goals

Admit model requests that fit the available budget and key share across all transports. Keep independent operation, output, retention and field limits.

## Decisions

Use the existing zero value for a reader with no operation limit. Continue charging each read. For Responses WebSockets, disable the library message ceiling and drain refused messages with fixed scratch space. Separate the sizing floor from input validation. Remove downstream duplicate checks.

## Risks / Trade-offs

Large admitted JSON objects can require several copies. Continue tracking concurrent input bytes and holding charges until completion. Retain the deadlines, validation, owner checks and replay restrictions.
