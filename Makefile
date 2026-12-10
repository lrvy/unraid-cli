VERSION := v0.1.0
LDFLAGS := -X main.version=$(VERSION)
export GOTOOLCHAIN := local
export GOPROXY := off

.PHONY: build test openapi version
build:
	mkdir -p dist
	go build -trimpath -ldflags '$(LDFLAGS)' -o dist/unraid-agent ./cmd/unraid-agent
	go build -trimpath -ldflags '$(LDFLAGS)' -o dist/unraid-cli ./cmd/unraid-cli

test:
	go vet ./... && go test -race ./...

openapi:
	go run ./cmd/unraid-agent --openapi > openapi.json

version:
	@echo $(VERSION)
