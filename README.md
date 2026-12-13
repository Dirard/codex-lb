# codex-lb

Independent Go implementation of the Codex account load balancer: one static server binary, SQLite and an embedded React dashboard. Download Linux amd64/arm64 packages from [GitHub releases](https://github.com/Dirard/codex-lb/releases). Production import and cutover require a separate operator decision.

No Python, Rust, Node runtime or external relay is required by the Go server. The retired implementation is retained in Git history, not in the active source tree. Linux/systemd is the delivery target, with an optional ordinary Docker image.

The runtime contract and operating notes are in [`openspec/specs/go-runtime/`](openspec/specs/go-runtime/context.md). Existing capability specifications remain the legacy behavior reference unless explicitly included by that contract.

Use **Images** in the administrator dashboard to review image requests and create image-only groups and API keys. The [Go Images SDK](sdk/go/README.md) supports generation, editing with references and masks, and streamed previews. Its module is independent of the server. Run `make test-sdk` to verify it locally.

Build with Go 1.27.5 and `make web-deps build`. Run `make check` for vet, lint, server and SDK tests, govulncheck and OpenSpec validation. Run `make web-check` for dashboard checks and `make test-web-contract` for the dashboard API contract against a temporary installation with loopback fixtures. The optional race checks run with `make race`. Pushing a `go-vX.Y.Z` tag publishes reproducible archives built by `scripts/release.sh`. The optional load-comparison harness `scripts/compare-runtime.py` is a development tool that needs Python 3.
