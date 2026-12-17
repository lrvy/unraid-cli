VERSION := v2026.12.17.0002
LDFLAGS := -X main.version=$(VERSION)
export GOTOOLCHAIN := local
export GOPROXY := off

.PHONY: build test openapi version package package-test acceptance-ledger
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

acceptance-ledger:
	python3 -B scripts/test_check_acceptance.py
	python3 scripts/check_acceptance.py

openapi:
	go run ./cmd/unraid-agent --openapi > openapi.json

# Regenerate the API types from api/proto (protoc + protoc-gen-go required).
proto:
	protoc --proto_path=api/proto --go_out=. --go_opt=module=github.com/lrvy/unraid-cli \
		api/proto/unraid/v1/types.proto

version:
	@echo $(VERSION)
