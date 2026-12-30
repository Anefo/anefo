#!/bin/sh
# Builds what a release needs: scripts/build.sh v0.1.0 dist
set -eu
version=$1 out=$2
mkdir -p "$out"
for target in darwin/arm64 darwin/amd64 linux/amd64 linux/arm64; do
  os=${target%/*} arch=${target#*/}
  work=$(mktemp -d)
  # Without cgo the program needs nothing from the system that it runs on.
  CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$version" -o "$work/anefo" .
  cp LICENSE README.md "$work"
  tar -czf "$out/anefo_${os}_$arch.tar.gz" -C "$work" anefo LICENSE README.md
  rm -r "$work"
done
cd "$out"
if command -v sha256sum >/dev/null; then sha256sum anefo_*.tar.gz; else shasum -a 256 anefo_*.tar.gz; fi > checksums.txt
