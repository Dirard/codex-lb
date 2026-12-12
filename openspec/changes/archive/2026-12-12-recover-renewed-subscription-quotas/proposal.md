## Why

When a ChatGPT subscription resumes with a different set of windows, the poller can keep an obsolete daily or monthly quota forever. A quota-blocked account then remains unavailable even after a successful probe.

## What Changes

- Recognize authoritative paid quota windows after renewal and retire superseded current windows on a fresh accepted observation.
- Preserve the existing protections for missing information, explicit denials, newer refusals, account replacement and administrative controls.
- Exercise the incident using real SQLite, local provider responses and the existing routing and dashboard paths.

## Capabilities

### Modified Capabilities

- `go-runtime` — quota recovery after a subscription changes its governing windows.

## Impact

ChatGPT usage parsing, refresh and recovery, account visibility and admission. No new scheduled requests, automatic credit redemption or schema change.
