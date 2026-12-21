## Why

GLM does not work from Codex. Codex declares a `web_search` tool in every request, and codex-lb rejects the whole request because the Z.AI source has no hosted web search configured. On production this gave more than 1200 `unsupported_capability` errors in 30 days for `glm-5.3` and `glm-5.4`, while the same models answered other clients. The rejection is answered with 502, so Codex repeats it about 30 times per message.

Four short requests to Z.AI, approved by the owner on 2026-12-21, showed that `https://api.z.ai/api/v1/responses` accepts the complete Codex request: function, `namespace`, `custom` and `web_search` tools, and a history with calls to them. They also showed that Z.AI searches the live web even with `external_web_access: false`.

## What Changes

- The `web_search` tool that Codex declares is left out for sources without hosted web search, instead of failing the request. Z.AI gets it only when it permits live access.
- Reasoning settings without an effort no longer fail a model without reasoning.
- A request that a source cannot serve is answered with 400 and a reason, not 502.
- Two refusals that GLM users will meet name their real reason: a model of another provider within one chat, and remote compaction of a source's chat. Routing does not change.

## Capabilities

### Modified Capabilities

- `go-runtime`: the external-provider requirement.

## Impact

- No schema, settings or dashboard change. Grok keeps its own request rules.
- Z.AI's web searches are not part of codex-lb's cost figures, which count tokens.
