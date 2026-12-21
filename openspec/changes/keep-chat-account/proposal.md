## Why

The record that binds a chat to its account is valid for 24 hours, but on production it lived for two or three minutes: when stored histories exceed 128 MiB, the oldest records are removed whole, with the records that hold no history. A chat that pauses longer may continue on another account and read its whole context again: 73% of chats still find their prompt cache after one to three hours. A sticky-only account loses its chats in the same way.

The short life of the records also hid two traps. A chat whose account was paused, removed from the key or replaced gets 409 `previous_response_owner_unavailable` until its record is gone (132 times in a week on production). A chat that was refused quota keeps skipping its account until the record is gone, even after the quota is back. With records that live for a day, both would block a chat for a day.

## What Changes

- Only records that hold a history make room for histories. Records without one stay for their 24 hours, up to 32768 records.
- A chat whose account the key can no longer use, or whose plan does not serve the requested model or tier, continues on another account of the same provider. This is a third reason to leave the owner, next to a quota refusal and an audio refusal.
- A quota mark counts only while the account is blocked for the requested model.
- A chat that switches to a separately metered model is routed by the quota of that model.
- Records of gone accounts, and turn states that the proxy made itself, no longer cause a conflict of owners.

## Capabilities

### Modified Capabilities

- `go-runtime`: the owner continuity requirement; a new requirement for the lifetime of the records.

## Impact

- SQLite schema 58 adds two indexes. The migration is additive; the minimum reader schema stays 57.
- Chats stay on their account longer, so fewer of them are spread anew after a pause.
