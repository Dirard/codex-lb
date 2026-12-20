## Context

The HTTP server sets a default read deadline. The response controller already updates it while reading the body. The previous reader capped every update at the same instant, even for an active upload.

## Goals / Non-Goals

Give long model uploads time to complete while keeping idle and trickling requests bounded. Keep existing service operation limits, response streaming, memory accounting and admission order.

## Decisions

Count bytes actually returned by the wire reader. Each MiB renews the two-minute window from the current read, without banking unused time. A one MiB checkpoint permits roughly 8.5 KiB/s and avoids extending the window for every tiny write. Enforce the earlier of the idle deadline and the window end. Retain the two-minute server default for other paths.

## Risks / Trade-offs

A slow upload retains its share of memory for longer. The existing per-key and global budgets, ten-second idle limit and a thirty-minute total bound limit this exposure, including gzip streams with little decoded data. Downstream proxies or clients can set shorter timeouts.
