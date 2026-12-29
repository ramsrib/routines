BIN     := routines
PREFIX  ?= $(HOME)/.local
BINDIR  := $(PREFIX)/bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

# Pure Go — filesystem, exec, and launchd-shaped scheduling only — so every
# desktop platform the agents run on is fair game.
PLATFORMS ?= darwin/arm64 darwin/amd64 linux/amd64 linux/arm64

.PHONY: build install uninstall test check release release-verify release-local clean

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN) .

# On macOS this signs the binary when an identity is available and refuses to
# replace a certificate-signed binary with an unsigned one: that would drop its Full
# Disk Access grant (scripts/install.sh).
install: build
	@./scripts/install.sh "$(BIN)" "$(BINDIR)/$(BIN)"

uninstall:
	rm -f "$(BINDIR)/$(BIN)"

test:
	go test ./...

check: build test
	@files=$$(gofmt -l .) || exit 1; [ -z "$$files" ] || { echo "not gofmt-formatted: $$files" >&2; exit 1; }
	go vet ./...
	./$(BIN) --version > /dev/null
	@echo ok

# Only a VERSION given by the caller: the default above is `git describe`.
RELEASE_VERSION := $(if $(filter file,$(origin VERSION)),,$(VERSION))
BUMP ?= patch

release: ## Release on GitHub Actions: next version (BUMP=minor|major, or VERSION=v1.2.3), formula bumped
	@BUMP="$(BUMP)" VERSION="$(RELEASE_VERSION)" ./scripts/gh-release.sh

release-verify: ## GitHub dry run: build, sign, notarize, package the next version; publish nothing
	@VERIFY=1 BUMP="$(BUMP)" VERSION="$(RELEASE_VERSION)" ./scripts/gh-release.sh

release-local: ## Fallback: the same release from this Mac (Developer ID + NOTARY_* in the environment)
	@BINARY="$(BIN)" BUMP="$(BUMP)" VERSION="$(RELEASE_VERSION)" PLATFORMS="$(PLATFORMS)" ./scripts/release.sh

clean:
	rm -rf $(BIN) dist
