# Design

The automatic transport selector checks an audio-bearing request after explicit
global and per-key HTTP policy has been resolved. If the account is a ChatGPT
subscription and policy allows WebSocket, audio selects WebSocket before the
catalog preference gate. This covers stale or incomplete catalog snapshots.
