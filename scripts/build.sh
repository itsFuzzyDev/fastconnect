#!/usr/bin/env bash
# Cross-compile static binaries into dist/.
set -euo pipefail
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
cd "$ROOT"
mkdir -p dist
for target in darwin/arm64 linux/amd64 linux/arm64; do
  os="${target%/*}"
  arch="${target#*/}"
  out="dist/fastconnect-$os-$arch"
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -o "$out" ./cmd/fastconnect
  echo "built $out ($(wc -c < "$out" | tr -d ' ') bytes)"
done
