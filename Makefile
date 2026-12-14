BIN     := routines
PREFIX  ?= $(HOME)/.local
BINDIR  := $(PREFIX)/bin
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X main.version=$(VERSION)

# Pure Go — filesystem, exec, and launchd-shaped scheduling only — so every
# desktop platform the agents run on is fair game.
PLATFORMS ?= darwin/arm64 darwin/amd64 linux/amd64 linux/arm64

.PHONY: build install uninstall test check release clean

build:
	go build -trimpath -ldflags '$(LDFLAGS)' -o $(BIN) .

# On macOS this signs the binary when an identity is available and refuses to
# replace a certificate-signed binary with an unsigned one: that would drop its Full
# Disk Access grant (scripts/install.sh).
install: build
	@./scripts/install.sh $(BIN) $(BINDIR)/$(BIN)

uninstall:
	rm -f $(BINDIR)/$(BIN)

test:
	go test ./...

check: build test
	gofmt -l . && go vet ./...
	./$(BIN) --version > /dev/null
	@echo ok

release: ## Cross-compile, package, tag, and publish (make release VERSION=v0.1.0)
	@BINARY="$(BIN)" VERSION="$(VERSION)" PLATFORMS="$(PLATFORMS)" ./scripts/release.sh

clean:
	rm -rf $(BIN) dist
