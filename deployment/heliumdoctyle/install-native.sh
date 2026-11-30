#!/usr/bin/env bash
set -euo pipefail
umask 022
dir=$(cd "$(dirname "$0")" && pwd)
agent=$(realpath "$dir/../../native-agent")
state=/var/lib/heliumdoctyle-native
slots=4
data_gib=2
node_config=''
fail() { echo "HeliumDoctyle: $*" >&2; exit 1; }
while (($#)); do
    case $1 in
        --node-config) node_config=$(realpath "${2:?}"); shift 2;;
        --slots) slots=${2:?}; shift 2;;
        --data-gib) data_gib=${2:?}; shift 2;;
        *) fail "Unknown option: $1";;
    esac
done
. /etc/os-release
[[ $EUID == 0 && $ID == ubuntu && $VERSION_ID == 24.04 && -d /run/systemd/system && -f $node_config ]] || fail "Use Ubuntu 24.04, sudo and --node-config PATH."
[[ $slots =~ ^[1-9][0-9]?$ && $slots -le 64 && $data_gib =~ ^[1-9][0-9]{0,5}$ ]] || fail "Invalid capacity."
install -d -m0700 "$state"
exec 8>"$state/lock"
flock -n 8 || fail "Another native install is running."
if [[ ! -e $state/owned ]]; then
    for path in /etc/helium-agent /etc/helium-node /var/lib/helium-registry; do
        [[ ! -e $path ]] || fail "Existing native installation at $path."
    done
    touch "$state/owned"
fi
export DEBIAN_FRONTEND=noninteractive
apt-get update -qq
if [[ -z ${HELIUM_NATIVE_PREBUILT:-} && -d $agent/../native-build ]]; then HELIUM_NATIVE_PREBUILT="$agent/../native-build"; fi
packages=(openjdk-21-jre-headless iproute2 quota e2fsprogs busybox-static curl ca-certificates jq python3)
if ! modprobe -n quota_v2 >/dev/null 2>&1; then packages+=("linux-modules-extra-$(uname -r)"); fi
if [[ -z ${HELIUM_NATIVE_PREBUILT:-} ]]; then packages+=(golang-1.24-go openjdk-21-jdk-headless); fi
apt-get -o DPkg::Lock::Timeout=180 install -y --no-install-recommends "${packages[@]}"
if ! dpkg-query -W -f='${Status}' minetest-server 2>/dev/null | grep -q 'ok installed'; then
    systemctl mask minetest-server.service
    apt-get -o DPkg::Lock::Timeout=180 install -y --no-install-recommends minetest-server
fi
if [[ -n ${HELIUM_NATIVE_PREBUILT:-} ]]; then
    build=$(realpath "$HELIUM_NATIVE_PREBUILT")
    (cd "$build" && sha256sum -c SHA256SUMS)
else
    build=$(mktemp -d)
    trap 'rm -rf -- "$build"' EXIT
    GOTOOLCHAIN=local PATH="/usr/lib/go-1.24/bin:$PATH" bash "$dir/build-native.sh" "$build"
fi
make_account() {
  if ! id "$1" >/dev/null 2>&1; then useradd --system --user-group --no-create-home --shell /usr/sbin/nologin "$1"; fi
  [[ $(id -gn "$1") == "$1" && $(id -Gn "$1") == "$1" && $(id -u "$1") != 0 ]] || fail "Invalid service account $1."
}
make_account helium-node
install -d -m0700 /etc/helium-agent
install -d -m0750 -g helium-node /etc/helium-node
install -d /usr/local/share/helium-fixture
install -m0644 "$build/Fixture.class" /usr/local/share/helium-fixture/
for exe in helium-agent helium-node; do
  install -m0755 "$build/$exe" "/usr/local/bin/$exe.new"
  mv -f "/usr/local/bin/$exe.new" "/usr/local/bin/$exe"
  install -m0644 "$agent/deployment/$exe.service" /etc/systemd/system/
done
install -d /etc/systemd/system/helium-agent.service.d
install -m0644 "$agent/deployment/native-pool.conf" /etc/systemd/system/helium-agent.service.d/
test -x /usr/lib/minetest/minetestserver
jq '.["helium/luanti:5"].argv[0] = "/usr/lib/minetest/minetestserver"' "$agent/deployment/profiles/luanti.json" >"$state/runtime.tmp"
install -m0600 "$state/runtime.tmp" /etc/helium-agent/runtimes.json
if [[ ! -e /etc/helium-agent/servers.json ]]; then
  (umask 077; echo '[]' >/etc/helium-agent/servers.json)
fi
mem=$(awk '/^MemTotal:/ {print int($2/1024)}' /proc/meminfo)
cpu=$(( $(nproc) * 100 ))
for i in $(seq 1 "$slots"); do make_account "helium-game$i"; done
if [[ ! -e /etc/helium-agent/pool.json ]]; then
  python3 - "$slots" "$mem" "$cpu" >"$state/pool.tmp" <<'PY'
import json,sys,uuid
slots,mem,cpu=map(int,sys.argv[1:])
argv=["/usr/bin/java","-Xms16m","-Xmx64m","-XX:+UseSerialGC","-cp","/usr/local/share/helium-fixture","Fixture"]
print(json.dumps([dict(id=str(uuid.uuid4()),user=f"helium-game{i}",argv=argv,memory_mib=mem,cpu_percent=cpu,tasks=256) for i in range(1,slots+1)]))
PY
  install -m0600 "$state/pool.tmp" /etc/helium-agent/pool.json
fi
bash "$agent/deployment/prepare-installer.sh"
data=/var/lib/helium-data
install -d -m0755 "$data"
mountunit=$(systemd-escape -p --suffix=mount "$data")
if ! mountpoint -q "$data"; then
  [[ -z $(ls -A "$data") ]] || fail "Refusing to cover an existing game data directory."
  img="$state/games.ext4"
  if [[ ! -f $img ]]; then
    avail=$(df --output=avail -k "$state" | tail -1)
    size=${data_gib:-$((avail * 3 / 4 / 1048576))}
    ((size >= 1)) || fail "At least 1 GiB is required for game data. Use a larger disk or a separate quota-enabled data mount."
    truncate -s "${size}G" "$img.new"
    mkfs.ext4 -q -F -O quota "$img.new"
    mv "$img.new" "$img"
  fi
  cat >/etc/systemd/system/"$mountunit" <<UNIT
[Unit]
Description=Helium game data with per-user quotas
[Mount]
What=$img
Where=$data
Type=ext4
Options=loop,usrquota,nodev,nosuid
[Install]
WantedBy=local-fs.target
UNIT
  systemctl daemon-reload
  systemctl enable --now "$mountunit"
fi
[[ $(LC_ALL=C quotaon -pu "$data" || true) == *" is on" ]] || fail "User quotas must be enabled on $data."

jq -e '(.Token | type=="string" and length>=32) and (.TokenID | type=="string" and length>0)' "$node_config" >/dev/null || fail "Invalid native gateway configuration."
install -m0640 -o root -g helium-node "$node_config" /etc/helium-node/config.json
if jq -e '.BehindProxy == true' "$node_config" >/dev/null; then
  echo "The gateway will listen behind your configured HTTPS reverse proxy."
fi
systemctl daemon-reload
systemctl enable --now helium-node
systemctl restart helium-agent helium-node
# Wait for the local control socket and both service units.
for attempt in {1..20}; do
  if [[ -S /run/helium-agent/control.sock ]] && systemctl is-active --quiet helium-node; then break; fi
  sleep 1
done
systemctl is-active --quiet helium-agent helium-node
test -S /run/helium-agent/control.sock
python3 "$dir/check-node.py" --local-only
touch "$state/complete"
echo "Helium native node installed."
