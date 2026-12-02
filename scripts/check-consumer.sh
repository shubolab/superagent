#!/usr/bin/env bash
set -euo pipefail

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
check="${1:-all}"
if [[ $# -gt 1 || ! "$check" =~ ^(all|vet|test|race)$ ]]; then
  echo 'usage: scripts/check-consumer.sh [all|vet|test|race]' >&2
  exit 1
fi

export GOTOOLCHAIN=local GOENV=off GOWORK=off GOFLAGS=-mod=readonly
export SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0
unset GOOS GOARCH
"$root/scripts/go-version.sh" --check
cd -- "$root/tests/consumer"

if [[ "$check" == all || "$check" == vet ]]; then
  go vet ./...
fi
if [[ "$check" == all || "$check" == test ]]; then
  go test -count=1 -timeout=90s ./...
fi
if [[ "$check" == all || "$check" == race ]]; then
  CGO_ENABLED=1 go test -race -count=1 -timeout=90s ./...
fi
