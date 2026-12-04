## Why

The owner wants a group administrator with an extended dashboard per key: «админ группы с расширенным дашбордом по ключу». Today a key holder signs in with the key and sees only that key's page. Only the codex-lb administrator can see the other keys of a group, their serving accounts, the group's accounts, or change the group's keys.

Owner decisions (2026-12-04):
- the group administrator signs in with a key that the administrator marks;
- they get the page of any key in the group, a group summary, key management and the group's accounts;
- the extended data is the account of each request and lifetime totals;
- a key's own limits stay below the group's;
- account names are an alias or a masked e-mail;
- they may also delete keys, restrict models and reasoning efforts, and set expiry;
- they may not appoint other group administrators.

## What Changes

- A key in a group can be marked as the group's administrator (`groupAdmin`). The key-report session reports the role, and the dashboard shows a group dashboard for it.
- New routes under `/api/key-reports/group`, all authenticated by the report-session cookie:
  - the group summary for a period;
  - the group's accounts with masked labels;
  - the extended key page and requests of any key in the group;
  - create, change, regenerate and delete for the group's keys.
- A group administrator may change only plain keys of its group:
  - not forks;
  - not group-administrator keys, including its own.

  Within those keys it may change only the name, active state, expiry, allowed models and efforts, own limits and request pool. New keys take the creator's model-source scope.
- A grouped key can have its own limits (`limitOverrides`), never above the group's matching limit. The effective limits are the group's limits lowered by the key's own.
- The key page gains a group mode.

## Capabilities

### Modified Capabilities

- `go-runtime`: four added requirements for group administrators and own limits; two modified requirements for key-report sessions and the key page.

## Impact

- Schema 56 is additive: the `api_keys.group_admin_group_id` column and the `api_key_limit_overrides` table, both holding the group they were granted for. Older code ignores both, but after a rollback the own limits have no effect, and a key that older code moves to another group loses its role and own limits.
- No provider traffic changes. Group administrators reach no administrator route, and report-session rules (firewall, cross-origin protection, revalidation) apply to every new route.
