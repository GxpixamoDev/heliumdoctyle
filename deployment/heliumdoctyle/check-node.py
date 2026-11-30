"""Check the installed gateway identity and its authenticated supervisor connection."""
import json
import sys
import time
import urllib.error
import urllib.request
from pathlib import Path

config = json.loads(Path("/etc/helium-node/config.json").read_text())
targets = [config["Audience"]]
if config.get("BehindProxy"):
    local = "http://" + config["Listen"]
    targets = [local] if "--local-only" in sys.argv else [local, config["Audience"]]
for target in targets:
    for attempt in range(12):
        try:
            request = urllib.request.Request(
                target + "/api/servers",
                headers={"Authorization": "Bearer " + config["Token"]},
            )
            with urllib.request.urlopen(request, timeout=5) as response:
                agent = response.headers.get("User-Agent", "")
                if not agent.startswith("Helium Native/") or not agent.endswith("(id:" + config["TokenID"] + ")"):
                    raise ValueError("Unexpected gateway identity")
                if not isinstance(json.load(response), (dict, list)):
                    raise ValueError("Invalid server inventory")
            break
        except (OSError, ValueError) as error:
            if attempt == 11:
                raise SystemExit("Helium gateway check failed: " + str(error))
            time.sleep(1)
