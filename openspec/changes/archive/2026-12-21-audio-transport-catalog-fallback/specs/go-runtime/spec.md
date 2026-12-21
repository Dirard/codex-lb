## ADDED Requirements

### Requirement: Audio transport does not depend on catalog preference

For ChatGPT subscription requests containing `input_audio`, automatic transport
selection MUST choose upstream WebSocket even when the current model catalog
snapshot does not advertise `prefer_websockets`. Explicit HTTP or pinned
transport policy MUST remain authoritative.

#### Scenario: Catalog preference is temporarily absent

- **GIVEN** a ChatGPT subscription request contains audio input
- AND automatic transport policy is active
- AND the catalog has no WebSocket preference for the model
- WHEN the proxy selects transport
- THEN it uses upstream WebSocket

#### Scenario: Explicit HTTP remains authoritative

- **GIVEN** a ChatGPT subscription request contains audio input
- AND the operator explicitly selects HTTP
- WHEN the proxy selects transport
- THEN it uses upstream HTTP
