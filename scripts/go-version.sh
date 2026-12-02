#!/usr/bin/env bash
set -euo pipefail

if [[ $# -gt 1 ]]; then
  echo 'usage: scripts/go-version.sh [--check]' >&2
  exit 1
fi

root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
version="$(awk '
  /^\[tools\][[:space:]]*$/ { tools = 1; next }
  /^\[/ { tools = 0 }
  tools && /^[[:space:]]*go[[:space:]]*=/ {
    sub(/^[^=]*=[[:space:]]*"/, "")
    sub(/"[[:space:]]*$/, "")
    print
  }
' "$root/mise.toml")"
if [[ ! "$version" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo 'mise.toml must declare one exact Go version in [tools]' >&2
  exit 1
fi

case "${1:-}" in
  '') ;;
  --check)
    actual="$(GOTOOLCHAIN=local go env GOVERSION)"
    if [[ "$actual" != "go$version" ]]; then
      echo "Go $version required by mise.toml; found $actual" >&2
      exit 1
    fi
    ;;
  *) echo 'usage: scripts/go-version.sh [--check]' >&2; exit 1 ;;
esac
printf '%s\n' "$version"
