## MODIFIED Requirements

### Requirement: Standby socket capacity does not multiply retained large input bodies
Large incoming WebSocket messages across reading, queued and executing responses SHALL be bounded by the shared request-body budget in bytes, allowing a current and one staged next message per socket. A message larger than 4096 bytes MUST be charged to that budget, under the socket's key, before retaining data beyond its small prefix and keep the charge until handled or discarded; data read beyond the prefix is charged as it arrives. Waiting on an empty socket and receiving a short control frame (cancel, interrupt) MUST NOT be charged. The runtime SHALL admit Responses messages without a separate fixed message size limit. Rejection, validation failure, completion, cancellation, disconnect and queue cleanup MUST release owned charges exactly once.

When the budget cannot hold a message, the runtime SHALL discard only the excess message with bounded scratch space, return local capacity for that message, and keep the connection usable. It MUST NOT cancel the connection's active response, replay upstream work, or reclassify pressure as provider quota. The byte budget MUST NOT be presented as a hard process-memory limit.

#### Scenario: Short cancellation remains available at the large-body ceiling
- **WHEN** the request-body budget is full and an active client sends a short response.cancel
- **THEN** cancellation SHALL still be processed and release the active request's charge

#### Scenario: Excess input does not abort admitted work
- **WHEN** an active client sends another large message while the budget cannot hold it
- **THEN** only that excess message SHALL receive local capacity without being retained or dispatched
- **AND** the same connection's active request and subsequent short cancellation SHALL remain usable

#### Scenario: A queued frame outlives the client
- **WHEN** a client disconnects with a queued or partially read large request or an upgrade fails
- **THEN** cleanup SHALL leave no leaked connection slots or body charges

#### Scenario: A large create fits the shared budget
- **WHEN** a valid response.create larger than 32 MiB fits the free budget and key share
- **THEN** the socket accepts it for normal processing and releases the charge when the turn ends

### Requirement: Request bodies share a byte-weighted memory budget

Every proxy route that reads a request body SHALL charge it to the shared request-body budget under the authenticated key as bytes arrive and before retaining them. Responses over HTTP and WebSocket, Chat Completions, embeddings, compact, image generation and edits, video generation and transcription SHALL have no fixed whole-request size limit. Responses parsing, preparation for either upstream protocol, safe replay and compact preparation MUST NOT impose a second request size limit. Validation of fields, audio files, compact history and replay eligibility SHALL remain in force.

A declared Content-Length that exceeds the free budget or key share SHALL be refused before reading, without reserving any bytes. A gzip body SHALL be charged by decoded bytes. Where an operation has its own size limit (Codex control, file metadata, Realtime or Live session setup and warmup), a declared length above that limit SHALL receive 413 before reading. Reading past such a limit SHALL return 413 even when the last permitted byte fills the budget. The charge SHALL be released exactly once when the request finishes using the body, including on validation or upstream failure, cancellation, disconnect and mid-read rejection.

A request body MUST keep arriving: when no byte arrives for 10 seconds, or the body is still incomplete 2 minutes after reading started (the server ReadTimeout), the request SHALL end with 408 `request_body_timeout` and release its charge. A body that keeps arriving more slowly is not cut short, and the deadline MUST NOT outlive the body into the response.

The budget SHALL default to one eighth of the sizing memory and never less than 64 MiB (128 MiB at exactly 1 GiB; about 120 MiB on a VPS reporting 960 MiB). One API key SHALL hold at most its share of the budget (50% by default, never less than the smaller of the budget and the 32 MiB share floor); keyless local traffic is one internal principal bounded only by the whole budget. `--body-memory-budget <size>` (at least 32 MiB) and `--body-memory-key-share <percent>` (1–100, where 100 disables the per-key bound) SHALL override the defaults; invalid values MUST fail startup naming the flag.

When the budget or the key's share cannot hold a body, the runtime SHALL return the existing 503 `local_capacity_exceeded` envelope with Retry-After without dispatching upstream, reserving key usage or changing account health. This local pressure MUST NOT be classified as provider quota or authorize failover. The budget counts request-body bytes; parsing, prepared payloads, history and outputs have additional workload-dependent costs, so it MUST NOT be presented as a hard process-memory limit. `GET /api/runtime/capacity` SHALL report the budget, the per-key bound, the retained bytes and the rejection count, and the dashboard capacity card SHALL show retained bytes against the budget.

#### Scenario: A burst of large bodies exceeds the budget
- **WHEN** clients send more concurrent large compact or Responses bodies than the budget can hold
- **THEN** the bodies that fit are processed normally
- **AND** each excess request receives 503 `local_capacity_exceeded` with Retry-After before any upstream dispatch
- **AND** once the requests finish the retained body bytes return to zero

#### Scenario: A chunked or compressed body grows past the free budget
- **WHEN** a body without a declared length, or a gzip body, decodes to more bytes than the budget has free and stays within any operation-specific limit
- **THEN** reading stops at the budget, the request receives 503 `local_capacity_exceeded` and its partial charge is released

#### Scenario: Admitted requests fail independently
- **WHEN** one admitted request fails upstream, another is cancelled by its client and a third fails validation while a fourth is still streaming
- **THEN** the first three release their charges exactly once and the fourth keeps its own charge until it ends

#### Scenario: One key reaches its share
- **WHEN** one API key holds its share of the budget and sends another large body
- **THEN** that request receives 503 `local_capacity_exceeded`
- **AND** a request from another key that fits the remaining budget is served

#### Scenario: WebSocket and HTTP bodies share the budget
- **WHEN** HTTP bodies hold the budget and a client sends a large response.create on an admitted WebSocket
- **THEN** only that message receives local capacity and the socket stays usable

#### Scenario: Declared bodies that never arrive hold nothing
- **WHEN** clients of two keys send request heads declaring 32 MiB bodies and no body bytes
- **THEN** the budget holds nothing for them and other requests from both keys are served

#### Scenario: An upload stops arriving
- **WHEN** a client sends part of a declared body and then nothing for 10 seconds
- **THEN** the request ends with 408 `request_body_timeout` and its charge is released
- **AND** a client that keeps sending slowly is served and its streamed response is not cut by the body deadline

#### Scenario: Large model requests fit the available memory budget
- **WHEN** a valid request larger than 32 MiB fits the free budget and key share, with a declared length, chunked transfer or gzip on a route that supports it
- **THEN** the runtime processes the complete body and applies the usual validation and dispatch rules

#### Scenario: An oversized body on a small budget
- **WHEN** an API key with 32 MiB available sends a larger Responses body
- **THEN** the runtime returns 503 `local_capacity_exceeded` with Retry-After, counts one refusal and releases any partial charge
- **AND** an oversized audio file within the budget still returns 413 `audio_too_large`

### Requirement: Image generation routes use the subscription images endpoint

The runtime SHALL accept `POST /backend-api/codex/images/generations`, `POST /backend-api/codex/images/edits`, `POST /v1/images/generations` and `POST /v1/images/edits` from an authenticated API key, with or without one trailing slash. It SHALL forward the validated JSON request body to `/images/generations` or `/images/edits` under the configured ChatGPT Codex base URL of one ChatGPT subscription account, and SHALL return the upstream status and JSON body without rewriting them. `/v1/images/edits` SHALL also accept OpenAI multipart, with `image` and `image[]` file parts, at most one `mask` file part and text fields. It SHALL convert that form to the JSON shape, with each file as a base64 `data:` URL in `images[].image_url` or `mask.image_url`, and numeric and boolean fields as JSON numbers and booleans.

Before any reservation or dispatch, a request SHALL be rejected with 400 `invalid_request_error` naming the parameter in each of these cases:
- it is not a JSON object;
- its `prompt` is missing, empty or longer than 32000 characters;
- its `model` is neither absent nor a string naming a priced `gpt-image-` model;
- `n` is not an integer from 1 to 10;
- `stream` is present and is not a boolean;
- an edit has no `images`, more than 16 `images`, or an entry without a non-empty `image_url` or `file_id` string.

An absent `model` SHALL become `gpt-image-2`. An enforced key model SHALL replace the image model only when the enforced model is itself an image model. A key with allowed models SHALL receive 403 `model_not_allowed` for an image model outside them. Bodies SHALL be charged to the shared request-body budget without a separate route size limit. The `model`, `quality`, `size`, `background`, `partial_images` and other generation fields SHALL be forwarded as sent, because the subscription endpoint decides which of them it honors.

A request with `stream: true` SHALL be sent with `Accept: text/event-stream`. Two kinds of upstream answer are possible:
- **Event stream.** It SHALL be relayed to the client event by event with each `event:` name and `data:` payload unchanged, flushed as it arrives, and settled from the `usage` of its `image_generation.completed` or `image_edit.completed` event. If the stream ends without a completed event carrying `b64_json`, the client SHALL receive a final `error` event and the reservation SHALL be kept for reconciliation.
- **JSON answer.** It SHALL be returned as JSON, exactly as for a non-streaming request.

Accounts SHALL be selected by the shared balancer among the key's eligible ChatGPT accounts without model-catalog filtering. An edit that references any `file_id` SHALL be sent only to that file's recorded owner account. Unknown or conflicting owners SHALL return 409, and the edit SHALL never be retried on another account.

The API-key reservation SHALL be taken before dispatch. It SHALL be settled exactly once from the response `usage` at the image model's token rates. A successful response without at least one `data` entry carrying `b64_json` SHALL return 502. A successful response without usage SHALL return 502 and keep its reservation for reconciliation. Image requests SHALL NOT change account health or quota state, whether they succeed or are refused.

The wait for the first byte of an upstream answer SHALL last up to three minutes; a longer wait SHALL answer 504 `upstream_timeout`. Every provider failure answer SHALL name its reason in `error.message`.

An upstream HTTP 429 usage-limit refusal that arrives before any output or usage SHALL be settled as a failed, uncharged attempt. That account SHALL then be excluded from image routing for 10 minutes, and the same request SHALL be sent to another eligible account, trying at most four accounts per request. Any other failure, and any response that carried output or usage, SHALL NOT be retried on another account.

When the request finally fails with an upstream 429, the response SHALL carry these upstream headers unchanged:
- `Retry-After`;
- `X-Codex-Active-Limit`;
- every `X-Image-Gen-*` header;
- when `X-Codex-Active-Limit` names an image limit, that limit's own window headers (`X-<limit id with dashes>-*`, for example `X-Imagegen-Premium-*` for `imagegen_premium`) and the `X-Codex-Primary-*` and `X-Codex-Secondary-*` used-percent, window and reset headers.

Usage events SHALL record request kind `image_generation` or `image_edit` with the effective public image model. Error diagnostics of image requests SHALL NOT store `images` or `mask` payloads.

#### Scenario: Codex image generation through codex-lb
- **WHEN** Codex posts `{"prompt":"…","model":"gpt-image-2","background":"opaque","quality":"auto","size":"auto"}` to `/backend-api/codex/images/generations` with a valid key
- **THEN** one eligible ChatGPT account receives the same body at `/backend-api/codex/images/generations` under its access token and account header
- **AND** the client receives the upstream 200 body with `data[0].b64_json` unchanged
- **AND** one `image_generation` usage event with model `gpt-image-2` and the response token usage is settled once, and the account's health is unchanged

#### Scenario: Multipart image edit on the OpenAI-compatible route
- **WHEN** a client posts multipart `image`, `mask`, `prompt` and `n=1` to `/v1/images/edits`
- **THEN** the upstream receives JSON `images[0].image_url` and `mask.image_url` as base64 data URLs with the same content types, `prompt` as a string and `n` as a number

#### Scenario: Invalid image requests never dispatch
- **WHEN** a request lacks `prompt`, names a non-image `model`, sends a non-boolean `stream`, or sends an edit without images
- **THEN** the client receives 400 `invalid_request_error` with the parameter, and no reservation, account selection or upstream call happens

#### Scenario: Key model policy applies to image models
- **WHEN** a key's allowed models do not include `gpt-image-2`
- **THEN** an image request for `gpt-image-2` receives 403 `model_not_allowed` before dispatch
- **AND** a key whose enforced model is a text model keeps the requested image model

#### Scenario: A streamed generation is relayed and settled once
- **WHEN** a client posts a generation with `stream: true` and the upstream answers `keepalive` events followed by `image_generation.completed` with `b64_json` and `usage`
- **THEN** the client receives the same events in the same order as `text/event-stream`
- **AND** one `image_generation` usage event is settled from the completed event's usage

#### Scenario: A streaming edit answered with JSON stays JSON
- **WHEN** a client posts an edit with `stream: true` and the upstream answers `application/json`
- **THEN** the client receives that JSON body unchanged

#### Scenario: An exhausted image limit moves the request to another account
- **WHEN** the first selected account answers 429 `usage_limit_reached` before producing an image and a second eligible account exists
- **THEN** the same body is sent to the second account and its image is returned
- **AND** the first attempt is settled uncharged, both accounts keep their health and quota state, and the first account receives no image request for 10 minutes

#### Scenario: A final image-limit refusal carries the reset headers
- **WHEN** every tried account answers 429 `usage_limit_reached` with `Retry-After`, `X-Codex-Active-Limit: imagegen_premium`, `X-Image-Gen-Primary-Reset-At` and `X-Imagegen-Premium-Primary-Reset-At`
- **THEN** the client receives the last 429 body together with those headers unchanged
- **AND** the account's plan and credit headers are not passed

#### Scenario: A file-pinned edit stays on its owner
- **WHEN** an edit references a `file_id` created through codex-lb on one account and that account refuses with 429
- **THEN** the refusal is returned to the client and no other account receives the edit

#### Scenario: An image edit gets no answer in time

- **WHEN** the upstream sends no first byte within the bound
- **THEN** the client gets 504 `upstream_timeout` with a message that says so, not 502 `upstream_unavailable`

### Requirement: Grok video generation is a separate pool and REST surface

The runtime SHALL keep Grok accounts in a video pool separate from `accounts`, added only through a device sign-in started from the dashboard at `https://auth.x.ai`, with tokens encrypted at rest, refreshed through that issuer's token endpoint, and revoked on a best-effort basis when the account is deleted. The device code MUST stay in process memory. Signing in to the same xAI user SHALL replace its tokens instead of adding an account. Video accounts MUST NOT be visible to any other proxy route, routing decision or usage report, and video jobs MUST NOT consume API-key limits or appear in usage events. The only exception is a model source of kind `grok_subscription` that names an account: that source may borrow the account's current access token for its own text requests, while the source, not the video account, is the routed account and the subject of usage reports.

The runtime SHALL serve `POST /video/v1/generations`, `GET /video/v1/generations/{id}` and `GET /video/v1/generations` to an active API key on the video allow list. Any other active key SHALL receive 403 `video_access_denied` before dispatch, and a request without a valid bearer key, including keyless local access, SHALL receive 401. A key SHALL see only its own jobs, and another key's job id SHALL answer 404.

Creation SHALL accept `model`, `prompt`, `image`, `last_frame`, `keyframes`, `reference_images`, `reference_audios`, `duration`, `aspect_ratio` and `resolution`, and SHALL forward them unchanged to `https://api.x.ai/v1/videos/generations`. It SHALL reject with 400 and the parameter name any other field, any `file_id`, an unsupported model, a duration outside 1 to 15 seconds, more than four keyframes, `last_frame`, `keyframes` or references on a model other than `grok-imagine-video-1.5`, and a request with no prompt and no pinned frame. Bodies SHALL be charged to the shared request-body budget without a separate route size limit.

A job row SHALL be written before dispatch, and a successful creation SHALL answer 202 with the local `id`. An upstream 401 after one token refresh, 403 or 429 SHALL mark that attempt refused, take the account out of selection and move the request to another eligible account, trying at most four accounts. Any other failure, or one that may have executed, MUST NOT be sent to another account. When all tried accounts refused, the client SHALL receive 429 `video_pool_exhausted`.

Status reads and a background sweep SHALL query only the job's account. A job SHALL leave `pending` exactly once. `done` SHALL record the duration. A finished job of any outcome SHALL record `usage.cost_in_usd_ticks` of xAI's final answer at 1e-10 USD per tick when the answer carries it, and no cost otherwise. A finished job without a video SHALL answer `error` with its code and `error_message` with its reason in words, xAI's own text when xAI gave one, and the dashboard job list SHALL show that reason. A `done` answer with `respect_moderation: false` SHALL finish the job as `failed` with `video_moderated`, and a `done` answer without a video URL SHALL finish it as `failed` with `video_failed`; neither SHALL give the client a URL. An answer with the code `imagine:content-moderated` SHALL finish the job at once, at any age, as `failed` with `video_moderated` and xAI's text as the reason, without a URL. Any other HTTP 400 answer to a status read of a job older than two minutes SHALL finish it as `failed` with `video_failed` and xAI's text as the reason; a younger job SHALL keep polling. A job still `pending` one hour after creation SHALL become `unknown`, and a job left in `dispatching` for 15 minutes SHALL become `unknown`. Responses SHALL NOT name the account or the upstream request id. Every due poll that does not finish a job SHALL log the local job id, its age, xAI's HTTP status and its status word, as a warning when the job is older than two minutes and otherwise as information, and a finished poll SHALL log the job's outcome and xAI's HTTP status. The job row SHALL keep xAI's last answer to creation or to a due or finishing poll: its HTTP status, its body up to 8 KiB and when it came, or the transport error of a read that got no answer, and SHALL keep it after the job finishes and until the row is pruned. The dashboard job list SHALL show that answer with any `url` value hidden; the REST surface SHALL NOT return it. The runtime SHALL NOT limit how many unfinished jobs an account holds: selection SHALL prefer the account with the fewest, and xAI's own 429 SHALL be the bound. When no account is active, the 503 `video_no_accounts` message SHALL say so. Logs and diagnostics MUST NOT contain tokens, prompts, image or audio payloads, video URLs or xAI's response bodies.

The runtime SHALL read each active or paused account's subscription pool right after a sign-in and every 5 minutes from `https://cli-chat-proxy.grok.com/v1/billing?format=credits`, for which sign-in SHALL request the scope `grok-cli:access`, and SHALL store the usage percentage and period end. A failed read SHALL keep the last value, SHALL be recorded on the account, and MUST NOT change the account's status or stop it from generating. Selection SHALL skip an account at 100% or more until its period ends, SHALL prefer accounts with more left in 10-point bands, SHALL treat an elapsed period as unused, and SHALL place an account without a reading after those with one. The dashboard SHALL show what is left and when it resets, without calling xAI when the page is read.

#### Scenario: First frame, last frame and text
- **WHEN** an allowed key posts `grok-imagine-video-1.5` with `image`, `last_frame` and `prompt` to `/video/v1/generations`
- **THEN** one pool account receives those fields unchanged and the client receives 202 with a local `id`
- **AND** `GET /video/v1/generations/{id}` queries only that account and returns `video.url` when `status` is `done`

#### Scenario: The same API key without video access
- **WHEN** a key that works on `/v1/responses` is not on the video allow list
- **THEN** `/video/v1/generations` answers 403 `video_access_denied` with no job and no upstream call
- **AND** `/v1/responses` keeps working for that key

#### Scenario: Other routes do not see the pool
- **WHEN** the pool has active accounts and a key sends a Responses, Chat Completions, image, compact or transcription request
- **THEN** no video account is a candidate, and the key's limits and usage reports do not change because of video jobs

#### Scenario: An exhausted account moves creation to another account
- **WHEN** the selected account answers 429 at creation and another eligible account exists
- **THEN** the first attempt is marked refused with no cost, that account leaves selection until its cooldown ends, and the second account creates the job

#### Scenario: A job's cost is recorded once
- **WHEN** a client poll and the background sweep both observe `done` for one job
- **THEN** one transition is applied and the reported cost counts once

#### Scenario: A client never polls
- **WHEN** a client creates a job and never polls it
- **THEN** the background sweep records its terminal status and cost, or marks it `unknown` after one hour

#### Scenario: Adding an account from the dashboard
- **WHEN** the administrator starts a sign-in on the Video generation page and approves it at xAI
- **THEN** the page shows xAI's link and code, the next status request after approval stores the account, and the dialog closes
- **AND** closing the dialog first means the code is never exchanged, and no response or log carries the device code or tokens

#### Scenario: The page shows what is left
- **WHEN** an account signed in with `grok-cli:access` has used 25% of its weekly pool
- **THEN** the Video page shows 75% left and the reset time

#### Scenario: An account signed in before this permission
- **WHEN** the pool read answers 403 for an account
- **THEN** the page asks to sign in again, and the account stays active and keeps generating

#### Scenario: An exhausted account is skipped
- **WHEN** an account reads 100% and its period has not ended
- **THEN** no video request goes to it, another account takes the job, and with no other account the client receives 429 `video_pool_exhausted` with `Retry-After` of the period end

#### Scenario: A moderated video does not stay pending

- **WHEN** xAI answers a poll with `status: done` and `respect_moderation: false`
- **THEN** the job becomes `failed` with `video_moderated`, without a URL, on that poll

#### Scenario: xAI reports moderation on a status read

- **WHEN** xAI answers a status read of a job of any age with HTTP 400, the code `imagine:content-moderated`, its text and `usage.cost_in_usd_ticks`
- **THEN** the job becomes `failed` with `video_moderated` and that text in `error_message`, without a URL, on that poll
- **AND** the job and the totals of the Video page count the reported cost once

#### Scenario: A job that ended before this rule

- **WHEN** a database holds a `failed` job whose kept answer has the code `imagine:content-moderated` and migration 48 runs
- **THEN** the job has `video_moderated` and the reported cost, and a `failed` job with any other or an unparsable answer is unchanged

#### Scenario: An unfinished job leaves a trace

- **WHEN** a job older than two minutes is polled by clients several times within a minute and xAI still answers `pending`
- **THEN** one warning names the job, its age, the HTTP status and `pending`, and it contains no upstream request id, token or URL

#### Scenario: xAI refuses to read a job

- **WHEN** xAI answers a due status read of a job older than two minutes with HTTP 400 and a body with `error` and without the moderation code
- **THEN** the job becomes `failed` with `video_failed` and that text in `error_message`, without a URL, on that poll
- **AND** the dashboard job list shows HTTP 400 and the body

#### Scenario: A young job survives a refused read

- **WHEN** xAI answers a due status read of a job younger than two minutes with HTTP 400 without the moderation code
- **THEN** the job stays `pending`, the log records the HTTP status at information level, and the row keeps the answer

#### Scenario: xAI's answers stay on the job and out of the log

- **WHEN** xAI answers creation or a poll with a body that holds text and a `url`
- **THEN** the row keeps the body, the dashboard shows it with the `url` value hidden, and neither the log nor the REST surface contains it

#### Scenario: Hung jobs do not block new ones

- **WHEN** a request arrives while the only active account holds four or more unfinished jobs
- **THEN** the job is sent to xAI on that account

#### Scenario: No account is active

- **WHEN** a request arrives and no video account is active, cooling down or exhausted
- **THEN** the client receives 503 `video_no_accounts` with a message that says no account is active, and xAI is not called
