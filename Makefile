VERSION ?= go-dev
OPENSPEC ?= npx --yes @fission-ai/openspec@1.12.0
GOLANGCI_LINT ?= go run github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0
GOVULNCHECK ?= go run golang.org/x/vuln/cmd/govulncheck@v1.11.0

.PHONY: build web-deps web-build web-check test test-sdk test-web-contract race vet lint vuln spec-validate check release

web-deps:
	npm --prefix web run install:deps

web-build:
	npm --prefix web run build

build: web-build
	CGO_ENABLED=0 go build -trimpath -ldflags '-s -w -X main.version=$(VERSION)' -o bin/codex-lb ./cmd/codex-lb

test:
	go test ./...

test-sdk:
	cd sdk/go && go vet ./... && go test ./...

race:
	go test -race -timeout 30m ./...

vet:
	go vet ./...

lint:
	$(GOLANGCI_LINT) run ./...

vuln:
	$(GOVULNCHECK) ./...

spec-validate:
	OPENSPEC_TELEMETRY=0 $(OPENSPEC) validate --specs --no-interactive

# The complete local gate; CI runs the same targets.
check: vet lint test test-sdk vuln spec-validate

web-check:
	npm --prefix web run lint
	npm --prefix web run typecheck
	npm --prefix web run test

test-web-contract: build
	CODEX_LB_TEST_BINARY="$(CURDIR)/bin/codex-lb" npm --prefix web run test -- src/__integration__/go-runtime.test.ts

# Builds reproducible Linux archives and SHA256SUMS for VERSION into dist/VERSION.
release:
	scripts/release.sh $(VERSION) dist/$(VERSION)
