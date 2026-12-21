# Audio transport with incomplete catalog preference

## Why

The model catalog may temporarily omit a WebSocket preference while still
advertising audio input. Audio requests then fall back to HTTP and the
subscription provider rejects them.

## What changes

- use audio presence as a sufficient WebSocket signal for ChatGPT subscription
- keep explicit HTTP and pinned policies authoritative

## Out of scope

- changing model catalog data
- account failover or quota handling
