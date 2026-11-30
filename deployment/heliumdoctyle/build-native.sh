#!/usr/bin/env bash
# Produce a portable amd64 build for VMs that only need the game runtime.
set -euo pipefail
out=$(realpath -m "${1:?Pass an output directory}")
dir=$(cd "$(dirname "$0")" && pwd)
cd "$dir/../../native-agent"
mkdir -p "$out"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -o "$out/" ./cmd/...
javac --release 17 -d "$out" tests/Fixture.java
(cd "$out" && sha256sum helium-agent helium-node Fixture.class > SHA256SUMS)
