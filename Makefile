GO ?= go
# The private SDK is fetched straight from GitHub, not the public proxy.
export GOPRIVATE ?= github.com/emma-community/*

VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "(devel)")
LDFLAGS = -X github.com/emma-community/emma-cli-v3/internal/buildinfo.version=$(VERSION)
# Hand-written packages: main (one line of wiring) and the test-only fake
# gateway are left out of the coverage gate.
COVER_PKGS = $(shell $(GO) list ./internal/... | grep -v '/testutil')

.PHONY: all build emma vet test live cover lint tidy-check snapshot release-check

all: build vet lint test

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

lint:
	golangci-lint run ./...
	golangci-lint run --build-tags live ./...

tidy-check:
	$(GO) mod tidy -diff

# Release config (.goreleaser.yaml). Needs goreleaser v2 on PATH.
release-check:
	goreleaser check

# Every release target into dist/, archives and checksums, nothing published.
snapshot:
	goreleaser release --snapshot --clean
