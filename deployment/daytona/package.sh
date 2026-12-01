#!/usr/bin/env bash
# Package a committed checkout and its verified native binaries for upload to a guest.
set -euo pipefail
out=$(realpath -m "${1:?Pass a destination folder outside the checkout}")
src=$(cd "$(dirname "$0")/../.." && pwd)
mkdir -p "$out"
work=$(mktemp -d "$out/.bundle.XXXXXX")
trap 'rm -rf "$work"' EXIT
(cd "$src/native-build" && sha256sum -c SHA256SUMS)
git -C "$src" archive --format=tar --prefix=HeliumDoctyle/ HEAD >"$work/source.tar"
tar --append -f "$work/source.tar" -C "$src" --transform='s,^,HeliumDoctyle/,' native-build/{Fixture.class,helium-agent,helium-node,SHA256SUMS}
gzip -nc "$work/source.tar" >"$work/heliumdoctyle-daytona.tar.gz"
(cd "$work" && sha256sum heliumdoctyle-daytona.tar.gz >SHA256SUMS)
for file in heliumdoctyle-daytona.tar.gz SHA256SUMS; do mv "$work/$file" "$out/$file"; done
cp "$src/deployment/daytona/README.md" "$out/README.md"
