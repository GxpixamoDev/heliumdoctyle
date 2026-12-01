# HeliumDoctyle on a Daytona custom VM

This distribution runs Pterodactyl and the Helium native supervisor in a dedicated Ubuntu 24.04 x86-64 guest with root, systemd, cgroups and ext4 quotas. Daytona terminates HTTPS. One preview on sandbox port 8080 serves the panel, console WebSockets and signed file transfers. The guest needs internet access to install Ubuntu packages, Composer packages and the upstream UI. Provide swap on small VMs. Size the guest for the games you intend to run.

## Install inside the guest

1. Obtain a browser-ready **HTTPS preview URL for port 8080** of the outer sandbox. A private sandbox can use a port-scoped signed preview. Paste it only at the installer's hidden prompt. For signed previews, choose an expiry long enough for testing. [Daytona preview documentation](https://www.daytona.io/docs/en/preview/)
2. Copy `heliumdoctyle-daytona.tar.gz` and `SHA256SUMS` into the guest. In its terminal run:

   ```bash
   sha256sum -c SHA256SUMS &&
   tar -xzf heliumdoctyle-daytona.tar.gz &&
   sudo bash HeliumDoctyle/deployment/daytona/setup install
   ```

3. Enter the preview URL and create the panel administrator when prompted on a fresh installation. For unattended use set `HELIUM_PREVIEW_FILE` and `HELIUM_PASSWORD_FILE` to private files containing the URL and administrator password and set `HELIUM_EMAIL` to the administrator email. The installer reuses an existing loopback HeliumDoctyle installation in this guest. An existing HTTPS/domain installation needs its own guest to use this recipe.

## Connect the outer sandbox to the guest

If the VM launcher already maps **sandbox TCP 8080 → guest TCP 8080** you can open the preview immediately. For a QEMU guest using user networking, add `hostfwd=tcp:0.0.0.0:8080-:8080` to its existing `-netdev user,...` when launching the VM. Keep existing SSH forwards.

For an already-running VM without that mapping, use the included `forward` helper in the **outer sandbox**. Extract the same archive there and point it at an SSH login that reaches the guest from the sandbox. For example, if guest SSH is already mapped to sandbox loopback port 2222:

```bash
bash HeliumDoctyle/deployment/daytona/forward helium@127.0.0.1 2222
```

Use the actual SSH user, host and port from your VM launcher. The helper resolves the guest interface, binds sandbox TCP 8080 and holds an SSH forward open. Leave the terminal running. Press Ctrl-C to close it. Run one forwarding method at a time. The browser web-terminal preview on port 22222 is a separate service.

## Check access and run a game

- **Inside the guest** run `sudo bash HeliumDoctyle/deployment/daytona/setup check`. It checks the guest ingress login page, the node's authentication boundary, and its authenticated connection to the native supervisor.
- **From the outer sandbox** run `curl -sS -o /dev/null -w '%{http_code}\n' http://127.0.0.1:8080/auth/login`. HTTP 421 means the guest received this probe and expects the configured preview hostname. A connection failure points to the outer port mapping.
- **In the browser** open the 8080 HTTPS preview, log in, and use **Admin → Servers → Create New** with the **Helium Native** node and nest. Use **Luanti** for a small test, or **Vanilla Minecraft Java** in a larger guest. Start the server, open **Console**, and use **Files** to upload and download a test file.
- **Game clients** need their own network route to the allocation. Luanti uses UDP, Minecraft Java uses TCP. You can test inside the guest or through a separate TCP/UDP port mapping and a reachable network endpoint. Daytona's HTTP preview serves web traffic. [Daytona preview documentation](https://www.daytona.io/docs/en/preview/)

## Refresh a signed URL

Get a fresh signed URL for sandbox port 8080 and run this inside the guest. The command updates the preview origin and restarts the gateway and panel queue. Reopen the new URL and sign in there. Game processes and their files are preserved.

```bash
sudo bash HeliumDoctyle/deployment/daytona/setup preview
```

An expired or revoked link can return 401 or 403 from Daytona. A Daytona 502 usually means it could not connect to the service behind port 8080. HTTP 421 from the guest means the request's Host or forwarded host differs from the configured preview. The forwarding layer must preserve the public host or send it in X-Forwarded-Host. [Daytona troubleshooting](https://www.daytona.io/docs/en/troubleshooting/)

The local workstation launcher uses its own guest and remains available separately.
