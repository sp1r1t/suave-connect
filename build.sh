#!/bin/sh
# Builds the program for every system into plugin/bin. The same Go everywhere gives the same bytes, so
# anybody can compare: with --check, the result has to be what plugin/SHA256SUMS says.
set -eu
cd "$(dirname "$0")"
GOTOOLCHAIN=$(sed -n 's/^toolchain //p' go.mod)
export GOTOOLCHAIN GOENV=off CGO_ENABLED=0 GOFLAGS= GOEXPERIMENT= GOAMD64=v1 GOARM64=v8.0
version=$(sed -n 's/.*"version": "\(.*\)".*/\1/p' plugin/.claude-plugin/plugin.json)
rm -rf plugin/bin
mkdir -p plugin/bin
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
  system=${target%/*}
  kind=${target#*/}
  end=
  [ "$system" = windows ] && end=.exe
  GOOS=$system GOARCH=$kind go build -trimpath -buildvcs=false \
    -ldflags "-s -w -X main.version=$version" -o "plugin/bin/suave-connect-$system-$kind$end" .
done
# macOS has shasum instead.
sum() { if command -v sha256sum > /dev/null; then sha256sum "$@"; else shasum -a 256 "$@"; fi; }
cd plugin/bin
if [ "${1:-}" = --check ]; then
  sum --check --strict ../SHA256SUMS
else
  sum suave-connect-* > ../SHA256SUMS
fi
