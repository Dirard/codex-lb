## ADDED Requirements

### Requirement: A current Codex chat can move between ChatGPT accounts

A conversation SHALL be portable between ChatGPT accounts when it holds only messages, answered tool calls with one or more outputs, tool bundles, `configuration_update`, `web_search_call`, `tool_search_call`, `tool_search_output`, `image_generation_call`, `function_call_output` with a name and without a call, `agent_message` and `compaction`, `compaction_summary` or `context_compaction` with encrypted content. The encrypted parts of agent messages and compaction items SHALL be sent to the new account; encrypted reasoning SHALL NOT. A tool declaration SHALL be treated as data unless it names a file store, a container, a file or an MCP connector.

References to files, containers, vector stores and stored items, provider-side conversations, connector tools, unknown items and incomplete tool calls SHALL keep the conversation on its account after a quota refusal. A text, a name or a path that begins like a file ID SHALL NOT count as a reference. A conversation of a model source SHALL NOT move with encrypted items.

A request without `previous_response_id`, and a compaction without it, SHALL be judged by its own content. A response that was bound to its account SHALL bind only a request that names it. A compaction SHALL move with its tools and other request settings. When an account lost only its upstream session, the turn SHALL be rebuilt for the same account with its own encrypted reasoning.

When the owner refuses quota for a request that names `previous_response_id` and the conversation cannot be rebuilt from the stored history, the client SHALL receive 409 `previous_response_not_found`, unless the request or the named response is bound to the account; then it SHALL receive 409 `quota_failover_requires_context`. The message of the latter SHALL name the reason without quoting content.

#### Scenario: The account of a Codex chat runs out of quota
- **GIVEN** a chat with namespaced tools, a compacted past, an encrypted message of another agent and encrypted reasoning
- **WHEN** its account refuses the next turn for quota before any output and another permitted account is available
- **THEN** the other account answers the turn and receives the conversation once, with the compacted past and the agent message and without the reasoning
- **AND** the next turn of the chat goes to that account

#### Scenario: Codex compacts in the middle of a turn
- **WHEN** a compaction without `previous_response_id` ends with tool results and its account refuses quota
- **THEN** another permitted account compacts the same prepared input

#### Scenario: The stored history is gone
- **WHEN** a WebSocket turn names a response whose history is not stored and the account refuses quota
- **THEN** the client receives `previous_response_not_found`
- **AND** the resent complete conversation is answered by another permitted account

#### Scenario: The chat refers to state of its account
- **WHEN** the conversation contains an uploaded file or a stored item and the account refuses quota
- **THEN** the client receives 409 `quota_failover_requires_context` with the reason and no other account is asked

#### Scenario: An earlier answer was bound
- **WHEN** an earlier turn referred to state of the account and a later complete request does not
- **THEN** the later turn and its continuations can move

#### Scenario: The account lost its session
- **WHEN** a turn names a response that its account no longer knows and the complete history is stored
- **THEN** the same account receives the whole conversation, including the encrypted reasoning it produced
