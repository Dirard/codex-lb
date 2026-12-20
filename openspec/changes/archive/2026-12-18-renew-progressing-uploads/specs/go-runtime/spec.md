## MODIFIED Requirements

### Requirement: Request bodies share a byte-weighted memory budget

Every proxy route that reads a request body SHALL charge it to the shared request-body budget under the authenticated key as bytes arrive and before retaining them. Responses over HTTP and WebSocket, Chat Completions, embeddings, compact, image generation and edits, video generation and transcription SHALL have no fixed whole-request size limit. Responses parsing, preparation for either upstream protocol, safe replay and compact preparation MUST NOT impose a second request size limit. Validation of fields, audio files, compact history and replay eligibility SHALL remain in force.

A declared Content-Length that exceeds the free budget or key share SHALL be refused before reading, without reserving any bytes. A gzip body SHALL be charged by decoded bytes. Where an operation has its own size limit (Codex control, file metadata, Realtime or Live session setup and warmup), a declared length above that limit SHALL receive 413 before reading. Reading past such a limit SHALL return 413 even when the last permitted byte fills the budget. The charge SHALL be released exactly once when the request finishes using the body, including on validation or upstream failure, cancellation, disconnect and mid-read rejection.

An HTTP upload SHALL time out after 10 seconds without body data. An incomplete body SHALL have an initial two-minute window. For model operations without a fixed request size limit, each additional MiB received before decompression SHALL renew that window from the current time, up to 30 minutes from the start of reading. Size-limited operations retain the original two minutes. An expired deadline SHALL release the body's charge and return 408 `request_body_timeout` before dispatch, distinguishing inactivity from an expired upload window. Body deadlines MUST NOT interrupt the response.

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
- **AND** a successful upload's streamed response continues beyond the body deadline

#### Scenario: An active HTTP upload crosses two minutes
- **WHEN** a client sends a large Responses history over three minutes, delivering one MiB every minute without an idle gap, and the request fits the budget
- **THEN** the complete request is dispatched once, including for chunked and gzip uploads

#### Scenario: A client sends only a trickle
- **WHEN** a client keeps an incomplete upload active for two minutes with less than one MiB received in the window
- **THEN** the server returns 408 and releases the charge even if the client advertised a larger body

#### Scenario: Large model requests fit the available memory budget
- **WHEN** a valid request larger than 32 MiB fits the free budget and key share, with a declared length, chunked transfer or gzip on a route that supports it
- **THEN** the runtime processes the complete body and applies the usual validation and dispatch rules

#### Scenario: An oversized body on a small budget
- **WHEN** an API key with 32 MiB available sends a larger Responses body
- **THEN** the runtime returns 503 `local_capacity_exceeded` with Retry-After, counts one refusal and releases any partial charge
- **AND** an oversized audio file within the budget still returns 413 `audio_too_large`
