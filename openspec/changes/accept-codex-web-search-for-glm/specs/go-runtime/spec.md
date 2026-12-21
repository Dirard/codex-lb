## MODIFIED Requirements

### Requirement: Integrate external providers without losing Codex semantics

The server SHALL support configured ChatGPT and external API accounts, including Z.AI and OpenAI-compatible sources using Chat Completions or native Responses. Its integrated adapter SHALL preserve supported tool calls/results, reasoning, streaming, usage, model mappings and continuation state. Unsupported capabilities MUST be rejected explicitly before dispatch rather than dropped or invented. The one exception is a cached-only web search, described below. Provider credentials, account scopes and custom pricing MUST remain isolated. Cross-provider switching MUST NOT occur implicitly solely because another provider has available quota. Z.AI source creation and editing SHALL allow either or both supported protocols, require at least one, and retain rejection of audio and embeddings. The configured Responses capability SHALL select native Responses without Chat-only GLM customization; existing Chat-only sources and defaults SHALL remain unchanged. The dashboard MUST NOT replace the operator's endpoint or credentials when selecting a protocol.

Codex declares a `web_search` tool in every request, by default with `external_web_access: false`, which forbids live access. A Responses request to an external source SHALL be sent without such a tool when the source is Z.AI, which searches the live web regardless of that field, or when the source is not configured for hosted web search. Everything else in the request SHALL stay unchanged. When `tool_choice` names the web search, the request SHALL be rejected instead. A `web_search` tool that permits live access SHALL be forwarded unchanged to a Z.AI source that uses native Responses, and rejected by a source that is not configured for it.

A Responses request that is rejected before dispatch because its model source lacks a requested capability or reasoning effort SHALL be answered with status 400 and a message that names the reason, so that a client does not repeat it. It SHALL NOT be charged or held for reconciliation.

#### Scenario: Codex tool round trip through a Chat Completions source
- **WHEN** Codex receives a translated tool call and sends its matching output on the next turn
- **THEN** the adapter reconstructs valid provider history and returns correctly correlated Responses events
- **AND** the exchange does not require an external relay process

#### Scenario: Direct Chat Completions obey declared model capabilities
- **WHEN** a direct source-routed Chat request requires streaming, tools, images or active reasoning that its configured model does not support
- **THEN** the server rejects it with HTTP 400 before upstream dispatch and releases its unused budget without an uncertain usage reservation
- **AND** explicit reasoning effort must be supported by model metadata, while empty tools and disabled controls alone do not require capabilities

#### Scenario: Administrator selects native Responses for Z.AI
- **WHEN** the administrator creates or edits a Z.AI source with Responses enabled and a corresponding base URL
- **THEN** the dashboard and API preserve that protocol selection and the supplied endpoint
- **AND** Responses-only configuration is accepted while a source with no supported protocol or audio/embeddings is rejected

#### Scenario: Native Z.AI responses preserve the provider contract
- **WHEN** a permitted request uses a Z.AI source with Responses enabled
- **THEN** JSON and streaming requests use the native Responses endpoint, even if Chat is also enabled
- **AND** supported tools, reasoning, model mapping and usage remain intact without injecting Chat-only thinking, messages or stream options

#### Scenario: Existing Z.AI Chat source remains compatible
- **WHEN** an existing Z.AI source has Chat enabled and Responses disabled
- **THEN** it continues using Chat Completions with the existing GLM thinking behavior
- **AND** upgrading alone does not modify the source endpoint, credentials or protocol flags

#### Scenario: Codex uses GLM with its default tools
- **WHEN** Codex sends a Z.AI source with native Responses a request with function tools, `namespace` tools and `{"type":"web_search","external_web_access":false}`
- **THEN** Z.AI receives the request without the web search tool and otherwise unchanged
- **AND** a call to a `namespace` tool reaches Codex as Z.AI sent it

#### Scenario: Codex allows live web search
- **WHEN** the same request carries `{"type":"web_search","external_web_access":true}`
- **THEN** Z.AI receives that tool unchanged

#### Scenario: A source cannot serve the request
- **WHEN** a Responses request needs a hosted tool or a reasoning effort that its model source does not support
- **THEN** the client receives 400 `unsupported_capability` or `reasoning_effort_unsupported` with the reason in words
- **AND** nothing is sent upstream or charged
