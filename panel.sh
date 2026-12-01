#!/usr/bin/env bash
set -euo pipefail

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
curl -fsSL --retry 3 -o "$work/panel.tar.gz" \
    https://codeload.github.com/GxpixamoDev/heliumdoctyle/tar.gz/refs/heads/main
tar -xzf "$work/panel.tar.gz" --strip-components=1 -C "$work"

if (( EUID == 0 )); then
    bash "$work/deployment/daytona/setup" install
else
    sudo bash "$work/deployment/daytona/setup" install
fi
