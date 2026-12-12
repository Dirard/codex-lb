## ADDED Requirements

### Requirement: GPT-6.3 Astra supports Codex Persistent reasoning

The Codex model list SHALL preserve the declared `persistent` reasoning level, description, default and model messages for the ChatGPT subscription model `gpt-6.3-astra`. It MUST NOT synthesize the level on other models or sources, or add it when absent. Existing model visibility and unknown-level filtering SHALL still apply.

#### Scenario: Discovery and dashboard
- **WHEN** a provider catalog declares Persistent for GPT-6.3 Astra
- **THEN** the authenticated Codex catalog and its versioned aliases retain the declared level and the provider's instructions and budget
- **AND** the dashboard loads the models and allows Persistent in permitted key settings and Astra automation settings

#### Scenario: Client and provider effort names
- **WHEN** a Responses request uses `persistent` or the Codex wire value `disabled` for GPT-6.3 Astra
- **THEN** either spelling SHALL satisfy a key allowing Persistent and normal request logs SHALL show `persistent` when that effort is effective
- **AND** ChatGPT HTTP, WebSocket and compact requests SHALL carry `disabled`, preserving unrelated fields
- **AND** a Chat Completions request translated to subscription Responses SHALL carry its `reasoning_effort` as `reasoning.effort`

#### Scenario: An effort change survives compaction
- **WHEN** a long turn contains reasoning `configuration_update` items
- **THEN** the most recent update SHALL remain in the retained compact history so the effective reasoning effort survives trimming

#### Scenario: Key restrictions
- **WHEN** a key restricts the effort for GPT-6.3 Astra
- **THEN** an enforced effort wins and a disallowed value SHALL produce `reasoning_effort_not_allowed` before dispatch or billing
- **AND** the alias SHALL NOT grant access to disabled reasoning on any other model

#### Scenario: Independent models and sources
- **WHEN** a different model or a third-party source is used
- **THEN** the ChatGPT Persistent wire substitution SHALL NOT run, and existing source capability checks and effort translations SHALL apply
