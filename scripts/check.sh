#!/bin/sh
# Fast loop: sh scripts/check.sh --fast. Full gate: sh scripts/check.sh
set -e
cd "$(dirname "$0")/.."
if [ "${1:-}" = "--fast" ]; then
	[ -z "$(gofmt -l .)" ]
	go vet ./...
	exec go test -short -count=1 ./...
fi
exec go test -race -count=1 ./...
