# Astra requests avoid accounts that get a weaker model

- Last edited with skill pack: `0.2.2`

## Title and scope

ChatGPT answers `gpt-6.3-astra` with a weaker model on some accounts and still names it `gpt-6.3-astra`. codex-lb recognizes such an account by the `top_p` of its ordinary answers, shows it in the dashboard, and sends Astra requests, new and existing chats alike, to accounts that get the real model while there are any. An account that therefore gets no Astra traffic is asked with one tiny text request every three hours, so that it returns once OpenAI restores the model. A paused account is asked the same way about every model that can be judged, so that its operator sees when the real models are back.

## Planning anchor

- Entrypoints:
  - `internal/application/proxy.go#Proxy.Respond`, the turn of every client route;
  - `internal/application/response_ownership.go#Proxy.accountCandidates` and `internal/application/account_admission.go#Proxy.admittedAccount`, the only selection of new work;
  - `GET /api/accounts`, the dashboard's account list.
- Owner decisions, 2026-12-24: «Да, добавь» to a check every few hours, a mark in the dashboard and Astra requests on accounts with the real model; then «аудио уже не подтверждает, они сделали считывание аудио через астру, а текст роутится на луну», so the sign must come from text.
- Evidence, 2026-12-24, read-only on production (numbers only):
  - of 104 stored error records of `gpt-6.3-astra` with a response object, 102 have `top_p` 1.0 and the header `x-codex-safety-buffering-enabled: true`, 2 have 0.98 and no header. The two signs agree in every record, at efforts from medium to max;
  - 0.98 came from an account that other checks had found to answer like Luna; 1.0 came from both Pro Lite accounts, among others;
  - `gpt-6.2-sol` on one Pro account answered with 1.0 until 2026-12-23 21:13 CET and with 0.98 on 2026-12-24. The value belongs to an account and changes over time;
  - `gpt-5.6-luna` and `gpt-6-luna` always answer with 0.98. `gpt-6-astra` and `gpt-6.1-sol` have only been seen with 0.98, so a fixed threshold would accuse healthy accounts;
  - no client of this installation sets `top_p`.
- Rejected signs: audio input tokens (audio is now read by the real model or dropped silently), the header alone (false alarms on `gpt-6.2-sol`), the step between "random" numbers (depends on the effort, and the ranges of Astra and Luna nearly touch).
- Changed assumption: «A conversation leaves a usable account only after a refusal». An Astra chat now also leaves an account that gets a weaker model, once, before anything is sent.
- Non-local: upstream result, finalization, SQLite schema, account selection, replay, a background job, settings, accounts API, dashboard, the AGENTS.md failover invariant, OpenSpec and release notes.
- OpenSpec change `avoid-substituted-models`: ADDED «An account that gets a substituted model is recognized and avoided»; MODIFIED «Preserve active owner continuity and distinguish quota errors» and «The account list is read in a fixed number of statements».
- OpenSpec change `check-models-on-paused-accounts` (2026-12-28): MODIFIED «An account that gets a substituted model is recognized and avoided» for paused accounts.
- Impacted specs in `specs/`:
  - `specs/audio-capable-routing.md`: audio refusals are handled as before. Action: `reuse`.
  - `specs/chat-account-continuity.md`: the rules for a replay on another account are reused as they are. Action: `reuse`.
  - `specs/sticky-only-accounts.md`: a sticky-only account keeps its conversations. Action: `reuse`.

## Connected groups or observed existing logic

### Connected groups

1. Upstream result
   - `internal/adapters/provider/chatgpt_request.go#Adapter.callChatGPT` sees every event and the terminal response of both transports, also for requests that do not stream.
2. Entry and orchestration
   - `Proxy.Respond` treats an owner with `QuotaRefused` as one that must be left: it loads the history, selects another account, builds the body with `replayBody` and drops the turn state.
3. Selection
   - `accountCandidates` filters eligible accounts; `admittedAccount` keeps those with free capacity and lets `chooseAccount` apply policies, resets, affinity and the strategy.
4. Persistence
   - `FinalizeResponse` commits one job per turn; its steps after settlement run under savepoints.
   - Migration 58 is the latest. `additiveMigrations` run while the previous version still serves.
5. Synthetic requests
   - `WarmupService.ExecuteWarmupForGeneration` sends one pinned, accounted request of kind `warmup`, which reports leave out.
6. Dashboard
   - `ListAccountViews` reads all accounts in a fixed number of statements. `runtime_settings` holds one column per setting.

## Use cases

### 1. Recognize the model an account gets

successful text answer of a ChatGPT account --read `top_p` of its response object--> observation --store it with the settlement--> latest value per account and model --compare it with the other accounts--> verdict [genuine, substituted, unknown]

Requirements:

  R1:
The runtime SHALL take `top_p` from the response object of the first startup event that has it, else from the terminal response. Only a successful answer of a ChatGPT account with output tokens counts. A request with audio, also in its history, a request whose earlier turns only the provider knows, and a request that sets `top_p` itself SHALL NOT count.

  R2:
The store SHALL keep one record per account and model with the account generation, the latest value, when its request was sent, and since when the value has been full (1 or more) or reduced (below 1). An answer to a request that was sent earlier than the recorded one, or by a former generation of the account, SHALL NOT change the record. A record with an unchanged value SHALL be rewritten at most every 10 minutes. A failure to store it SHALL NOT affect the answer, its accounting or its ownership.

  R3:
An account gets the genuine model when its latest value is full, and a substituted one when it is reduced and some account, itself included, has answered the same model with a full value within the last 30 days. Values older than 24 hours or of a former generation say nothing. Without a full value from any account nothing SHALL be reported.

Tables:
account_model_checks
 - account_id TEXT, model TEXT: primary key; the account is a foreign key with cascade
 - generation INTEGER: the account generation of the observation
 - top_p REAL: the latest value
 - observed_at INTEGER: when the observed request was sent
 - changed_at INTEGER: since when the value is full or reduced
 - full_at INTEGER NULL: the last full value, the evidence for other accounts
runtime_settings
 - avoid_substituted_models INTEGER NOT NULL DEFAULT 1

Files And Functions:
 - existing: internal/domain/model_check.go - observation, record and verdict
 - existing: internal/adapters/sqlite/model_checks_schema.go, model_checks.go - migration 59 and storage
 - existing: internal/adapters/provider/served_model.go, chatgpt_request.go#Adapter.callChatGPT - `ResponseResult.TopP`
 - existing: internal/application/substituted_models.go#observedModel - which answers count
 - existing: internal/adapters/sqlite/finalize.go#Store.FinalizeResponse - isolated step
 - existing: internal/application/warmups.go#WarmupService - the same observation for synthetic requests

Tests:
internal/domain/model_check_test.go
 - description: verdicts for full, reduced, stale, former-generation and never compared values
   requirements: R3
internal/adapters/sqlite/model_checks_test.go
 - description: a delayed answer and a former generation change nothing; an unchanged value is rewritten only after 10 minutes; the time of change survives rewrites
   requirements: R2
 - description: migration 59 on a database of schema 58 keeps the settings and turns the option on
   requirements: R2
internal/adapters/httpapi/model_check_test.go
 - description: through the real provider adapter the value comes from the startup event and from the terminal response, over SSE, WebSocket and without streaming; audio, audio in a history that only the provider knows, a client's `top_p` and a failed answer do not count
   requirements: R1

### 2. Prefer accounts with the real model for new work

Astra request without an owner --list the permitted accounts with free capacity--> candidates [some do not get a substitute --drop the substituted ones--> better candidates, all are substituted --keep all--> same candidates] --select as usual--> selected account

Requirements:

  R4:
While the option is on, new work for a model whose name ends in `-astra` SHALL NOT select an account with a substituted model as long as another candidate with free capacity remains. The rule SHALL apply before manual priorities, resets, prompt-cache affinity and the routing strategy, and also to turns that leave an account after a refusal and to compactions without an owner. It SHALL NOT refuse or delay a request.

Tests:
internal/application/model_check_test.go
 - description: a substituted account loses to a genuine and to an unknown one, wins when the others are full, and is used when nothing else is permitted
   requirements: R4
internal/adapters/httpapi/model_check_test.go
 - description: after one answer of each account a new Astra chat goes to the genuine account, a Sol chat is not steered, and with the option off nothing is
   requirements: R4

### 3. Move an existing chat once

Astra turn whose owner gets a substitute --look for a genuine account with free capacity--> [found and the conversation can be rebuilt --send it there--> chat with a new owner, otherwise --send it to the owner--> unchanged chat]

Requirements:

  R5:
The turn SHALL be rebuilt by the rules of a quota replay and sent to an account that is not sticky-only, gets the genuine model and whose usage is within the reallocation thresholds of sticky sessions. It SHALL be decided before anything is sent; a request that was sent SHALL NOT be repeated because of a substitution.

  R6:
The chat SHALL stay with its owner when the owner is sticky-only, when the request or the response it names is bound to the account, when the conversation requires a capability, when the turn is a compaction, when the conversation cannot be rebuilt, or when no such account is free at once. It SHALL also stay when the owner is not a candidate for new work itself: a turn that the other account refuses must be able to return to it. None of these SHALL fail or delay the turn. A refused turn SHALL return to the owner with the owner's admission rights. After a moved turn that failed without a refusal of quota or audio, the chat SHALL stay with its owner for 5 minutes, so that the client's retry is answered there, and no other chat SHALL be moved to the account that failed. No chat SHALL be moved to an account that a chat left because of a substitute within the last 3 hours.

Tests:
internal/adapters/httpapi/model_check_test.go
 - description: a chat over HTTP and one over WebSocket with `previous_response_id` continue on the genuine account with their whole history once and without encrypted reasoning, and stay there
   requirements: R5
 - description: a sticky-only owner or target, a bound conversation, a missing history, an owner that seems used up, a full genuine account and one near its limit keep the chat where it is
   requirements: R5, R6
 - description: after a failed move, a timeout included, the retry is answered by the owner, also with several genuine accounts; a busy owner takes a refused turn back at once; values that change back and forth move a chat once; an account that refuses audio gets a chat with audio once
   requirements: R5, R6

### 4. Ask accounts that get no Astra traffic

```text
| every 10 minutes: accounts with quota left
[
  active --keep the `-astra` models it gets a substitute for--> models to check,
  paused --keep the models whose answers can be judged--> models to check
]
  --keep those without an answer for 3 hours--> due models --send one short text request each--> new observation |
```

Requirements:

  R7:
While the option is on, the runtime SHALL send an active ChatGPT account with quota left one short text request with effort `low` for each `-astra` model that it got a substitute for and that it has not answered for 3 hours. The requests SHALL be sent one after another and accounted like warm-ups. After a failed request the same account and model SHALL be left alone for 30 minutes. An active account with traffic, with the genuine model or without a verdict SHALL NOT be asked.

  R9:
While the option is on, a paused ChatGPT account whose last known usage leaves quota or purchased credits SHALL be asked with the same request about every model that its current generation has answered and that some account, itself included, answered with a full value within the last 30 days. The name of the model, the account's own latest value and the age of that value SHALL NOT matter. A model SHALL be asked about when it has not been answered for 3 hours, and at most once in 3 hours whatever the outcome, except that a restart or update forgets the attempts that got no answer. The account SHALL stay paused and get no other request.

Files And Functions:
 - existing: internal/application/model_rechecks.go#ModelRecheckService.recheck - the job
 - existing: internal/domain/model_check.go#ModelChecks.Comparable - the models of an account whose answers can be judged

Tests:
internal/application/model_check_test.go
 - description: of the active accounts only due and substituted ones with quota left are asked; a failure is not repeated at once; nothing is sent with the option off
   requirements: R7
 - description: a paused account is asked about Astra and Sol, after a good, a bad and a very old answer; a model nobody answers in full, a former generation, a recent answer and a used up week keep it silent; a failure is repeated only after 3 hours; purchased credits keep a used up account askable
   requirements: R9
 - description: slow answers do not shorten the time between two requests to an account and model
   requirements: R7, R9
internal/adapters/httpapi/model_check_test.go
 - description: with the real store and provider adapter a paused account gets one request per model, stays paused, and its mark follows the answer
   requirements: R9

### 5. Show it in the dashboard

account list --compute the verdicts--> `substitutedModels` per account --render--> mark in the table and details in the sheet

Requirements:

  R8:
`GET /api/accounts` SHALL list per account the models it gets a substitute for, any model and not only Astra, with the time since when and the time of the last check. The read SHALL stay at a fixed number of statements. The dashboard SHALL, whatever the option is, mark such an account in the table and explain it in the detail sheet. The option SHALL be a switch in the routing settings, on by default. Group administrators see their group's part by R18 of `specs/group-admin-keys.md`.

Tests:
internal/adapters/httpapi/accounts_list_test.go
 - description: the list names the model, `since` and `checkedAt`, and an empty list otherwise
   requirements: R8
web/src/features/accounts/components/accounts-page.test.tsx, substituted-models.test.tsx; web/src/features/settings/components/routing-settings.test.tsx
 - description: the mark, the explanation and the switch
   requirements: R8

## Implementation checklist

1. [x] OpenSpec change `avoid-substituted-models` and the AGENTS.md failover invariant.
2. [x] Observation: provider result, domain verdict, migration 59, storage and finalization (R1 to R3).
3. [x] Selection of new work (R4) and the move of existing chats (R5, R6).
4. [x] Recheck job and the option (R7).
5. [x] Accounts API and dashboard (R8).
6. [x] Review, gates, release notes `go-v1.26.0`, archive the OpenSpec change, merge and publish. The owner updates the server.
7. [x] OpenSpec change `check-models-on-paused-accounts`; ask paused accounts (R9) and say so at the switch.
8. [x] Review, gates, release notes `go-v1.28.0`, archive the OpenSpec change, merge and publish. The owner updates the server.

## Open questions

- Should `gpt-6.2-sol` be steered the same way? It is substituted on two accounts too. The owner is asked after the release; the dashboard shows it already.

## Decision log

- 2026-12-24: `top_p` instead of audio. It is in every answer, costs no request, and agrees with the second sign in all 104 records.
- 2026-12-24: accounts are compared with each other instead of with a constant, because some models never answer with 1.0. If every account answers with 1.0, the marks disappear at once. If every account answers with 0.98, routing is as before once each has answered, but the marks can stay for up to 30 days after the last full value.
- 2026-12-24: only `-astra` models are steered, as agreed with the owner. Concentrating Sol as well would exhaust the two Pro Lite accounts sooner.
- 2026-12-24: a preference, not a filter. A weaker answer is better than none, and the only accounts with the real model may be exhausted.
- 2026-12-24: unknown accounts are treated like genuine ones for new chats; their first answer gives the verdict, and a wrong start is corrected by the move of the chat.
- 2026-12-24: a chat moves only to an account seen with a full value, because a move costs the prompt cache.
- 2026-12-24: the compaction of an existing chat stays with its owner; the next turn moves the chat.
- 2026-12-24: the record is stored, unlike the memory of audio refusals, because the dashboard shows since when, and because an account without traffic would otherwise be forgotten after an update.
- 2026-12-24, review: a chat moves only while its owner is a candidate itself. This keeps a way back after a refusal and lets the audio rule judge both accounts together.
- 2026-12-24, review: a failed moved turn is not repeated on the owner within the same request, because it may have run. The account is left alone for five minutes instead, and the client's retry goes to the owner.
- 2026-12-24, review: accounts whose subscription quota is used up but that have purchased credits stay eligible, as for every other request.
- 2026-12-24, second review: the memory of failed moves and of accounts that chats left belongs to one process, like the memory of audio refusals. An update forgets it, which costs at most one more move per chat.
- 2026-12-28: paused accounts are asked too (owner: «сделай чтобы проба бралась даже с аккаунта который на паузе»). The owner rests an account to get the real models back and must see whether it helped.
- 2026-12-28: a paused account is asked about Sol as well and also after a good answer. An active account shows both by its traffic; a paused one has none, and the value can return for a single chat only.
- 2026-12-28: a failure on a paused account waits 3 hours instead of 30 minutes. Its usage is not polled, so a refusal does not change its status and would otherwise be repeated all day. One process remembers the attempt; a restart forgets it, which costs one more request per model.
- 2026-12-28: no separate switch. The option already governs every such request, and only accounts whose models can be judged are asked.
- 2026-12-28: "Force probe" stays disabled for paused accounts. It asks a Luna model and says nothing about Astra.
