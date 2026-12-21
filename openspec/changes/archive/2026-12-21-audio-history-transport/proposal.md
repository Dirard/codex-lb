# Audio in stored continuation history

## Why

Audio can be present in the encrypted history of an established Codex owner
while the current turn contains only new text. Transport selection previously
inspected only the current request body and could choose HTTP for that turn.

## What changes

- inspect stored owner history before selecting the upstream transport
- retain WebSocket for ChatGPT subscription turns whose history contains
  `input_audio`
- preserve explicit HTTP configuration

## Out of scope

- account failover
- changing provider model names or catalog modalities
- modifying stored history contents
