## MODIFIED Requirements

### Requirement: Group administrators read their group

Every route under `/api/key-reports/group` SHALL authenticate only with the report-session cookie like the owner key page routes: revalidation of the key on every read, the proxy IP allowlist, cross-origin protection, `Cache-Control: no-store`, `Vary: Cookie` and compression. It SHALL answer 403 `group_admin_required` when the key is not currently a group administrator, and the group SHALL always be the key's current group, never one the client selects.

`GET /api/key-reports/group` with `start_date`, `end_date` and `timezone`, validated like the key page (at most 730 days, otherwise 400 `invalid_report_date_range`), SHALL return, in a fixed number of reads independent of the number of keys, the group with its limit rules and account count, the period summary with the previous period and daily totals (each day with its date and total only), one row per non-deleted, non-internal key of the group (forks included) with its properties, own limits, request pool, period requests, errors and cost, last use, maximum limit percentage and whether the caller may change it, the group's remaining pool, the model ids of the key editor and the models that accounts of the group currently get a substitute for.

`GET /api/key-reports/group/accounts` SHALL return each non-deleted account of the group with its label, kind (`chatgpt` or `source`), plan, effective status, the 5-hour and weekly used percentage with its reset and the models the account currently gets a substitute for, and SHALL NOT return account or source ids, e-mails, tokens, ChatGPT ids or base URLs.

Whether an account gets a substitute SHALL be judged as for the administrator, including the answers of accounts outside the group and whatever `avoidSubstitutedModels` is. The summary SHALL return per such model, in name order, the number of the group's ChatGPT accounts that get the substitute (`substituted`), that get the genuine model (`genuine`) and about which nothing current is known (`unknown`), in `group.substitutedModels`. The accounts list SHALL return per account `substitutedModels` with `model`, `since` and `checkedAt`. Both SHALL be empty lists when there is nothing to report. The group dashboard SHALL show the summary's models as a notice above the period figures, and mark the accounts in its accounts list with the models, since when and when each was last seen.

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

#### Scenario: An account of the group gets a weaker model
- **GIVEN** an account of the group that answers `gpt-6.3-astra` with a reduced value and an account outside the group that answers it with a full one
- **WHEN** the group administrator opens the group dashboard
- **THEN** the report shows a notice with `gpt-6.3-astra` and one affected account, and the accounts list marks that account
- **AND** nothing names or counts the account outside the group

#### Scenario: The genuine model returns to the group
- **WHEN** the affected account answers the model with a full value again
- **THEN** the notice and the mark are gone with the next read
