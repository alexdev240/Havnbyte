.PHONY: web build test vet fmt lint check cross clean

GO ?= go
NPM ?= npm
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X github.com/alexdev240/havnbyte/internal/version.Version=$(VERSION)

web:
	cd web && $(NPM) ci && $(NPM) run build

build: web
	CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/havnbyte ./cmd/havnbyte

fmt:
	@test -z "$$(gofmt -l cmd internal web/embed.go)" || (gofmt -l cmd internal web/embed.go && exit 1)

vet:
	CGO_ENABLED=0 $(GO) vet ./...

test:
	CGO_ENABLED=0 $(GO) test -count=1 ./cmd/... ./internal/... ./web

cross: web
	GOOS=linux GOARCH=amd64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/havnbyte-linux-amd64 ./cmd/havnbyte
	GOOS=linux GOARCH=arm64 CGO_ENABLED=0 $(GO) build -trimpath -ldflags "$(LDFLAGS)" -o bin/havnbyte-linux-arm64 ./cmd/havnbyte

check: web fmt vet test cross

clean:
	rm -rf bin web/dist
