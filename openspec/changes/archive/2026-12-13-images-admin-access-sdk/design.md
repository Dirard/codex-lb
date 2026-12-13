## Context

The four dedicated Images endpoints already validate requests, pin account-bound edits, settle spend and record a request kind. The general Responses endpoint can produce text even with an image tool. Canonkeeper uses an Images client in its drawing adapter.

## Goals / Non-Goals

Give the administrator a compact report and existing group and key actions with a restricted default. Support SDK calls without a Codex process or browser. Leave existing keys, account membership, billing and request limits compatible. Exclude a browser editor, gallery, prompt storage and attempts to count individual output files from historical events.

## Decisions

Store independent `imagesOnly` booleans. Compute `effectiveImagesOnly` on read from the key, parent and current group. Only the full administrator edits the flags. Restricted credentials can use dedicated generation/edit operations and read their own usage and report. Prevent delegated control and all other model operations by default. Keep the existing independent keyless-network policy.

Read image usage by operation from retained history including folded hours, with current group attribution as in the other reports. Count recorded attempts, including refusals. Include restricted entities with no requests. Use an admin-only summary and paginated key rows. Reuse existing forms and one-time key display.

The independently importable Go module follows Canonkeeper's prompt-only and ordered edit workflow. Keep credentials out of redirects, avoid automatic replays after uncertain delivery, handle JSON and SSE without any Responses fallback.

## Risks / Trade-offs

An older reader would ignore a new permission, so the schema reader floor must exclude it. A rollback to old code needs a matching backup. A separate account or a key can still have a narrower model allowlist or no eligible ChatGPT account.
