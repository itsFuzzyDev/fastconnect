# Install the hub

[Start here](../setup.md) | **Hub** | [Environment](environment.md) | [Your computer](computer.md) | [Agent prompt](agent.md)

The hub is the one machine that needs a public address. It relays encrypted sessions and gives out one-time invites. The steps below use the automated installer on Linux with systemd.

## 1. Install the hub service

On the hub machine, log in as your normal user and run:

```sh
git clone https://github.com/itsFuzzyDev/fastconnect.git
cd fastconnect
sudo ./scripts/install.sh hub
```

The first install prints a random admin token once. Copy it. The script sets up these items:

| Item | Where it lives |
| --- | --- |
| Binary | `/usr/local/bin/fastconnect` |
| System user | `fastconnect` |
| Service | `fastconnect-hub.service`, enabled now and at boot |
| State | `/var/lib/fastconnect/hub` |
| Admin token | `/etc/fastconnect/hub.env`, readable by root and the service group |
| Listen address | `127.0.0.1:8787` only |

Later installs keep the saved token and print where it lives instead of the value.

Check the service and the local health endpoint. The last command should print `ok`:

```sh
systemctl status fastconnect-hub --no-pager
curl http://127.0.0.1:8787/healthz
```

To follow the hub logs, run `sudo journalctl -u fastconnect-hub -f`. Press Ctrl-C to stop following.

## 2. Put HTTPS in front of the hub

Point the DNS record for `hub.example.com` at the hub public IP. Allow inbound TCP ports 80 and 443 in the machine firewall and the provider firewall. Install Caddy from its official instructions at <https://caddyserver.com/docs/install>.

Put this site in your Caddyfile, usually `/etc/caddy/Caddyfile`:

```caddyfile
hub.example.com {
    reverse_proxy 127.0.0.1:8787
}
```

Reload Caddy and check the public address. It should print `ok`:

```sh
sudo systemctl reload caddy
curl https://hub.example.com/healthz
```

A modern Caddy gets and renews the certificate by itself. It also forwards WebSockets.

> [!WARNING]
> Keep port 8787 on loopback. Do not open it to the internet. Caddy ends the outer TLS connection. The inner session between a computer and an environment stays pinned and uses hybrid post-quantum key exchange.

## More ways to run the hub

<details>
<summary>Run the hub on a home computer</summary>

You can run the hub on an old home computer. The automated installer needs Linux with systemd, so an old Linux computer is the simplest choice. The hub still needs a public HTTPS and WSS path to your domain.

If your ISP gives you a public IPv4 address and allows inbound ports, set a DHCP reservation for the old computer in your router and forward router TCP ports 80 and 443 to it. Then point your domain at your public IP address. If the public IP address can change, use a dynamic DNS updater to keep the domain pointed at it.

If your router uses CGNAT or your ISP blocks inbound ports, plain port forwarding will not work. Put an outbound tunnel in front of the same loopback listener instead. Cloudflare Tunnel can publish `hub.example.com` to `http://127.0.0.1:8787`. Tailscale Funnel or a small VPS with a reverse tunnel also works. These tools are external. fastconnect does not configure them yet, and it has no built-in outbound tunnel.

Keep the old computer powered on and connected to the internet.

</details>

## Other systems

<details>
<summary>Apple Silicon macOS without systemd</summary>

macOS can run the hub from a terminal. It does not get a background service from `scripts/install.sh`.

```sh
git clone https://github.com/itsFuzzyDev/fastconnect.git
cd fastconnect
./scripts/build.sh
dist/fastconnect-darwin-arm64 hub --listen 127.0.0.1:8787
```

The first start prints a random admin token once. State lives in `~/.config/fastconnect/hub`. The command stays in the foreground. Press Ctrl-C to stop it. Put Caddy or another TLS proxy in front with the same Caddyfile.

</details>

<details>
<summary>Intel Mac and Windows</summary>

Intel Macs can build the binary from source with `./scripts/build.sh` after adding a `darwin/amd64` target. It has not been tested. Windows does not build yet. There is no launchd or Windows service installer.

</details>

## Remove a client or environment

On the hub machine, load the admin token and run the matching command:

```sh
export FASTCONNECT_ADMIN_TOKEN="$(sudo sed -n 's/^FASTCONNECT_HUB_ADMIN_TOKEN=//p' /etc/fastconnect/hub.env)"
fastconnect remove-client my-laptop --hub https://hub.example.com
fastconnect remove-environment my-environment --hub https://hub.example.com
```

Removal invalidates the token at once. It deletes unused invites for that name, closes live data sessions for that environment or device, and frees the name for a new invite. Removing an environment also closes its live control socket. Use a fresh invite to enroll again. If an enrollment response was lost, the name is already taken and the invite is spent. Remove the name here, make a new invite, and enroll again.

Removal changes only hub state. It does not delete files or stop services on the environment or device machine. A running environment that lost its hub record gets `401` on reconnect until you enroll it again.

## Updates and logs

```sh
sudo journalctl -u fastconnect-hub -n 50 --no-pager
```

To update, pull the new code in the checkout and rerun `sudo ./scripts/install.sh hub`. The rerun keeps the admin token.

Next: [Install an environment](environment.md) on the machine you want to reach.
