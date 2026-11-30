# HeliumDoctyle native runtime

The Go gateway authenticates Pterodactyl requests, verifies signed WebSocket and download tokens, and connects to a Unix socket owned by the Helium supervisor. The supervisor starts games under dedicated Linux accounts with systemd resource limits, private game networking, per-user disk quotas and assigned port relays. The game runtime and reviewed installation script are selected by the Egg profile.

Use the [Ubuntu installer guide](../deployment/heliumdoctyle/README.md) to provision a node. Run the following from this directory to check the Go code.

```sh
go test -race ./...
go vet ./...
```

The runtime is derived from the [Helium native agent](https://github.com/GxpixamoDev/helium-panel/tree/d2f25309cbe91c4b13a93f607e8ac3569c794ab8/native-agent). Its license is included in this directory.
