## Why

The ChatGPT catalog advertises Persistent for `gpt-6.3-astra`. The Codex list drops it, the dashboard rejects the new level and Codex sends the different wire spelling `disabled`.

## What Changes

- Preserve the provider's declared Astra 6.3 Persistent option and model messages.
- Recognize the Codex wire spelling in key policy and reports, and translate the public spelling for the ChatGPT subscription request.
- Accept and display Persistent in the dashboard and cover authorization, transport and model isolation in offline tests.

## Capabilities

### Modified Capabilities

- `go-runtime` — Codex model discovery and reasoning policy for Astra 6.3.

## Impact

Model catalog, key forms, Responses, compact and scheduled requests. The existing price, storage, ownership and usage accounting apply.
