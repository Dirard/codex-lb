## ADDED Requirements

### Requirement: Stored audio history influences subscription transport

After resolving an established owner, the proxy MUST inspect its authorized
stored Responses history for `input_audio` before selecting an automatic
ChatGPT subscription transport. When stored history contains audio and the
operator did not explicitly select HTTP, the proxy MUST use upstream WebSocket.

#### Scenario: Text continuation with audio in stored history

- **GIVEN** the current input contains only text
- AND the established owner's stored history contains an `input_audio` item
- AND transport selection is automatic
- WHEN the proxy prepares the upstream request
- THEN it uses upstream WebSocket
- AND it keeps the requested model unchanged

#### Scenario: Explicit HTTP overrides stored audio

- **GIVEN** the established owner's stored history contains an `input_audio` item
- AND `upstream_stream_transport=http` is explicitly configured
- WHEN the proxy prepares the upstream request
- THEN it uses upstream HTTP
