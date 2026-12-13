## Context

The local estimator counts JSON framing, escaping and an explanatory marker per omitted range. Requiring every clock update creates many separate ranges, even when the underlying instructions fit.

## Goals / Non-Goals

Keep the current state while allowing stale runtime notices to give way to conversation history. Leave stored transcripts, normal generation, routing, retries and billing untouched.

## Decisions

Recognize bounded, single-part Codex developer snapshots using their exact generated shapes. Track the newest of each kind in the existing history scan. Keep the existing fast path for fitting histories and the existing paired selection and omission logic.

Prefer the last summary when it fits alongside protected state. If gap markers would make that selection or the required state alone too large, restore cheaper short message runs without reintroducing tool calls or account-bound items.

## Risks / Trade-offs

Matching raw tag prefixes could discard instructions. Treat mixed or unfamiliar forms as protected, including multiple content parts. Large mandatory instructions can still exceed the budget.
