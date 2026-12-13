## ADDED Requirements

### Requirement: Codex can distinguish a combined audio rejection from a single recording limit

When ChatGPT Responses rejects input with `audio_too_large` and the exact message `The combined audio input is too large.`, the proxy SHALL preserve that code and message for the client. HTTP and WebSocket clients SHALL receive status 400 for this input error. A started SSE stream SHALL deliver the error in-band. Recognized single-recording size or duration errors MUST remain distinguishable from the combined limit. The proxy MUST NOT relay arbitrary provider text or unrelated response fields when constructing these errors.

#### Scenario: An audio rejection follows the start of a WebSocket turn
- **WHEN** a provider sends response.created and response.in_progress followed by a status 400 error for combined audio input
- **THEN** the client receives an error with `audio_too_large`, the exact combined message, `type=invalid_request_error` and `param=input`
- **AND** the proxy neither resubmits the request nor changes account health or ownership
- **AND** unknown in-stream usage remains reserved for reconciliation

#### Scenario: A combined rejection arrives over HTTP or SSE
- **WHEN** the provider returns the combined error as an HTTP 400 or 422 validation rejection, an error event or a failed Responses terminal with an id
- **THEN** the client receives the recognized code and message, including after the stream has started
- **AND** established settlement rules still distinguish definitive HTTP rejection from uncertain in-stream usage

#### Scenario: Only exact recognized messages can identify the combined limit
- **WHEN** a message describes a single recording, is unrecognized, or contains extra text
- **THEN** it MUST NOT be classified as combined input overflow
- **AND** unrecognized text and any provider credentials MUST remain hidden
