#!/bin/ash
# Runs inside the minimal installer root, as the server UID. /mnt/server is
# private staging, and /target is this server's persistent data directory.
set -eu
cd /mnt/server
echo "Installing Vanilla version $VANILLA_VERSION as $(id -u) into $SERVER_JARFILE"
curl -qfsSL --retry 3 --retry-all-errors --connect-timeout 10 --max-time 45 https://launchermeta.mojang.com/mc/game/version_manifest.json -o manifest.json
case "$VANILLA_VERSION" in
 latest) VANILLA_VERSION=$(jq -er '.latest.release' manifest.json) ;;
 snapshot) VANILLA_VERSION=$(jq -er '.latest.snapshot' manifest.json) ;;
esac
export VANILLA_VERSION
export CURL_HOME=/etc
url=$(jq -er --arg v "$VANILLA_VERSION" '.versions[] | select(.id==$v) | .url' manifest.json) || { echo "Unknown Minecraft version: $VANILLA_VERSION"; exit 1; }
curl -qfsSL --retry 3 --retry-all-errors --connect-timeout 10 --max-time 45 "$url" -o version.json
jq -e '(.javaVersion.majorVersion // 8) <= 21' version.json >/dev/null || { echo "Release requires a newer Java runtime"; exit 1; }
expected=$(jq -er '.downloads.server.sha1' version.json)
size=$(jq -er '.downloads.server.size' version.json)
ash /install.sh
test -f "$SERVER_JARFILE" && test "$(stat -c %s "$SERVER_JARFILE")" = "$size" || { echo "Incomplete server JAR"; exit 1; }
echo "$expected  $SERVER_JARFILE" | sha1sum -c -
temp=$(mktemp /target/.helium-install-XXXXXX)
trap 'rm -f "$temp"' EXIT
cp "$SERVER_JARFILE" "$temp"
mv -T "$temp" "/target/$SERVER_JARFILE"
echo "Verified Vanilla $VANILLA_VERSION ($size bytes, SHA-1 $expected). Installed $SERVER_JARFILE."
