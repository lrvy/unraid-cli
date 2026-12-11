VERSION := v0.1.0
LDFLAGS := -X main.version=$(VERSION)
export GOTOOLCHAIN := local
export GOPROXY := off

.PHONY: build test openapi version package package-test
build:
	mkdir -p dist
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=true -trimpath -ldflags '$(LDFLAGS)' -o dist/unraid-agent ./cmd/unraid-agent
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -buildvcs=true -trimpath -ldflags '$(LDFLAGS)' -o dist/unraid-cli ./cmd/unraid-cli

package:
	./scripts/package.sh

package-test:
	./scripts/test-package.sh

test:
	go vet ./... && go test -race ./...

openapi:
	go run ./cmd/unraid-agent --openapi > openapi.json

version:
	@echo $(VERSION)
