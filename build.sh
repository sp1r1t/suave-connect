#!/bin/sh
# Builds the program for every system into plugin/bin, with the checksums beside them.
set -eu
cd "$(dirname "$0")"
version=$(sed -n 's/.*"version": "\(.*\)".*/\1/p' plugin/.claude-plugin/plugin.json)
rm -rf plugin/bin
mkdir -p plugin/bin
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64 windows/arm64; do
  system=${target%/*}
  kind=${target#*/}
  end=
  [ "$system" = windows ] && end=.exe
  CGO_ENABLED=0 GOOS=$system GOARCH=$kind go build -trimpath -buildvcs=false \
    -ldflags "-s -w -X main.version=$version" -o "plugin/bin/suave-connect-$system-$kind$end" .
done
cd plugin/bin
sha256sum suave-connect-* > SHA256SUMS
