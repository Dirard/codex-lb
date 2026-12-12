## Context

The same selection has the public name `persistent` and the Responses wire name `disabled`. Codex owns the instructions, clock tools and turn budget. See [solution](../../../../specs/astra-persistent.md).

## Goals / Non-Goals

Expose the declared capability on GPT-6.3 Astra, carry it through existing key settings, report the effective level and maintain compatibility with the subscription endpoint. Model discovery, price configuration, scheduling and access grants use their existing sources of truth.

## Decisions

Use the effective model after key policy. A shared model predicate keeps the distinction local to Astra. Accept the Codex name at the policy boundary, preserve the unmodified request when possible and translate the public effort in the subscription adapter. A global rewrite would also change external providers. Keep the existing automation validation in sync with catalog-driven controls.

## Risks / Trade-offs

Codex may encode changes to an ongoing turn as configuration updates. Validate the applicable effort and preserve history and unrelated fields. Use synthetic catalog fixtures and loopback transports to test policy and reporting. Deployment requires the new binary and client catalog refresh. Storage accepts strings already. Older dashboards may reject saved Persistent settings after a rollback.
