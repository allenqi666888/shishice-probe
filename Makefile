VERSION ?= 0.1.0-dev

.PHONY: build test fmt run
build:
	mkdir -p bin
	go build -trimpath -ldflags "-s -w -X main.version=$(VERSION)" -o bin/probe ./cmd/probe

test:
	go test -race ./...
	go vet ./...

fmt:
	gofmt -w cmd internal

run:
	go run ./cmd/probe serve --config examples/checks.json
