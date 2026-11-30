#!/bin/sh
# Run only on a fresh, disposable systemd node with Java 21 and Python 3.
set -eu
: "${1:?usage: tests/prepare-node.sh /path/to/agent-binary}"
cd "$(dirname "$0")/.."
test "$(id -u)" = 0
test "$(stat -fc %T /sys/fs/cgroup)" = cgroup2fs
test ! -e /etc/helium-agent/servers.json
install -d -m 0700 /etc/helium-agent
install -d /usr/local/share/helium-fixture
javac -d /usr/local/share/helium-fixture tests/Fixture.java
for user in helium-one helium-two; do
    useradd --system --user-group --no-create-home --shell /usr/sbin/nologin "$user"
done
python3 - <<'PY'
import json
from pathlib import Path
servers = []
for i, user in enumerate(("helium-one", "helium-two"), start=1):
    servers.append({"id": f"00000000-0000-4000-8000-{i:012}", "user": user,
                    "argv": ["/usr/bin/java", "-Xms16m", "-Xmx64m", "-XX:+UseSerialGC", "-XX:MaxDirectMemorySize=512m",
                             "-cp", "/usr/local/share/helium-fixture", "Fixture"],
                    "memory_mib": 192, "cpu_percent": 25, "tasks": 64})
Path("/etc/helium-agent/servers.json").write_text(json.dumps(servers))
PY
install -m 0755 "$1" /usr/local/bin/helium-agent
install -m 0644 deployment/helium-agent.service /etc/systemd/system/
systemctl daemon-reload
systemctl start helium-agent
