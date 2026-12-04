## ADDED Requirements

### Requirement: API keys can be group administrators

The administrator SHALL be able to mark a key as its group's administrator with `groupAdmin` on `POST /api/api-keys` and `PATCH /api/api-keys/{id}`. Only a non-internal, non-deleted key that belongs to a group and is not a fork SHALL be a group administrator; setting `groupAdmin` on an ungrouped key or a fork SHALL answer 400 `invalid_group_admin`. A group MAY have several administrator keys. When a key's group changes or is removed, by a single edit or a bulk move, its `groupAdmin` flag and its own limits SHALL be cleared unless the same single edit sets them again. The flag and the own limits SHALL be stored with the group they were granted for and SHALL apply only while that group is the key's current group, so a group change made by a version without them, for example after a rollback, also ends them. Key lists, the key read and the administrator key page SHALL return `groupAdmin`, and the administrator key editor SHALL offer the switch for grouped non-fork keys.

`GET /api/key-reports/session` SHALL return `role` (`owner` or `group_admin`) and, for a group administrator, `group` with its id and name. The role SHALL be derived from the current key on every read, so clearing the flag, disabling, expiring, deleting or rotating the key SHALL take effect on the next request.

#### Scenario: Mark a key
- **WHEN** the administrator sets `groupAdmin` on a grouped key and its holder signs in with the key
- **THEN** the session read reports `role: group_admin` with the group and the dashboard shows the group dashboard

#### Scenario: Refused targets
- **WHEN** the administrator sets `groupAdmin` on an ungrouped key or a fork
- **THEN** the save answers 400 `invalid_group_admin` and nothing changes

#### Scenario: An older version moves the key
- **WHEN** a version without group administrators moves a group-administrator key with own limits to another group or out of every group
- **THEN** after the upgrade the session read reports `role: owner`, every group route answers 403 `group_admin_required`, the old own limits no longer apply and the key can be saved again

#### Scenario: The flag is cleared mid-session
- **WHEN** the administrator clears the flag while the holder's group dashboard is open
- **THEN** the next group route answers 403 `group_admin_required` and the dashboard falls back to the owner key page

### Requirement: Group administrators read their group

Every route under `/api/key-reports/group` SHALL authenticate only with the report-session cookie like the owner key page routes: revalidation of the key on every read, the proxy IP allowlist, cross-origin protection, `Cache-Control: no-store`, `Vary: Cookie` and compression. It SHALL answer 403 `group_admin_required` when the key is not currently a group administrator, and the group SHALL always be the key's current group, never one the client selects.

`GET /api/key-reports/group` with `start_date`, `end_date` and `timezone`, validated like the key page (at most 730 days, otherwise 400 `invalid_report_date_range`), SHALL return, in a fixed number of reads independent of the number of keys, the group with its limit rules and account count, the period summary with the previous period and daily totals (each day with its date and total only), one row per non-deleted, non-internal key of the group (forks included) with its properties, own limits, request pool, period requests, errors and cost, last use, maximum limit percentage and whether the caller may change it, the group's remaining pool and the model ids of the key editor.

`GET /api/key-reports/group/accounts` SHALL return each non-deleted account of the group with its label, kind (`chatgpt` or `source`), plan, effective status and the 5-hour and weekly used percentage with its reset, and SHALL NOT return account or source ids, e-mails, tokens, ChatGPT ids or base URLs.

`GET /api/key-reports/group/keys/{id}/page` and `/requests` SHALL serve the key page of any non-deleted, non-internal key of the group with the owner parameters, and 404 `key_not_found` for any other id. They SHALL add to the owner's data the account label of each request, cost by account with labels, lifetime totals, the pool and the same-group key list including forks, and SHALL still omit account and model-source ids, e-mails, plan types, client IPs, full user agents, conversation ids, error messages, assigned account ids and the shell status.

An account label SHALL be the account's alias when set, otherwise its e-mail masked to the first two local characters, `…` and the domain, otherwise `ChatGPT account`; a model source SHALL be labelled by its name; a row served by a ChatGPT account outside the group's current membership SHALL be labelled `Other account`.

#### Scenario: Owner keys cannot read the group
- **WHEN** a key without the flag calls any group route with its report session
- **THEN** it receives 403 `group_admin_required`, and a request without the cookie receives 401

#### Scenario: Another key's page is redacted
- **WHEN** a group administrator reads the page and requests of another key of its group
- **THEN** the JSON contains `accountLabel`, labelled `byAccount` rows and `lifetime`, and no `accountId`, `clientIp`, `conversationId`, `useragent` or `errorMessage`

#### Scenario: A key of another group
- **WHEN** a group administrator passes the id of a key outside its group
- **THEN** the page, requests and every write answer 404 `key_not_found`

#### Scenario: Masked accounts
- **WHEN** a group account has no alias and the e-mail `alexander@example.com`
- **THEN** the accounts list and request rows label it `al…@example.com`

### Requirement: Group administrators manage their group's keys

A group administrator SHALL create a key in its group with `POST /api/key-reports/group/keys`, change one with `PATCH /api/key-reports/group/keys/{id}`, issue a new secret with `POST /api/key-reports/group/keys/{id}/regenerate` and delete one with `DELETE /api/key-reports/group/keys/{id}`. Write bodies SHALL be strict JSON accepting only `name`, `isActive` (not on create), `expiresAt`, `allowedModels`, `allowedReasoningEfforts`, `limitOverrides` and `requestPool`; any other field SHALL answer 400 `invalid_request` and change nothing. Create and regenerate SHALL return the plaintext key once.

Only a non-deleted, non-internal key of the same group that is neither a fork nor a group-administrator key SHALL be changeable; the caller's own key is therefore never changeable. Writes to other keys of the group SHALL answer 403 `key_protected`. The changeable check SHALL be repeated in the write transaction: a change or deletion of a key that left the group or became protected after it was read SHALL answer 404 `key_not_found` or 403 `key_protected`, and a change of a key whose stored settings, secret or role changed after it was read SHALL answer 409 `conflict`; neither SHALL change the key, so a group administrator's write never undoes a concurrent administrator change. A created key SHALL belong to the caller's group and SHALL take the caller's model-source scope, usage sections, traffic class, transport policy override and enforced service tier; other administrator-only fields SHALL keep their defaults. A group administrator SHALL NOT change a key's group, account or source scope, enforced model or effort, traffic class, usage sections or `groupAdmin`. Every write SHALL be logged with the acting key id, the target key id and the action, without secrets. Disabling, rotating or deleting a key SHALL end that key's own report sessions as today.

#### Scenario: Create a key
- **WHEN** a group administrator creates a key with a name and own limits within the group's limits
- **THEN** the response carries the secret once, the key belongs to the group with the caller's source scope, and the secret authenticates proxy requests

#### Scenario: Protected keys
- **WHEN** a group administrator tries to disable its own key, another group-administrator key or a fork of its group
- **THEN** the write answers 403 `key_protected` and the key is unchanged

#### Scenario: A concurrent administrator change
- **WHEN** the administrator moves a key to another group, marks it as a group administrator or regenerates it while a group administrator's change or deletion of that key is in flight
- **THEN** the group administrator's write answers 404 `key_not_found`, 403 `key_protected` or 409 `conflict`, and the key keeps the administrator's group, flag and new secret

#### Scenario: Forbidden fields
- **WHEN** a write body contains `groupId` or `groupAdmin`
- **THEN** it answers 400 `invalid_request` and nothing changes

### Requirement: A grouped key can have its own limits below the group's

A grouped key MAY have own limit rules, `limitOverrides`, set by the administrator or a group administrator. An own rule with the same type, window and model filter as a group rule SHALL have a maximum no greater than the group rule's when the save adds it, raises it above its stored maximum or puts the key into another group; otherwise the save SHALL answer 400 `limit_above_group`. An own rule without a matching group rule SHALL be accepted. An ungrouped key with own rules SHALL answer 400 `invalid_limit`. The key's effective limits SHALL be the group's rules, each lowered to the matching own rule's maximum, plus the own rules without a matching group rule; they SHALL be recomputed whenever the key or its group's limits are saved, keeping the counters of unchanged rules. When the administrator later lowers a group rule below a stored own rule, the group's maximum SHALL apply and the stored own rule SHALL be kept without raising the limit; a later save of the key that keeps or lowers that rule, such as disabling, renaming or regenerating the key, SHALL succeed. The key read and key list of `/api/api-keys`, their write answers, the key page's key in every mode and the group administrator's key rows SHALL return `limitOverrides`. The administrator key editor SHALL edit them for grouped keys with the group's limits shown as the ceiling, and both key editors SHALL refuse only new or raised own rules above the ceiling.

#### Scenario: Tighter own limit
- **WHEN** the group allows $50 per week and a key's own rule allows $10 per week
- **THEN** the key's weekly cost limit is $10 and the other keys keep $50

#### Scenario: Own limit above the group
- **WHEN** a save sets an own weekly rule of $80 on a key whose group allows $50 per week
- **THEN** it answers 400 `limit_above_group`

#### Scenario: The group is lowered later
- **WHEN** the administrator lowers the group's weekly cost limit to $5 while a key's own rule is $10
- **THEN** the key's effective weekly limit is $5 and its own rule is still returned as $10
- **AND** disabling, renaming or regenerating the key through either administrator's routes succeeds and keeps the own rule
- **AND** raising the own rule to $11 answers 400 `limit_above_group`

## MODIFIED Requirements

### Requirement: API-key holders can view only their own read-only reports

The dashboard sign-in screen SHALL offer administrator and API-key report access at the same entry point, without a separate key-login page. The former `/key-reports` entry SHALL redirect to the common dashboard entry. Administrator password/TOTP, bootstrap and explicitly configured authentication modes SHALL retain their existing authorization rules. A valid active, unexpired, non-internal API key SHALL authenticate report reads without administrator authentication; an exhausted generation quota SHALL NOT prevent those reads. `GET /v1/usage/reports` and its trailing-slash equivalent SHALL remain bearer-only and bind every traffic aggregate, comparison period and model/client distribution to the authenticated key on the server, not to client-selected key/account identifiers. Unsupported scope selectors SHALL be rejected. The response SHALL expose only scoped traffic reports, the caller's current personal limits, and the separately specified safe same-group limit summaries, without account identities, credentials or diagnostic payloads. Report reads SHALL use no-store caching and MUST NOT consume key quota, mutate limit counters or reservations, create administrator sessions or grant mutation access. Only a key that is currently its group's administrator SHALL read and change its own group, and only through the group-administrator routes under `/api/key-reports/group`; no other report route grants mutation. Key-report mode MUST NOT mount the administrator navigation or issue administrator data requests; public authentication-session reads MAY determine the available sign-in flow.

Browser sign-in SHALL exchange the API key for a separate authenticated-encrypted HttpOnly report-session cookie, never persist the original API key in cookies, URLs, local/session storage or query caches. The cookie SHALL be host-only, restricted to report-session routes, SameSite protected and Secure on HTTPS using the existing trusted-proxy policy. Its lifetime SHALL use the configured dashboard session lifetime with the existing remote cap, bounded by the key expiry. Reloading the page or restarting the server with the same persistent encryption key SHALL restore an unexpired report session without re-entering the API key. Report cookies SHALL authorize only cookie-specific report routes and MUST NOT substitute for bearer credentials or administrator authentication. Session creation and logout SHALL retain cross-origin protection; creation and report reads SHALL retain proxy IP allowlist enforcement. The server SHALL revalidate the current key's active/expiry/internal status and credential fingerprint on every session/report read.

Successful logout SHALL delete the report cookie, cancel outstanding reads, clear the report cache and return to an empty common login form without altering administrator cookies. Revocation, deletion, credential rotation or expiry SHALL hide previously loaded report data on the next authorization check and require signing in again. Network and server failures SHALL show a retryable error without clearing the session or treating the failure as a logout. Switching sign-in methods SHALL clear abandoned credential drafts; method switching SHALL be disabled while a session-creation request is pending so a late response cannot create an abandoned login.

#### Scenario: Choose a sign-in method on the same screen
- **WHEN** an unauthenticated visitor opens the dashboard
- **THEN** administrator and API-key sign-in methods are available without leaving the common screen
- **AND** a successful key login shows only its read-only report and permitted limit summaries, or the group dashboard for a group-administrator key, while password login retains the administrator and TOTP flows
- **AND** an old `/key-reports` bookmark reaches the common entry instead of a separate key form

#### Scenario: Two keys use the same account
- **WHEN** a holder authenticates with key A while both A and B have requests on the same account
- **THEN** current traffic totals, previous-period comparison, daily rows and distributions include only A
- **AND** changing query parameters cannot reveal B's report or upstream account identities
- **AND** B's personal limit summary is visible only when B belongs to A's current group

#### Scenario: Invalid credentials and read-only access
- **WHEN** credentials are absent, invalid, internal, disabled or expired, including from loopback with proxy authentication disabled
- **THEN** report access is rejected regardless of administrator cookies
- **AND** the report route accepts no mutation methods and the key does not authorize administrator APIs
- **AND** a report cookie alone cannot authenticate bearer report or generation routes

#### Scenario: Reload and restart keep report access
- **WHEN** a signed-in holder reloads the dashboard before session expiry, including after a server restart retaining its data and encryption key
- **THEN** only that holder's report surface is restored without another API-key entry
- **AND** subsequent report requests use the restricted cookie, not the original API key

#### Scenario: Logout or revoke the key
- **WHEN** the holder successfully logs out or a later session/report check detects key revocation, deletion, credential rotation or expiry
- **THEN** reports and limit summaries are no longer displayed and the common login offers an empty key field
- **AND** a page reload does not restore logged-out access
- **AND** no previous session's reports or group summaries can be shown after signing in with a different key

#### Scenario: Transient failure is not logout
- **WHEN** session restoration, report loading or logout fails due to a network or server error
- **THEN** the UI shows a retryable error without discarding the report session or claiming successful logout

#### Scenario: Switch sign-in methods safely
- **WHEN** a visitor changes sign-in methods before submitting credentials
- **THEN** the abandoned draft is cleared
- **WHEN** a key session-creation request is pending
- **THEN** method switching is disabled until it completes

#### Scenario: Firewall and cross-origin protections remain effective
- **WHEN** a disallowed client tries to create a report session or read reports
- **THEN** the request is denied without bypassing the proxy allowlist
- **AND** session status and logout remain usable without granting report data or blocking administrator repair
- **WHEN** a cross-origin browser request attempts session creation or logout

### Requirement: The key page is one dashboard component for the administrator and the owner

The administrator page `/keys/:id` and the key owner's page after key sign-in and the key page a group administrator opens from its group dashboard SHALL be one React component with an administrator, an owner and a group mode. It SHALL show, in order: the header (name, prefix, status, group, created, last used, expiry), one period picker (Today, 7 days by default, 30 days, 90 days, custom up to 730 days) reflected as `from` and `to` in the URL, the current limits with the pool or group remaining, the period KPIs with the previous-period comparison, usage by day and model, errors by code, latency per day, user agents, recent requests with an errors-only toggle and "load more", and the key properties; the administrator mode adds the actions Edit, Edit limits or Open group limits, Move to group, Disable or Enable, Regenerate, Reset period (for a grouped key, naming the whole group), Delete and Copy owner link, the account, client IP and conversation of each request with its details, cost by account and lifetime totals labelled "Lifetime". The page SHALL poll its page endpoint every 60 seconds while visible only when the period includes today. The group mode SHALL add to the owner sections the account label of each request, cost by account and lifetime totals, and SHALL show Edit, Disable or Enable, Regenerate and Delete only for keys the group administrator may change. The owner and group modes SHALL NOT mount the administrator navigation or issue administrator requests, SHALL end the session on a 401 like the key report and SHALL keep showing the previous data with a retryable error on other failures.

#### Scenario: Historical period does not poll

- **WHEN** the operator selects a period that ends yesterday
- **THEN** the page endpoint is requested once and not polled

#### Scenario: Owner mode

- **WHEN** a key owner signs in with the key
- **THEN** the key page renders without the administrator navigation, actions, account columns, cost by account or lifetime totals, and no `/api/` request outside `/api/key-reports/` is made

#### Scenario: Group mode

- **WHEN** a group administrator opens a key of its group
- **THEN** the key page shows the account label of each request, cost by account and lifetime totals without account ids, and no `/api/` request outside `/api/key-reports/` is made
