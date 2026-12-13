## ADDED Requirements

### Requirement: ChatGPT Responses Lite sends an explicit serial tool policy

The final ChatGPT request SHALL include the JSON boolean `parallel_tool_calls: false` whenever the proxy emits a Responses Lite HTTP header or a trusted Lite WebSocket marker. This rule MUST NOT activate Lite or change parallel tool settings on ordinary requests or external sources.

#### Scenario: Remote compaction uses HTTP
- **WHEN** a Codex request with `additional_tools` and a terminal `compaction_trigger` is prepared for ChatGPT over HTTP
- **THEN** the provider receives the Lite header, the retained tool prefix, the terminal trigger, all-turns reasoning and explicit `parallel_tool_calls: false`
- **AND** standalone compact uses the same policy

#### Scenario: Initial request, trusted continuation and replay
- **WHEN** an outgoing Responses HTTP or WebSocket request qualifies for Lite, including a trusted continuation or a replay with a retained Lite prefix
- **THEN** the final payload disables parallel tool calls even if the client omitted the field or requested parallel calls

#### Scenario: No trusted Lite signal
- **WHEN** the request only supplies an untrusted Lite marker
- **THEN** the proxy keeps the ordinary parallel tool setting and does not add the Lite header or marker
