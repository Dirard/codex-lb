## Why

ChatGPT answers `gpt-6.3-astra` with a weaker model on some accounts and keeps the requested name in the response. On production on 2026-12-24 two accounts of the pool were affected, one of them since the day before, while both Pro Lite accounts got the real model. Users notice only worse answers, and codex-lb spreads their chats over all accounts.

The response object gives it away: its `top_p` is 1.0 for the real model and 0.98 for the substitute. In 104 stored records it agrees with the second known sign without exception. Audio no longer tells the two apart.

## What Changes

- The runtime remembers the latest `top_p` per account and model from ordinary answers and compares the accounts with each other.
- Astra requests prefer accounts that do not get a substitute. An existing Astra chat moves once to an account with the real model, when its conversation can be rebuilt.
- A substituted account without Astra traffic is asked with one short request every three hours.
- The dashboard marks affected accounts, for every model. A switch in the routing settings turns steering and requests off.

## Capabilities

### Modified Capabilities

- `go-runtime`: one added requirement; the owner-continuity and account-list requirements are modified.

## Impact

- Schema 59, additive: one table and one setting.
- Accounts with the real model take more load and reach their limits sooner. Then the others serve Astra as before.
- Keys whose groups hold only affected accounts see no change until the owner adds another account to the group.
- The failover rule in AGENTS.md gets one more reason to leave an account, always before anything is sent.
