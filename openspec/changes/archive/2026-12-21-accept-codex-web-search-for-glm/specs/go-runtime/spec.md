## MODIFIED Requirements

### Requirement: Integrate external providers without losing Codex semantics

The server SHALL support configured ChatGPT and external API accounts, including Z.AI and OpenAI-compatible sources using Chat Completions or native Responses. Its integrated adapter SHALL preserve supported tool calls/results, reasoning, streaming, usage, model mappings and continuation state. Unsupported capabilities MUST be rejected explicitly before dispatch rather than dropped or invented. The exceptions are the web search and the empty reasoning settings that Codex declares in every request, described below. Provider credentials, account scopes and custom pricing MUST remain isolated. Cross-provider switching MUST NOT occur implicitly solely because another provider has available quota. Z.AI source creation and editing SHALL allow either or both supported protocols, require at least one, and retain rejection of audio and embeddings. The configured Responses capability SHALL select native Responses without Chat-only GLM customization; existing Chat-only sources and defaults SHALL remain unchanged. The dashboard MUST NOT replace the operator's endpoint or credentials when selecting a protocol.

Codex declares a `web_search` tool with `external_web_access` in every request: `false` by default, which forbids live access, and `true` when the user allows live search or runs Codex with full access. A Responses request to an external source that is not configured for hosted web search SHALL be sent without that tool. Z.AI over native Responses runs the search itself but searches the live web regardless of the field, so a Z.AI source SHALL receive the tool unchanged when it permits live access and SHALL be sent the request without it otherwise. A source that the operator configured for hosted web search SHALL receive the tool unchanged, except for that rule of Z.AI. Everything else in the request SHALL stay unchanged. When `tool_choice` names a web search that would be left out, or when a `web_search` tool without `external_web_access` reaches a source that is not configured for it, the request SHALL be rejected.

A `reasoning` object without an effort SHALL NOT require the reasoning capability and SHALL be left out for a model without it.

A chat SHALL stay with its provider. When its owner does not serve the requested model and another permitted provider does, the client SHALL receive 400 `model_not_available` with a message that tells it to start a new chat, for a turn and for a compaction, and also after a quota refusal when no account of its own provider can take the chat. A model that no permitted account serves keeps its 404. A `compaction_trigger` in a chat of a source, or in a chat without an owner for a model that only a source serves, SHALL be answered with 400 `compaction_unsupported` and a message that names the Codex setting for local compaction.

A Responses request that is rejected before dispatch because its model source lacks a requested capability, protocol or reasoning effort SHALL be answered with status 400 and a message that names the reason, so that a client does not repeat it. It SHALL NOT be charged or held for reconciliation.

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
- **AND** a source without hosted web search receives the request without it

#### Scenario: The model changes to another provider within a chat
- **WHEN** a Codex chat answered by GLM asks for a GPT model, or the reverse
- **THEN** the client receives 400 `model_not_available` that tells it to start a new chat, and nothing is sent upstream
- **AND** the chat goes on with a model of its own provider

#### Scenario: Codex asks to compact a GLM chat
- **WHEN** Codex sends `compaction_trigger` in a chat answered by a source
- **THEN** the client receives 400 `compaction_unsupported` that names the setting for local compaction, and nothing is sent upstream

#### Scenario: A source cannot serve the request
- **WHEN** a Responses request needs a hosted tool or a reasoning effort that its model source does not support
- **THEN** the client receives 400 `unsupported_capability` or `reasoning_effort_unsupported` with the reason in words
- **AND** nothing is sent upstream or charged
