"""Run as root in a disposable systemd/cgroup v2 node prepared as in README."""
import http.client
import json
import os
from pathlib import Path
import pwd
import socket
import subprocess
import time
import uuid

IDS = ["00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002"]
USERS = ["helium-one", "helium-two"]
SOCKET = "/run/helium-agent/control.sock"
TAG = uuid.uuid4().hex


class Control(http.client.HTTPConnection):
    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(40)
        self.sock.connect(SOCKET)


def api(i, action="", data=None):
    conn = Control("localhost")
    try:
        conn.request("POST" if action else "GET", f"/servers/{IDS[i]}" + ("/" + action if action else ""),
                     None if data is None else json.dumps(data))
        response = conn.getresponse()
        body = response.read()
        assert response.status in (200, 204), (response.status, body)
        return json.loads(body) if body else None
    finally:
        conn.close()


def wait(check, seconds=20):
    deadline = time.monotonic() + seconds
    while time.monotonic() < deadline:
        result = check()
        if result:
            return result
        time.sleep(0.15)
    raise AssertionError(f"timed out waiting for {check}")


def echo(i, line):
    api(i, "console", {"line": line})
    expected = f"echo {USERS[i]} {line}"
    def received():
        logs = subprocess.check_output(["journalctl", "--quiet", "--unit", f"helium-{IDS[i]}.service",
                                        "-n", "80", "-o", "cat"], text=True)
        return expected in logs.splitlines()
    wait(received)


def pid(i):
    return int(api(i)["MainPID"])


def java_running(i):
    proc = Path(f"/proc/{pid(i)}/comm")
    try:
        return proc.read_text().strip() == "java"
    except FileNotFoundError:
        return False


def work(i):
    return Path("/var/lib/helium-" + IDS[i])


def verify_identity_limits(i):
    status = api(i)
    proc = Path("/proc") / status["MainPID"]
    uid = pwd.getpwnam(USERS[i]).pw_uid
    assert uid != 0 and (proc / "status").read_text().split("Uid:")[1].splitlines()[0].split() == [str(uid)] * 4
    cg = Path("/sys/fs/cgroup") / status["ControlGroup"].lstrip("/")
    assert (proc / "cgroup").read_text().strip() == "0::" + status["ControlGroup"]
    assert int((cg / "memory.max").read_text()) == 192 * 1024 ** 2
    quota, period = map(int, (cg / "cpu.max").read_text().split())
    assert quota * 4 == period
    assert int((cg / "pids.max").read_text()) == 64
    assert int((cg / "memory.swap.max").read_text()) == 0
    assert int(status["MemoryCurrent"]) > 0 and int(status["CPUUsageNSec"]) > 0
    print(f"{USERS[i]} PID {proc.name}, UID {uid}, 192 MiB, CPU 25%, tasks 64, swap 0", flush=True)
    return cg


def check():
    for i in range(2):
        api(i, "start")
        wait(lambda: java_running(i))
        echo(i, TAG)
    old = [pid(0), pid(1)]
    assert len(set(old)) == 2
    assert pwd.getpwnam(USERS[0]).pw_uid != pwd.getpwnam(USERS[1]).pw_uid
    cgroups = [verify_identity_limits(i) for i in range(2)]
    assert cgroups[0] != cgroups[1]
    for i in range(2):
        for path in [work(1-i), Path(SOCKET)]:
            mode = "-x" if path.is_dir() else "-w"
            result = subprocess.run(["runuser", "-u", USERS[i], "--", "test", mode, str(path)])
            assert result.returncode == 1, (USERS[i], path, result.returncode)
    def throttled():
        return int(dict(line.split() for line in (cgroups[0] / "cpu.stat").read_text().splitlines())["nr_throttled"])
    before = throttled()
    echo(0, "load " + TAG)
    assert throttled() > before
    subprocess.run(["systemctl", "restart", "helium-agent.service"], check=True)
    wait(lambda: Path(SOCKET).is_socket())
    assert [pid(0), pid(1)] == old
    echo(0, TAG + "-reconnected")
    api(0, "console", {"line": "crash"})
    wait(lambda: pid(0) not in (0, old[0]) and java_running(0))
    echo(0, TAG + "-recovered")
    assert int(api(0)["NRestarts"]) >= 1 and pid(1) == old[1]
    print("Console delivery, CPU throttling, agent restart and crash recovery passed.", flush=True)
    pre_oom = pid(0)
    events = cgroups[0].parent / "memory.events"
    def oom_kills():
        return int(dict(line.split() for line in events.read_text().splitlines())["oom_kill"])
    before_oom = oom_kills()
    api(0, "console", {"line": "memory-pressure"})
    wait(lambda: pid(0) not in (0, pre_oom) and java_running(0))
    assert oom_kills() > before_oom and pid(1) == old[1]
    echo(0, TAG + "-after-oom")
    print("Cgroup OOM kill and restart passed while the other JVM stayed live.", flush=True)
    marker = work(0) / "shutdown.txt"
    marker.unlink(missing_ok=True)
    api(0, "stop")
    assert marker.read_text() == USERS[0]
    time.sleep(2)
    assert pid(0) == 0 and pid(1) == old[1]
    echo(1, TAG + "-still-live")
    api(1, "restart")
    wait(lambda: java_running(1))
    echo(1, TAG + "-restarted")
    assert pid(1) != old[1]
    print("Graceful stop ran the JVM shutdown hook. The peer stayed live and explicit restart passed.", flush=True)


if __name__ == "__main__":
    try:
        check()
    finally:
        for index in range(2):
            api(index, "stop")
