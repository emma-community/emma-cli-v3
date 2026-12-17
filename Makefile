GO ?= go
# The private SDK is fetched straight from GitHub, not the public proxy.
export GOPRIVATE ?= github.com/emma-community/*

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "(devel)")
LDFLAGS = -X github.com/emma-community/emma-cli-v3/internal/buildinfo.version=$(VERSION)
# Hand-written packages: main (one line of wiring) and the test-only fake
# gateway are left out of the coverage gate, and so is the generated envd
# client (make envd-gen).
COVER_PKGS = $(shell $(GO) list ./internal/... | grep -v -e '/testutil' -e '/microvm/envd/')

COVER_MIN = 90.0

.PHONY: all build emma vet test live cover lint tidy-check snapshot release-check vuln actionlint check-pins check-sdk-pin envd-gen

all: build vet lint test cover check-pins

GO_MOD ?= go.mod

build:
	$(GO) build ./...

# The emma binary, with the version stamped in.
emma:
	$(GO) build -ldflags "$(LDFLAGS)" -o emma .

vet:
	$(GO) vet ./...
	$(GO) vet -tags live ./...

test:
	$(GO) test -race ./...

# Against dev, with ~/.emma/dev-sdk-cli.env (see internal/cli/live_test.go).
live:
	$(GO) test -tags live -race -count=1 -run Live ./...

cover:
	$(GO) test -race -covermode=atomic -coverprofile=coverage.out $(COVER_PKGS)
	$(GO) tool cover -func=coverage.out | tail -1
	@$(GO) tool cover -func=coverage.out | awk -v min=$(COVER_MIN) '/^total:/ { sub("%","",$$3); if ($$3+0 < min) { printf "coverage %s%% is below %s%%\n", $$3, min; exit 1 } }'

lint:
	golangci-lint run ./...
	golangci-lint run --build-tags live ./...

tidy-check:
	$(GO) mod tidy -diff

# Release config (.goreleaser.yaml). Needs goreleaser v2 on PATH.
release-check:
	goreleaser check

# Every release target into dist/ (archives, checksums, the Homebrew cask in
# dist/homebrew), nothing published.
snapshot:
	goreleaser release --snapshot --clean

# Known vulnerabilities in the dependencies and the standard library.
vuln:
	$(GO) run golang.org/x/vuln/cmd/govulncheck@v1.11.0 ./...

# Regenerates the client of the microVM agent (envd) from
# internal/microvm/envd/process/process.proto, a copy of the runtime's
# packages/envd/spec/process/process.proto. Tools go to .bin/.
envd-gen:
	GOBIN=$(CURDIR)/.bin $(GO) install github.com/bufbuild/buf/cmd/buf@v1.57.0
	GOBIN=$(CURDIR)/.bin $(GO) install google.golang.org/protobuf/cmd/protoc-gen-go@v1.36.12
	GOBIN=$(CURDIR)/.bin $(GO) install connectrpc.com/connect/cmd/protoc-gen-connect-go@v1.21.1
	cd internal/microvm/envd && PATH="$(CURDIR)/.bin:$$PATH" buf generate --template buf.gen.yaml

# Lints .github/workflows.
actionlint:
	$(GO) run github.com/rhysd/actionlint/cmd/actionlint@v1.7.7

# Every "uses:" of a workflow names a 40-character commit SHA.
check-pins:
	@bad=$$(grep -HnE '^[[:space:]-]*uses:' .github/workflows/*.yml | grep -vE 'uses:[[:space:]]+[^@[:space:]]+@[0-9a-f]{40}([[:space:]]|$$)' || true); \
	if [ -n "$$bad" ]; then echo "unpinned actions:"; echo "$$bad"; exit 1; fi

# A release names the SDK by tag, never by pseudo-version (a branch commit):
# go.mod must not require emma-go-sdk-v3 at vX.Y.Z-0.yyyymmddhhmmss-abcdefabcdef.
# CI runs it on main and on tags; a pull request may pin a commit while the
# SDK change it needs is in review.
check-sdk-pin:
	@bad=$$(grep -E 'emma-go-sdk-v3[[:space:]]+v[^[:space:]]*[-.][0-9]{14}-[0-9a-f]{12}' $(GO_MOD) || true); \
	if [ -n "$$bad" ]; then echo "$(GO_MOD) pins the SDK to a pseudo-version; tag the SDK and require the tag:"; echo "$$bad"; exit 1; fi
