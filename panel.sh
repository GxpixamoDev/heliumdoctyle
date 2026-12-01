#!/usr/bin/env bash
set -euo pipefail

auto_preview=false
case "${1:-}" in
    --auto-preview) auto_preview=true ;;
    '') ;;
    *) echo 'Usage: panel.sh [--auto-preview]' >&2; exit 2 ;;
esac

sandbox=${DAYTONA_SANDBOX_ID:-}
key=${DAYTONA_API_KEY:-}
unset DAYTONA_API_KEY
if [[ -n $sandbox && -n $key ]]; then auto_preview=true; fi

work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
curl -fsSL --retry 3 -o "$work/panel.tar.gz" \
    https://codeload.github.com/GxpixamoDev/heliumdoctyle/tar.gz/refs/heads/main
mkdir "$work/source"
tar -xzf "$work/panel.tar.gz" --strip-components=1 -C "$work/source"

preview_file=${HELIUM_PREVIEW_FILE:-}
generated=false
if [[ -z $preview_file && $auto_preview == true ]]; then
    [[ -n $sandbox ]] || read -rp 'Daytona sandbox ID or name: ' sandbox </dev/tty
    [[ $sandbox =~ ^[A-Za-z0-9_-]+$ ]] || { echo 'Invalid sandbox ID or name.' >&2; exit 1; }
    if [[ -z $key ]]; then
        read -rsp 'Daytona API key: ' key </dev/tty
        printf '\n' >/dev/tty
    fi
    [[ -n $key && $key != *[[:space:]]* ]] || { echo 'Invalid Daytona API key.' >&2; exit 1; }
    preview_file="$work/preview-url"
    printf 'Authorization: Bearer %s\n' "$key" |
        curl --disable --fail --silent --show-error --max-time 30 --header @- \
            "https://app.daytona.io/api/sandbox/$sandbox/ports/8080/signed-preview-url?expiresInSeconds=86400" |
        python3 -c 'import json, sys; print(json.load(sys.stdin)["url"])' >"$preview_file"
    generated=true
fi
unset key

command=(bash "$work/source/deployment/daytona/setup" install)
if [[ -n $preview_file ]]; then command=(env "HELIUM_PREVIEW_FILE=$preview_file" "${command[@]}"); fi
if (( EUID != 0 )); then command=(sudo "${command[@]}"); fi
"${command[@]}"

if [[ $generated == true ]]; then
    # Show the private browser link only on the operator's terminal.
    if [[ -t 1 ]]; then
        printf 'Open your panel (private link, valid for 24 hours): '
        cat "$preview_file"
    else
        echo 'Read the generated preview URL with: sudo jq -r .Issuer /etc/helium-node/config.json'
    fi
fi
