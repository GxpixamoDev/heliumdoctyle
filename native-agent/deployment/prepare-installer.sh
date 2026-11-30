#!/bin/sh
# On a Debian node with busybox-static, curl, ca-certificates and jq installed.
set -eu
root=/usr/local/lib/helium-installer
install -d -m 0755 "$root" "$root/bin" "$root/etc/ssl/certs" "$root/mnt/server" "$root/target"
install -m 0755 /bin/busybox "$root/bin/busybox"
for cmd in ash mkdir id stat sha1sum mktemp cp mv rm; do ln -sfn busybox "$root/bin/$cmd"; done
for cmd in curl jq; do
 src=/usr/bin/$cmd
 install -m 0755 "$src" "$root/bin/$cmd"
 ldd "$src" | awk '/=> \// {print $3} $1 ~ /^\// {print $1}' | sort -u | while read -r lib; do
  install -D -m 0755 "$lib" "$root$lib"
 done
done
install -m 0644 /etc/ssl/certs/ca-certificates.crt "$root/etc/ssl/certs/"
# The original Egg invokes curl directly. Bound idle transfers and retry transient errors.
cat > "$root/etc/.curlrc" <<'CURL'
fail
retry = 2
retry-all-errors
connect-timeout = 10
speed-limit = 1024
speed-time = 15
max-time = 1800
CURL
chmod 0644 "$root/etc/.curlrc"
touch "$root/etc/resolv.conf" "$root/install.sh"
install -m 0755 "$(dirname "$0")/vanilla-install.sh" "$root/run-install"
