## Context

A blocked account can retain an earlier primary or monthly row after a paid weekly-only renewal. The old code requires every stored label in each fresh observation before it allows those same obsolete rows to be removed.

## Goals / Non-Goals

Restore eligible accounts from a fresh accepted allowance through the existing poll. Keep normal missing-window protection, operator decisions, warmup billing and conversation ownership. No new provider calls or data migration.

## Decisions

Use the complete paid window layout as evidence of which old rows are superseded. Preserve the adapter's exact lone-week classification. A partial response retains the Free-to-paid transition in the existing plan observation until a complete poll or denial. Pair a settled administrative probe with the provider outcome and the usage observation captured before dispatch. Commit the status, plan and window replacement in one transaction. See `specs/renewed-subscription-quotas.md`.

## Risks / Trade-offs

A late poll or probe could reopen a newer refusal. Fence the observation by its outcome version, account identity and fetch order. A newer denial, incomplete data or exhausted allowance keeps the account blocked. The next valid observation repairs existing rows.
