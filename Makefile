VERSION ?= dev
GO ?= go
LDFLAGS := -s -w -X github.com/0x5c0f/mcp-hub/internal/cli.Version=$(VERSION)

.PHONY: fmt vet test test-race build build-all smoke check clean

fmt:
	@out="$$(gofmt -l .)"; if [ -n "$$out" ]; then echo "$$out"; exit 1; fi

vet:
	$(GO) vet ./...

test:
	$(GO) test -count=1 ./...

test-race:
	$(GO) test -race -count=1 ./...

build:
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o dist/mcp-hub ./cmd/mcp-hub

build-all:
	VERSION=$(VERSION) ./scripts/build.sh

smoke:
	VERSION=$(VERSION) ./scripts/smoke.sh

check: fmt vet test-race
	GOOS=windows GOARCH=amd64 $(GO) vet ./...

clean:
	rm -rf dist
