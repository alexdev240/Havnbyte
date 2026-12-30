#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

echo "==> Checking Go formatting"
unformatted="$(gofmt -l cmd internal web/embed.go)"
if [[ -n "$unformatted" ]]; then
  echo "Unformatted files:"
  echo "$unformatted"
  exit 1
fi

echo "==> Checking web app (typecheck, lint, test, build)"
(
  cd web
  if [[ -d node_modules ]]; then
    npm run check
  else
    npm ci
    npm run check
  fi
)

echo "==> Running go vet"
CGO_ENABLED=0 go vet ./cmd/... ./internal/... ./web

echo "==> Running go test"
CGO_ENABLED=0 go test -count=1 ./cmd/... ./internal/... ./web

echo "==> Building binaries"
mkdir -p bin
VERSION="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"
LDFLAGS="-s -w -X github.com/alexdev240/havnbyte/internal/version.Version=${VERSION}"
CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" -o bin/havnbyte ./cmd/havnbyte
GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" -o bin/havnbyte-linux-amd64 ./cmd/havnbyte
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "$LDFLAGS" -o bin/havnbyte-linux-arm64 ./cmd/havnbyte

echo "==> All checks passed"
