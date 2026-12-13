#!/usr/bin/env bash
set -euo pipefail

cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."
check="${1:-all}"
if [[ $# -gt 1 || ! "$check" =~ ^(all|fmt|vet|test|race)$ ]]; then
  echo 'usage: scripts/check.sh [all|fmt|vet|test|race]' >&2
  exit 1
fi

export GOTOOLCHAIN=local GOENV=off GOWORK=off GOFLAGS=-mod=readonly
export SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0
unset GOOS GOARCH
./scripts/go-version.sh --check

if [[ "$check" == all || "$check" == fmt ]]; then
  unformatted="$(git ls-files -z -- '*.go' | xargs -0 gofmt -l --)"
  if [[ -n "$unformatted" ]]; then
    printf 'Run gofmt on:\n%s\n' "$unformatted" >&2
    exit 1
  fi
fi
if [[ "$check" == all || "$check" == vet ]]; then
  go vet ./...
  ./scripts/check-consumer.sh vet
fi
if [[ "$check" == all || "$check" == test ]]; then
  go test -count=1 -timeout=10m ./...
  ./scripts/check-consumer.sh test
  ./scripts/test-install.sh
fi
if [[ "$check" == all || "$check" == race ]]; then
  CGO_ENABLED=1 go test -race -count=1 -timeout=10m ./...
  ./scripts/check-consumer.sh race
fi
