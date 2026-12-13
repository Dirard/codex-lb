## Why

Codex appends a developer message whenever the clock or terminal state changes. Several hundred snapshots interleaved with other history can exhaust the local compaction budget through mandatory messages and the markers between them. The proxy then rejects the request before contacting ChatGPT.

## What Changes

- Keep the latest standalone clock reminder and terminal snapshot independently when compacting oversized histories. Superseded snapshots may be omitted with normal gap markers.
- Preserve actual instructions, live state, tool pairs, ownership and usage checks. Keep the existing size bound.
- Prefer the last existing compaction summary when it fits with the required state. Identify a genuine local budget rejection as local.

## Capabilities

### Modified Capabilities

- `go-runtime` — handling of repeated Codex runtime snapshots during history compaction.

## Impact

Standalone and triggered compaction share this logic. No data migration, client setting or new provider requests.
