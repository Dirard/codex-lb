## Why

ChatGPT answers some models with a weaker one on some accounts and keeps the requested name. Since go-v1.26.0 the administrator sees such accounts in the accounts table. A group administrator does not, although the group's people notice the worse answers first and ask them about it.

## What Changes

- The report of a group administrator shows a notice with the models that accounts of the group get a substitute for, and on how many of them.
- The group's accounts list marks the affected accounts with the models, since when and when each was last seen.
- The verdict is the administrator's. Nothing new is stored and ChatGPT is not asked.

## Capabilities

### Modified Capabilities

- `go-runtime`: the requirement on what a group administrator reads.

## Impact

- `GET /api/key-reports/group` and `GET /api/key-reports/group/accounts` get one more field each. No schema or protocol change.
- Accounts outside the group are used for the comparison but are neither named nor counted.
- A single request is not marked: the runtime keeps the latest value per account and model, not per request.
