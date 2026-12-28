## Why

ChatGPT gives some accounts a weaker model under the requested name and can take that back. The operator pauses such an account to let it rest and wants to see when the real models return. The runtime asks only active accounts about their model, so a paused one is never checked: its mark disappears after 24 hours, which means "not known" but looks like "fine".

## What Changes

- While "Avoid accounts with a weaker Astra" is on, a paused account is asked too: one short text request per model every three hours.
- It is asked about every model whose answers can be judged, so also about `gpt-6.2-sol`, and also after a good answer: a paused account has no other traffic that would show a change.
- The account stays paused and gets no other work.

## Capabilities

### Modified Capabilities

- `go-runtime`: the requirement on accounts that get a substituted model.

## Impact

- The background job of model checks and the description of the switch in the routing settings. No schema, API or protocol change.
- A paused account is no longer free of requests while the switch is on. Without the switch nothing is sent, as before.
- The requests are accounted as warm-ups and use a little of the account's own quota.
