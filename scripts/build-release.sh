#!/usr/bin/env bash
set -euo pipefail

if [[ $# -ne 2 || ! "$1" =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]]; then
  echo 'usage: scripts/build-release.sh vMAJOR.MINOR.PATCH NEW_OUTPUT_DIRECTORY' >&2
  exit 1
fi
tag="$1"
mkdir -- "$2"
output="$(cd -- "$2" && pwd)"
cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.."

export GOTOOLCHAIN=local GOENV=off GOWORK=off GOFLAGS='' CGO_ENABLED=0
export GOEXPERIMENT='' GOAMD64=v1 GOARM64=v8.0
export SUPERAGENT_ANTHROPIC_LIVE=0 SUPERAGENT_ANTHROPIC_EVAL=0
./scripts/go-version.sh --check

assets=()
for os in linux darwin; do
  for arch in amd64 arm64; do
    name="superagent_${tag}_${os}_${arch}"
    GOOS="$os" GOARCH="$arch" go build -mod=readonly -trimpath -buildvcs=false \
      -ldflags='-s -w -buildid=' -o "$output/$name" ./cmd/superagent
    assets+=("$name")
  done
done

cd -- "$output"
if command -v sha256sum >/dev/null 2>&1; then
  sha256sum "${assets[@]}" > SHA256SUMS
else
  shasum -a 256 "${assets[@]}" > SHA256SUMS
fi
