#!/bin/sh
# Builds bin/ludlite (static, no cgo) with Docker; Go need not be installed.
set -e
cd "$(dirname "$0")"
docker run --rm -v "$PWD":/src -v ludlite-gomod:/go/pkg/mod -v ludlite-gocache:/root/.cache/go-build -w /src \
  golang:1.26.12-bookworm sh -c "go mod tidy && gofmt -l -w . && go vet ./... && go test ./... && CGO_ENABLED=0 go build -trimpath -ldflags='-s -w' -o bin/ludlite . && chown -R $(id -u):$(id -g) /src"
ls -la bin/ludlite
