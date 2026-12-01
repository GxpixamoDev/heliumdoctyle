# HeliumDoctyle on Ubuntu

HeliumDoctyle uses the Pterodactyl Panel v1.15.2 source, original React frontend, and original Blade administration screens. MariaDB stores Panel data. PHP-FPM and nginx serve the application, and systemd runs the queue, scheduler, native Helium gateway and per-game supervisor. The installer verifies the published upstream web assets and builds the included Go agent from its locked dependencies.

## Install in a dedicated VM

Copy this checkout into a fresh Ubuntu 24.04 x86-64 VM running systemd. Run from the directory containing artisan and install.sh.

```bash
sudo bash install.sh
```

Enter the administrator email and password when prompted. The default configuration creates four game accounts, four loopback allocations on ports 25565–25568 and a 2 GiB quota-enabled game volume. To publish games on the VM’s network interface and choose more disk space, specify the guest's assigned IPv4 address and storage size on the first install. For example:

```bash
sudo env HELIUM_GAME_IP=192.168.1.50 HELIUM_DATA_GIB=8 bash install.sh
```

For public HTTPS, point your hostname at the VM and install its certificate and private key at `/etc/letsencrypt/live/HOST/fullchain.pem` and `privkey.pem`. On first install set `HELIUM_DOMAIN=panel.hosting.playhelium.click` via `sudo env`. Allow TCP 443 for the Panel, TCP 8443 for its gateway and the game allocations you assign. Set HELIUM_GAME_IP to the guest address receiving forwarded game traffic if the VM has multiple interfaces.

For unattended setup set HELIUM_EMAIL and HELIUM_PASSWORD_FILE to the administrator email and a private password file. Reruns use the existing account and database. Use the same address, HELIUM_DATA_GIB and HELIUM_SLOTS when resuming. Network access is required to download dependencies, compiled assets and the native release.

Open http://127.0.0.1:8080 inside the VM. From another machine, run the following with the VM’s SSH login and keep the connection open, then open that same address in your browser.

```bash
ssh -N -L 127.0.0.1:8080:127.0.0.1:8080 -L 127.0.0.2:8443:127.0.0.2:8443 user@vm-address
```

For a smaller install on the guest, prebuild on a trusted machine with Go 1.24+ and a JDK. Run `bash deployment/heliumdoctyle/build-native.sh /path/to/native-build`, copy that directory to the VM, and pass `HELIUM_NATIVE_PREBUILT=/absolute/path/to/native-build` via `sudo env` when running the installer. The guest verifies the build checksums and installs the Java runtime.

## Create a game server

In **Admin → Servers → Create New**, choose the owner, **Helium Native** node, an available allocation, and a **Helium Native** nest Egg. Luanti uses the packaged Minetest engine. Vanilla Minecraft Java uses a confined installer with the reviewed Mojang download script and Java 21. Leave the native Egg’s startup command and image identifier selected. Set nonzero RAM and disk limits within the native pool capacity. For Minecraft, review the EULA in the server file manager before starting.

The file manager creates tar.gz archives and extracts tar.gz and ZIP archives. The native gateway accepts the supported Egg profiles and validates the Panel’s signed websocket and file tokens. Each game runs as a separate Linux user with systemd and filesystem quotas. The installer seeds the two native Eggs. The upstream Egg importer is available in the administration screens. Arbitrary container images, SFTP, cross-node transfers, remote file pulls, and S3 backups need additional native implementations. Local backups use the existing Pterodactyl local backup adapter identifier.

## Inspect services

```bash
systemctl status nginx php8.3-fpm mariadb helium-node helium-agent heliumdoctyle-queue heliumdoctyle-schedule.timer
journalctl -u helium-node -u helium-agent --since today
```

For a custom VM nested inside Daytona, the [Daytona guest guide](../daytona/README.md) covers the single-port HTTPS preview, sandbox-to-guest forwarding and signed-link renewal.
