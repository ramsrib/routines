BIN ?= $(HOME)/.local/bin/routines

.PHONY: build install test check

build:
	go build ./...

install:
	go build -o $(BIN) .
	@echo "installed $(BIN)"

test:
	go test ./...

check: test
	gofmt -l . && go vet ./...
