# Group administrators manage their group's keys from an extended key dashboard

- Last edited with skill pack: `0.2.2`

## Title and scope

The administrator can mark an API key in a group as the group's administrator («админ группы»). Its holder signs in with that key on the common sign-in screen and gets a group dashboard instead of the single-key report:
- a group summary of every key's period usage, errors and last use, with the group's remaining pool;
- the extended key page of any key in the group, which adds the serving account of each request, cost by account and lifetime totals;
- the group's accounts with their quotas;
- management of the group's keys: create, rename, enable or disable, set expiry, restrict models and reasoning efforts, set the key's own limits, regenerate and delete.

A key in a group may now have its own limits, but never above the group's: the group's limits become a ceiling.

## Planning anchor

- Entrypoints:
  - existing `POST /api/key-reports/session` (`internal/adapters/httpapi/key_report_session.go#registerKeyReportSession`). The key report session is the only browser credential a key holder has.
  - existing `internal/application/key_page.go#KeyPageService.page`, with scopes `admin` and `owner`.
  - existing `PATCH /api/api-keys/{id}` and `POST /api/api-keys` (`internal/adapters/httpapi/keys.go#Server.saveKey`).
  - existing `internal/adapters/sqlite/key_limits.go#syncKeyLimitsTx`, called from `keys.go` (grouped key save), `keys_bulk.go` (bulk move) and `groups.go` (group save).
  - existing `web/src/features/auth/components/auth-gate.tsx`, which routes a key session to `KeyReportsPage`.
- Changed assumptions:
  - «API-key holders can view only their own read-only reports»: a report session grants no mutation and no other key's data. A group-admin key now reads and manages its own group.
  - A grouped key's limits are exactly the group's limits. Now a grouped key may have its own tighter limits.
- Owner decisions (2026-12-04):
  - sign-in with a key marked as group admin;
  - rights: the page of any key in the group, the group summary, key management, and the group's accounts;
  - extended data: the account of each request and lifetime totals (not error texts, user agents, IPs or conversation ids);
  - key limits below the group's limits;
  - account names shown as alias or masked e-mail;
  - extra rights: delete keys, models and reasoning efforts, expiry; not appointing other group admins.
- Non-local: domain key, SQLite schema and key/limit writes, the admin key API, a new group-admin use case and routes under the report-session cookie path, the key page scope, the dashboard sign-in, a new group dashboard, the admin key editor, OpenSpec `go-runtime`, contract tests and release notes.
- OpenSpec change `add-group-admin-keys`. ADDED:
  - «API keys can be group administrators»
  - «Group administrators read their group»
  - «Group administrators manage their group's keys»
  - «A grouped key can have its own limits below the group's»

  MODIFIED:
  - «API-key holders can view only their own read-only reports»
  - «The key page is one dashboard component for the administrator and the owner»
- Impacted specs in `specs/`:
  - `specs/api-key-request-pools.md` (pools and forks). It stays authoritative for pools and forks. Group admins treat forks as read-only. Action: `reuse`.
  - `specs/dashboard-redesign.md` (key page, Keys and Groups pages, reports). It stays authoritative; the key page gains a third mode. Action: `reuse`.
  - `specs/security-hardening.md` (sessions, firewall, cross-origin protection). Its rules apply unchanged to the new routes. Action: `reuse`.

## Connected groups or observed existing logic

### Connected groups

1. Entry and orchestration
   - `registerKeyReportSession` mounts the session routes and owner routes outside `requireAdmin`. The cookie `codex_lb_key_report_session` has path `/api/key-reports`, so every new route must live under that path.
   - `keyReportFirewallPath` is a fixed list of report paths that the proxy IP allowlist covers. The new routes must join it.
   - `http.CrossOriginProtection` wraps the whole mux, so the new write routes are protected against cross-origin requests. The cookie is SameSite=Strict.
2. Loaders and resolvers
   - `KeyReportAuth.Authenticate` decrypts the cookie and reloads the key with `GetAPIKey` on every call. It rejects inactive, expired, internal, deleted or rotated keys. A new flag on the key is therefore re-read on every request.
   - `KeyPageService.page` reads `OverviewEntities` (keys with limits, accounts with quotas, groups) and `KeyPageUsage` in one snapshot. `buildKeyPage` drops the administrator fields for the owner.
   - `KeyUsageReportService.Report` (`GET /api/reports/keys`) resolves groups and keys. For one period it returns per-key `UsageMeasures` (requests, errors, cost), status, last use and the maximum limit percentage.
   - `accountLabel` (`internal/application/overview.go`) returns alias, then e-mail, then id.
3. Persistence
   - `api_keys` (migrations.go, schemaV50 pools, schemaV51 forks). Key columns are listed in `keyColumns`, `scanKey` and the `SaveAPIKey` upsert (`internal/adapters/sqlite/keys.go`).
   - `group_limits` holds the group's rules. `syncKeyLimitsTx(key, rules)` makes `api_key_limits` (with counters) equal to the rules. Every key of a group gets the group's rules, and `payload.Limits` is ignored for grouped keys.
   - `DeleteAPIKey` soft-deletes a key with its forks.
   - The latest migration is schemaV55. `additiveMigrations` lists migrations that run while the previous version still serves.
4. Response and propagation
   - `KeyRequestRowOf(entry, scope)` is a two-way projection: the administrator gets every field, the owner gets the safe ones.
   - `saveKey` returns the plaintext key once on create, and `regenerateKey` returns the new one.
5. Frontend consumers
   - `auth-gate.tsx` reads `GET /api/key-reports/session` and shows `KeyReportsPage` → `KeyPage mode="owner"`.
   - `KeyPage` has `admin` and `owner` modes. `KeyCostByAccountSection` and `KeyLifetimeSection` are administrator-only.
   - The key editors are in `web/src/features/api-keys/components/`: `limit-rules-editor`, `request-pool-editor` and `model-multi-select`, which uses the admin `useModels`.
6. Validation
   - Go route tests use `wireFixture*` with temporary data. `key_page_owner_test.go` covers owner redaction and session rules.
   - `web/src/__integration__/go-runtime.test.ts` (`make test-web-contract`) drives the built binary with the admin cookie.
7. Specs
   - `openspec/specs/go-runtime/spec.md`: key-report requirements (lines 115, 1265, 2235–2300), groups (169–203), pools and forks (2987–3047).

## Use cases

### 1. Mark a key as its group's administrator

administrator key save with `groupAdmin` --validate the key can administer its group--> stored flag --report the role on the next session read--> group-admin session

Requirements:

  R1:
A key SHALL be a group administrator only when it is non-internal, non-deleted, not a fork and belongs to a group. The administrator SHALL set or clear `groupAdmin` through `POST /api/api-keys` and `PATCH /api/api-keys/{id}`. Setting it on an ungrouped key or a fork SHALL answer 400 `invalid_group_admin`. A group may have several administrator keys.

  R2:
When a key's group changes (single edit or bulk move) or is removed, its `groupAdmin` flag and its own limits SHALL be cleared unless the same single-edit request sets them again. The flag and the own limits SHALL be stored with the group they were granted for and SHALL apply only while that group is the key's current group, so a group change made by older code (a rollback past the additive migration 56) also ends them. Key lists, the key read and the administrator key page SHALL return `groupAdmin`.

  R3:
`GET /api/key-reports/session` SHALL return `role` (`owner` or `group_admin`) and, for a group admin, `group` `{id, name}`. The role SHALL be derived from the key on every read, so clearing the flag, disabling, expiring, deleting or rotating the key takes effect on the next request.

Execution Logic:
- The handler keeps the PATCH partial semantics of `saveKey`. It reads `groupAdmin` and `limitOverrides` as optional fields. When the stored group differs from the payload's group and a field is absent, the field is cleared.
- The store validates the flag with the key in the save transaction.
- The store keeps the flag as the group it was granted for (`group_admin_group_id`) and each own rule with its group. A key reads as a group administrator only while that group equals `group_id`, and only the own rules of its current group apply. Older code that changes `group_id` alone therefore voids both.

Files And Functions:
 - existing: internal/domain/models.go#APIKey - add `GroupAdmin bool`, `LimitOverrides []LimitRule`
 - planned: internal/adapters/sqlite/group_admin_schema.go#schemaV56 - `api_keys.group_admin_group_id`, table `api_key_limit_overrides` with the rules' group
 - existing: internal/adapters/sqlite/keys.go#SaveAPIKey - persist and validate the flag and overrides
 - existing: internal/adapters/sqlite/keys_bulk.go - bulk move clears the flag and overrides
 - existing: internal/adapters/httpapi/keys.go#Server.saveKey - optional fields and group-change clearing
 - existing: internal/adapters/httpapi/key_report_session.go - `role` and `group` in the session state

Tables:
api_keys (added column)
 - group_admin_group_id: TEXT NULL # the group the role was granted for; the key administers its group only while this equals group_id

Tests:
internal/adapters/httpapi/group_admin_test.go
 - description: the administrator marks a grouped key; a fork, an ungrouped key and an internal key are refused
   requirements: R1
 - description: moving a group-admin key to another group clears the flag and its own limits
   requirements: R2
 - description: a move by older code (group_id alone) ends the role and the own limits, and the key still saves
   requirements: R2, R3
internal/adapters/sqlite/key_limit_overrides_test.go
 - description: a key moved by a bare `group_id` update neither administers the new group nor carries the old group's own rules, and saves again
   requirements: R2
 - description: the session read reports `group_admin` with the group, and `owner` after the flag is cleared
   requirements: R3

### 2. Read the group as its administrator

group-admin session --authenticate the key and require the flag--> admin key with its group --read the group snapshot--> [group summary, group accounts, key page of a key in the group] --project for the group-admin scope--> redacted response

Requirements:

  R4:
Every route under `/api/key-reports/group` SHALL authenticate with the report-session cookie exactly like the owner routes (revalidation on every read, proxy IP allowlist, `Cache-Control: no-store`, `Vary: Cookie`, compression, cross-origin protection). It SHALL answer 403 `group_admin_required` when the key is not currently a group administrator. The group SHALL be the key's current group, never a client-supplied one.

  R5:
`GET /api/key-reports/group` with `start_date`, `end_date` and `timezone` (validated like the key page: at most 730 days, otherwise 400 `invalid_report_date_range`) SHALL return the following items.
- the group (id, name, limit rules, account count);
- the period summary with the previous-period comparison and daily totals (date and total only);
- one row per non-deleted, non-internal key in the group, forks included. Each row has: id, name, prefix, status, parent id, `groupAdmin`, `isCurrent`, expiry, creation, last use, allowed models, allowed reasoning efforts, own limits, request pool, period measures (requests, errors, cost), maximum limit percentage, and `editable`;
- the group's remaining pool;
- the model ids offered by the key editor;
- the models that accounts of the group currently get a substitute for (R18).

The summary SHALL take a fixed number of reads, independent of the number of keys.

  R6:
`GET /api/key-reports/group/accounts` SHALL return each non-deleted account of the group with: label, kind (`chatgpt` or `source`), plan, effective status, the 5-hour and weekly used percentage with reset time, and the models it gets a substitute for (R18). It SHALL NOT return account or source ids, e-mails, tokens, ChatGPT ids or base URLs.

  R7:
`GET /api/key-reports/group/keys/{id}/page` and `/requests` SHALL serve the key page in scope `group_admin` for any non-deleted, non-internal key of the group, and 404 `key_not_found` for any other id.
- Same parameters as the owner routes.
- On top of the owner's data, the page SHALL add: the serving account's label on each request (`accountLabel`), cost by account (label, requests, cost, share), lifetime totals, the pool, and the full same-group key list including forks.
- It SHALL still omit account and model-source ids, e-mails, plan types, client IPs, full user agents, conversation ids, error messages, assigned account ids and the shell status.

The target key SHALL be resolved on the server from the path id and the session's group.

  R8:
An account label SHALL be the account's alias when set. Otherwise it SHALL be the e-mail masked to its first two local characters, `…` and the domain (`ab…@example.com`). Otherwise it SHALL be `ChatGPT account`. A model source SHALL be labelled by its name wherever it is. A request or cost row served by a ChatGPT account outside the group's current membership SHALL carry the label `Other account`.

  R18:
Whether an account gets a substitute for a model SHALL be judged by R3 of `specs/substituted-model-routing.md` with the observations of all accounts, whatever the routing option is.
- `group.substitutedModels` of the summary SHALL list, in name order, each model that at least one ChatGPT account of the group gets a substitute for, with the number of the group's ChatGPT accounts by verdict: `substituted`, `genuine` and `unknown`.
- `substitutedModels` of an account SHALL list its models with `since` and `checkedAt`.
- Both SHALL be empty lists when there is nothing to report, and SHALL NOT name or count an account outside the group.

Execution Logic:
- `GroupAdminService.authorize(ctx, key)` reloads nothing new. The session already revalidated the key, so it checks `key.GroupAdmin && key.GroupID != nil && key.Fork == nil`.
- The summary validates the period with the key page's `newKeyPagePeriod`, then reuses `KeyUsageReportService.Report` with `GroupIDs = [group]` and keeps only each day's date and total. It adds key properties from `ListAPIKeysOfGroup`, the pool from `keyPagePool(group, entities, history)`, and the model list from the model catalog that the admin picker uses.
- The substitutes come from one more read, `ModelChecks("")`, in the summary and in the accounts list. `domain.ModelChecks.InGroup` counts the verdicts of the group's accounts per model.
- The accounts list is built from `OverviewEntities.Accounts`, filtered to `account_group_accounts` membership. Quotas go through the same effective-window helpers as the overview.
- The key page adds `domain.KeyPageGroupAdmin`. `buildKeyPage` treats it like the owner, except for the group list, pool, lifetime and labelled cost-by-account rows. `KeyRequestRowOf` fills only `AccountLabel` for this scope. `KeyAccountCostRow.AccountID` stays nil.

Types:
GroupAdminSession
 - authenticated: bool
 - role: string # owner | group_admin, present when authenticated
 - group: object|null # {id, name} for a group admin

GroupAdminSummary
 - generatedAt: time
 - group: object # {id, name, limits: LimitRule[], accountCount, substitutedModels: {model, substituted, genuine, unknown}[]}
 - period: ReportPeriod
 - summary: UsageMeasures
 - previous: UsageMeasures|null
 - daily: GroupAdminDay[] # {date, total}: totals only
 - keys: GroupAdminKey[]
 - pool: KeyPagePool|null
 - models: string[]

GroupAdminKey
 - id, name, prefix, status: string
 - parentId: string|null
 - groupAdmin, isCurrent, editable: bool
 - expiresAt, lastUsedAt: time|null
 - createdAt: time
 - allowedModels, allowedReasoningEfforts: string[]
 - limitOverrides: LimitRule[]
 - requestPool: RequestPool|null
 - measures: UsageMeasures
 - maxLimitPercent: number|null

GroupAdminAccount
 - label, kind, planType, status: string
 - primary, secondary: object|null # {usedPercent, resetAt}
 - substitutedModels: object[] # {model, since, checkedAt}

Tests:
internal/adapters/httpapi/group_admin_test.go
 - description: an owner session (key without the flag) gets 403 `group_admin_required` on every group route; a missing cookie gets 401
   requirements: R4
 - description: the summary lists the group's keys with period errors and excludes keys of other groups
   requirements: R5
 - description: the accounts list contains only group members with masked labels and no ids or e-mails
   requirements: R6, R8
 - description: the key page of another key in the group has `accountLabel`, `byAccount` labels and `lifetime` but no `accountId`, `clientIp`, `conversationId`, `useragent` or `errorMessage`; a key of another group answers 404
   requirements: R7, R8
 - description: an account of the group with a reduced value is marked in the list and counted in the summary by the full value of an account outside the group, which is neither named nor counted; both are empty after a full answer
   requirements: R18
 - description: a 730-day period opens the summary and a key page, a 731-day period is refused by both with the same error, and summary days carry no series
   requirements: R5

### 3. Manage the group's keys

group-admin write --authenticate and require the flag--> admin key --load the target and check it is editable--> editable key --apply the whitelisted fields within the group's ceiling--> saved key [with the new secret once]

Requirements:

  R9:
A group administrator SHALL be able to do the following.
- create a key in its own group with `POST /api/key-reports/group/keys`;
- change a key with `PATCH /api/key-reports/group/keys/{id}`;
- issue a new secret with `POST /api/key-reports/group/keys/{id}/regenerate`;
- delete a key with `DELETE /api/key-reports/group/keys/{id}`.

The write body SHALL be strict JSON and SHALL accept only `name`, `isActive`, `expiresAt`, `allowedModels`, `allowedReasoningEfforts`, `limitOverrides` and `requestPool`. Any other field SHALL answer 400 `invalid_request`. Create SHALL accept the same fields except `isActive`, and SHALL return the plaintext key once, as the administrator's create does. Regenerate SHALL also return the plaintext key once.

  R10:
A key SHALL be editable by a group administrator only when it is a non-deleted, non-internal key of the same group that is neither a fork nor a group-admin key; the caller's own key is therefore never editable. Writes to any other key of the group SHALL answer 403 `key_protected`. Writes to an id outside the group SHALL answer 404 `key_not_found`. The check SHALL be repeated in the write transaction. A change or deletion of a key that left the group or became protected after it was read SHALL answer 404 or 403. A change of a key whose stored settings, secret or role changed after it was read SHALL answer 409 `conflict`. Neither SHALL change the key, so a group administrator's write never undoes a concurrent administrator change.

  R11:
A key created by a group administrator SHALL belong to its group. It SHALL take the creator's source scope (`sourceAssignmentScopeEnabled`, assigned sources), usage sections, traffic class, transport policy override and enforced service tier. Every other administrator-only field SHALL keep its default. The group administrator SHALL NOT change a key's group, account or source scope, enforced model or effort, traffic class, usage sections or `groupAdmin`.

  R12:
Each create, change, regeneration and deletion SHALL be logged with the acting key id, the target key id and the action, without secrets.

Execution Logic:
- The use case runs in `application.GroupAdminService` through a `GroupAdminStore` port: get a stored key, create a key (`SaveAPIKey`), save a group key (`SaveGroupKey`) and delete a group key (`DeleteGroupKey`). It never calls the administrator handlers.
- Validation order: strict decode → authorize the session key → load the target (404) → `editable` (403) → apply the fields onto a copy of the stored key → `SaveGroupKey(group, prior, key)`. In the write transaction it re-reads the key, answers 404, 403 or 409 when the key left the group, became protected or differs from `prior` (ignoring the last use and limit counters), then validates the name, rules, pool and ceiling (400 or 422 as today) and writes. `DeleteGroupKey` re-checks the key in its write transaction the same way.

Files And Functions:
 - planned: internal/application/group_admin.go#GroupAdminService - authorize, Summary, Accounts, KeyPage, Requests, CreateKey, UpdateKey, RegenerateKey, DeleteKey
 - planned: internal/adapters/httpapi/group_admin.go#registerGroupAdminRoutes - routes under `/api/key-reports/group`
 - existing: internal/adapters/httpapi/key_report_session.go#keyReportFirewallPath - add the group routes
 - existing: internal/application/key_page.go#buildKeyPage - `group_admin` scope
 - existing: internal/domain/key_page.go#KeyRequestRowOf - `AccountLabel` for the group-admin scope
 - planned: internal/domain/group_admin.go#MaskedAccountLabel - labels of R8

Tests:
internal/adapters/httpapi/group_admin_test.go
 - description: create returns the secret once; the new key is in the group and has the creator's source scope; the secret authenticates a proxy request
   requirements: R9, R11
 - description: unknown fields such as `groupId` or `groupAdmin` answer 400 and change nothing
   requirements: R9, R11
 - description: the caller's own key, another group-admin key and a fork answer 403; a key of another group answers 404
   requirements: R10
 - description: disable, regenerate and delete end the target key's own report session; the history of a deleted key stays
   requirements: R9
 - description: an administrator move, flag or new secret that lands between the group administrator's check and write is kept; the write answers 404, 403 or 409
   requirements: R10
internal/adapters/sqlite/key_limit_overrides_test.go
 - description: `SaveGroupKey` and `DeleteGroupKey` on a stale copy after a move, a flag or a new secret answer `ErrKeyNotInGroup`, `ErrKeyProtected` or `ErrConflict` and change nothing
   requirements: R10

### 4. Give a grouped key its own limits below the group's

key save with own limits --validate each rule against the group's matching rule--> accepted own limits --merge with the group's rules--> effective key rules --sync the key's limit counters--> key limits

Requirements:

  R13:
A grouped key MAY have own limit rules (`limitOverrides`), set by the administrator or a group administrator. A rule with the same type, window and model filter as a group rule SHALL have a maximum no greater than the group's when the save adds it, raises it above its stored maximum or puts the key into another group; otherwise the save SHALL answer 400 `limit_above_group`. A rule without a matching group rule SHALL be accepted, because it only tightens. An ungrouped key with non-empty own limits SHALL answer 400 `invalid_limit`.

  R14:
The key's effective rules SHALL be the group's rules, each lowered to the matching own rule's maximum, plus the own rules without a matching group rule. They SHALL be recomputed whenever the key or its group's limits are saved. When the administrator later lowers a group rule below a stored own rule, the effective maximum SHALL be the group's. The stored own rule SHALL be kept, but it SHALL NOT raise the limit. A later save of the key that keeps or lowers that rule, such as disabling, renaming or regenerating it, SHALL succeed. Counters of unchanged rules SHALL be kept, as today.

Implementation Logic:
$$
\mathrm{effective}(k) = \{\, (t,w,m,\min(g, o_k(t,w,m))) : (t,w,m,g) \in G \,\} \cup \{\, r \in O_k : \nexists\, (t,w,m) \in G \,\}
$$
Here $G$ is the group's rules and $O_k$ is the key's own rules; $o_k = +\infty$ when there is no matching own rule. `domain.EffectiveKeyRules(group, own)` returns them in the group rules' order with the extra own rules after. `syncKeyLimitsTx` receives the merged rules at all three call sites. A save in the key's unchanged group validates with `domain.CheckOwnLimitsChange(group, stored, own)`: a rule above its group rule passes only when the stored rule with the same identity is at least as high. A new key or a new group uses `domain.CheckOwnLimits`.

Tables:
api_key_limit_overrides
 - api_key_id: TEXT NOT NULL # references api_keys(id)
 - group_id: TEXT NOT NULL # the group the rule was set for; it applies only while this equals the key's group_id
 - limit_type: TEXT NOT NULL
 - limit_window: TEXT NOT NULL
 - model_filter: TEXT NOT NULL DEFAULT ''
 - max_value: INTEGER NOT NULL # > 0
 - primary key: (api_key_id, limit_type, limit_window, model_filter)

Tests:
internal/domain/group_admin_test.go
 - description: merge keeps the lower maximum, adds unmatched own rules, and the group's maximum wins when it is lower than the own rule
   requirements: R14
internal/domain/group_admin_test.go
 - description: a stored rule kept or lowered above a lowered group passes `CheckOwnLimitsChange`; a raised or new rule above the group is refused
   requirements: R13, R14
internal/adapters/sqlite/key_limit_overrides_test.go
 - description: saving the group with a lower rule lowers the effective limit and keeps the stored own rule; an own rule above the group answers `limit_above_group`
   requirements: R13, R14
 - description: after the group is lowered below a stored own rule, disabling, rotating and renaming the key succeed; raising the rule or adding one above the group is refused
   requirements: R13, R14
internal/adapters/httpapi/group_admin_test.go
 - description: after the group is lowered below a stored own rule, both administrators can disable, rename and regenerate the key; raising the rule answers `limit_above_group`
   requirements: R13, R14

### 5. Show the group dashboard and the editors

key sign-in --read the session role--> [owner report page, group dashboard] --open a key--> group-mode key page

Requirements:

  R15:
After key sign-in the dashboard SHALL show the group dashboard when the session role is `group_admin`, and the owner key page otherwise. The group dashboard SHALL NOT mount the administrator navigation or issue requests outside `/api/key-reports/`. It SHALL contain the following parts.
- a group header with the group's current name from the polled summary and the sign-out action;
- the Keys view: period picker, KPIs, the group remaining, the keys table with create and per-key actions for editable keys, and the created-key dialog that shows the secret once;
- the Accounts view, which marks accounts that get a substitute with the models and dates (R18);
- in the Keys view, a notice above the period figures with the models of `group.substitutedModels` and the numbers of accounts, shown only when there are any;
- the key page in `group` mode.

A 401 SHALL end the session. A 403 `group_admin_required` SHALL re-read the session and fall back to the owner page.

  R16:
The key page in `group` mode SHALL render the owner sections plus the account column of requests, cost by account and lifetime totals. Its header SHALL show the group-admin actions (Edit, Disable or Enable, Regenerate, Delete) only for editable keys.

  R17:
The administrator key editor SHALL offer a «Group admin» switch for grouped non-fork keys. For grouped keys it SHALL offer an «Own limits» editor that shows the group's limits as the ceiling. This editor and the group administrator's editor SHALL block saving only for new or raised own rules above the ceiling; a stored rule above a group rule lowered since SHALL show as capped. The administrator key page and the Keys list SHALL mark group-admin keys.

Files And Functions:
 - existing: web/src/features/auth/components/auth-gate.tsx - route by role
 - planned: web/src/features/group-admin/ - api, schemas, hooks, group dashboard, keys table, accounts view, key editor dialog
 - existing: web/src/features/key-page/components/key-page.tsx - `group` mode
 - existing: web/src/features/api-keys/components/api-key-edit-dialog.tsx - group-admin switch and own limits
 - existing: web/src/features/api-keys/components/limit-rules-editor.tsx - reused with a ceiling

Tests:
 - description: auth gate shows the group dashboard for `group_admin` and the owner page for `owner`
   requirements: R15
 - description: the group key page shows the account column and lifetime and hides actions for non-editable keys
   requirements: R16
 - description: the admin editor sends `groupAdmin` and `limitOverrides` only for grouped keys
   requirements: R17
 - description: both editors keep Save for a stored own rule above a lowered group rule and block a raised one
   requirements: R17
 - description: the group header shows the summary's current group name after a rename
   requirements: R15
 - description: the notice and the account marks show the models, and neither appears without substitutes or with a server that does not send the fields
   requirements: R15
web/src/__integration__/go-runtime.test.ts
 - description: the administrator marks a key; the key signs in as group admin, reads the summary, the accounts and another key's redacted page, creates a key, gets 400 for an own limit above the group and deletes the key
   requirements: R15, R16

## Implementation checklist

1. [x] OpenSpec change `add-group-admin-keys`: proposal, tasks, and spec delta with the ADDED and MODIFIED requirements; validate strictly.
2. [x] Domain (R1, R8, R13, R14).
   - `APIKey.GroupAdmin` and `APIKey.LimitOverrides`.
   - `EffectiveKeyRules` and `LimitOverrideViolation`.
   - `MaskedAccountLabel`.
   - `KeyPageGroupAdmin` scope and `KeyRequestRow.AccountLabel`.
   - Unit tests.
3. [x] SQLite (R1, R2, R13, R14).
   - schemaV56 (additive): the `group_admin_group_id` column and the `api_key_limit_overrides` table, both bound to their group.
   - Key read and write of both fields; validation in `SaveAPIKey`.
   - Merged rules at the three sync sites; clearing on a group change and on bulk move.
   - Store tests and the schema version floor.
4. [x] Administrator API and session role (R1–R3): `saveKey` optional fields, key responses, session `role` and `group`; route tests.
5. [x] Group-admin use case and routes (R4–R12).
   - `GroupAdminService` with the summary, accounts, key page, requests and the four writes.
   - Routes under `/api/key-reports/group` and the firewall list.
   - Docstrings name the use-case steps.
   - Route tests.
6. [x] Dashboard (R15–R17).
   - Role routing.
   - The `group-admin` feature: dashboard, keys table, accounts, editor, created-key dialog.
   - `KeyPage` `group` mode.
   - Admin editor switch and own limits; markers on the key page and Keys list.
   - i18n (en, ko, zh-CN); vitest.
7. [x] Contract test in `go-runtime.test.ts` (R1, R3, R5–R7, R9, R13).
8. [x] Gates (`make check`, `make web-check`, `make web-deps build`, `make test-web-contract`) and browser check of the group dashboard on a local binary with temporary data.
9. [x] Release notes `go-v1.21.0`, archive the OpenSpec change and sync the delta, update this spec's checklist, merge and publish.
10. [x] Substituted models for group administrators (R18, OpenSpec change `show-substituted-models-to-group-admins`).
   - `domain.ModelChecks.InGroup`; `ModelChecks` in `GroupAdminStore`; the two fields.
   - The notice in the Keys view, the marks in the Accounts view, texts in three languages.
   - Domain, route, dashboard and contract tests; gates; release notes `go-v1.27.0`; archive the change.

## Open questions

None blocking.

## Decision log

- 2026-12-04: the owner chose:
  - key-based sign-in;
  - all four rights (key pages, summary, key management, accounts);
  - the serving account and lifetime totals as extended data;
  - own key limits below the group's limits;
  - masked account labels;
  - delete, models and efforts, and expiry as extra rights. Appointing other group admins stays with the administrator.
- Forks are read-only for a group admin. Their settings are bound to their parent and managed by the parent's holder through `/v1/key/forks`. The fork actor column only allows `owner` and `admin`.
- Group-admin keys are read-only for every group admin, including their own key. One group admin cannot lock out another, nor lock themselves out by disabling, shortening, rotating or deleting their own key. Their limits stay with the administrator.
- The request pool is a throttle, not a budget, and has no group-level ceiling. A group admin may set, change or remove it on editable keys.
- New keys inherit the creator's source scope and other administrator-only settings. A group admin can then not grant more model-source access (for example paid sources) than the administrator gave the group-admin key.
- Own limits are stored apart from the effective rules, and merged at sync time. A later group change by the administrator caps them without rewriting what the group admin set. A group change clears them because they are relative to the old group.
- Migration 56 is additive: older code ignores the column and the table. Rolling back drops the effect of own limits until the newer version runs again.
- 2026-12-04 (review): the role and the own rules store the group they were granted for (`group_admin_group_id`, `api_key_limit_overrides.group_id`). Older code that moves a key changes only `group_id`, which voids both, so a rollback cannot turn a key into another group's administrator. Moving such a key back to its original group with older code restores them; only newer code clears them on a move.
- 2026-12-04 (review): group-administrator writes re-check the target in the write transaction and refuse a stale copy with 409. A whole-row write from a copy read before an administrator change would otherwise undo a move, a flag or a new secret.
- 2026-12-04 (review): the ceiling applies to own rules a save adds or raises. A stored rule above a group rule lowered since stays and is capped, so disabling or rotating a leaked key never needs its limits edited first.
- 2026-12-04 verification:
  - gates passed locally: `make check`, `make web-check`, the build, and `make test-web-contract` (20 contract tests, the group-admin case included);
  - a browser check on a local binary with synthetic data confirmed the dashboard: summary, key page with masked and "Other account" labels and a $10/day own limit, and the accounts view;
  - a review workflow (four reviewers, a skeptic per dimension, one fixer) confirmed 10 of 15 findings, and all 10 are fixed with regression tests;
  - the Accounts-tab highlight seen once in the browser check did not reproduce in review.
- 2026-12-26: the owner asked for the sign of silent routing on the group administrator's report page. It is shown twice: as a notice in the report, which opens first, and at the account, where the administrator of the pool sees it too. Mapping was skipped: both routes, the verdict and the mark exist, and this change joins them.
- 2026-12-26: the notice counts accounts without a verdict separately. Otherwise «1 weaker, 1 full» in a group of three would read as a complete picture.
- 2026-12-26: requests are not marked. `account_model_checks` keeps the latest value per account and model, so a mark on an old request would be a guess.
- 2026-12-26 (review): accounts without a verdict are «not known», not «no recent answer». Answers in chats with audio or with an own `top_p` are left out of the evidence, so such an account may have answered a minute ago.
- 2026-12-26 verification: all gates passed locally; a browser check on a local binary with made-up accounts showed the notice and the marks in light and dark and on a phone. A review workflow (three reviewers, a skeptic per dimension) confirmed that one wording defect.
