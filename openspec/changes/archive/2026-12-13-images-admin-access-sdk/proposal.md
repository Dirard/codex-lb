## Why

Operators need to issue credentials for image generation and editing without granting chat or other inference capabilities. Dedicated image operations already have their own usage records. The dashboard has no image-specific view, and Go callers should be able to reuse the drawing workflow used by Canonkeeper.

## What Changes

- Add an administrator Images page with usage statistics, group and key breakdowns and creation actions.
- Store optional image-only access on groups and keys. Enforce it on the server, including derived credentials.
- Provide a standalone Go SDK for image generation and editing with ordered references, masks, progressive output and usage.

## Capabilities

### Modified Capabilities

- `go-runtime` — dedicated image routes, key permissions, dashboard statistics and Go client.

## Impact

Go proxy authentication, dashboard administration, SQLite migration, the embedded dashboard and a separately importable Go module. Existing groups and keys keep their access by default. No browser image editor or automatic release.
