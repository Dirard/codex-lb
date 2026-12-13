## ADDED Requirements

### Requirement: Image-only API keys and groups

A full administrator MUST be able to set and clear `imagesOnly` independently on keys and groups. Existing records default to false. Omitted values on edits MUST preserve stored settings. The effective restriction MUST be the union of a key's own setting, its parent's and its current group's setting. An older reader unaware of the restriction MUST NOT serve an upgraded database.

#### Scenario: An existing group changes scope
- **WHEN** an administrator restricts a group
- **THEN** the next operation of every member and fork is image-only, including on an established Responses WebSocket
- **AND** clearing the group setting or moving a key leaves its own restriction intact

#### Scenario: A restricted credential is used
- **WHEN** an effective image-only key calls dedicated generations or edits under `/v1/images` or `/backend-api/codex/images`
- **THEN** normal image routing, validation, model limits, accounting and owner protections apply
- **AND** its own read-only usage and reports remain available

#### Scenario: A restricted credential attempts another operation
- **WHEN** the key is used for Responses with or without tools, other inference, models, files, compact, voice, video, warmup or delegated management
- **THEN** the server denies access before any new provider call or usage reservation
- **AND** restricted credentials cannot mint more powerful keys or clear the flags through delegated edits

#### Scenario: An administrator restricts access during a wait
- **WHEN** a queued non-image operation reaches reservation after its key or group has become image-only
- **THEN** the current effective access is checked in the reservation transaction for every attempt
- **AND** an earlier authorized operation that was already dispatched can still settle
- **AND** pending administration requests cannot overwrite a newer restriction by omitting the field or using stale delegated privileges

#### Scenario: An explicit key is presented on a keyless network
- **WHEN** a recognized bearer credential is presented from a network that permits anonymous proxy access
- **THEN** the request retains its key identity, accounting and current access checks
- **AND** independent access without a key or with an unknown placeholder retains the existing network rules

### Requirement: Administrator image activity

An administrator-only Images page MUST show generation and editing statistics and offer group and key creation with the image-only setting enabled by default. It MUST show effective access, including inherited access. It SHALL NOT return prompts, image data or secrets in its reports.

#### Scenario: Reviewing image activity
- **WHEN** an administrator selects a supported period
- **THEN** totals and breakdowns by current group and key reflect only recorded image generation and image edit attempts, including usage by general-purpose keys
- **AND** counts of failures, cost and operation breakdowns distinguish requests from the number of images
- **AND** restricted keys and groups with no usage remain discoverable
- **AND** the reported start time is aligned to the start of an hour so folding raw events into hourly history leaves totals unchanged

#### Scenario: Issuing access
- **WHEN** the administrator creates a group or key from Images
- **THEN** existing membership, budget, expiry and secret-display controls apply
- **AND** the regular group and key editors support the same restriction without changing existing defaults

### Requirement: Go SDK for Images

The separately importable Go Images client MUST support prompt-only generation and editing with an ordered base, references and optional mask, using the existing authenticated image endpoints. The client MUST accept a context, support size, quality and transparency, decode final bytes, revised prompts and usage, and relay partial frames when present.

The server and standalone client modules MUST use Go 1.27.5. The release builder and CI SHALL use the server module's toolchain, and the Docker build stage SHALL match its Go version.

#### Scenario: Generate or edit from Go
- **WHEN** a caller supplies a prompt with or without input images
- **THEN** the corresponding dedicated POST accepts JSON or streamed output including a server returning JSON for a streaming request
- **AND** the client never falls back to a general-purpose model or silently repeats a possibly executed request

#### Scenario: Image operation fails
- **WHEN** a refusal, exhausted image window, malformed result, cancellation or transport failure occurs
- **THEN** the caller receives a distinguishable error and can inspect available reset information without logging credentials or image content
