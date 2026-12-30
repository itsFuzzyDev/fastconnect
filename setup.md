# fastconnect setup

This guide sets up a hub, one Linux environment, and one client computer. Follow the steps in order. Replace `hub.example.com` with your domain.

## What you need
- A Linux machine with systemd for the hub. A small VPS is a good choice. You can also use an old home computer. See [Run the hub on a home computer](#run-the-hub-on-a-home-computer).
- A domain name for the hub. Point it at the hub machine before you set up HTTPS.
- A Linux machine with systemd for the environment. This is the machine with the services you want to reach.
- `git`, `tar`, and `curl` or `wget`, plus internet access.

The installer uses a prebuilt `dist/` binary when one exists for the machine. If no binary exists and Go is missing, it downloads Go 1.26.2 into a temp dir and builds there. It does not install Go on the system.

## 1. Install the hub
On the hub machine, as your normal user:

```sh
git clone https://github.com/itsFuzzyDev/fastconnect.git
cd fastconnect
sudo ./scripts/install.sh hub
```

- It installs the binary at `/usr/local/bin/fastconnect`.
- It creates the system user `fastconnect`.
- It creates the `fastconnect-hub` systemd service. The service starts now and at each boot. It listens only on `127.0.0.1:8787`.
- It keeps hub state in `/var/lib/fastconnect/hub`.
- It makes a random admin token and prints it once. The token is stored in `/etc/fastconnect/hub.env`. Later runs keep it and do not print it again.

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

A modern Caddy gets and renews the certificate by itself. It also forwards WebSockets. Do not open port 8787 to the internet. Caddy ends the outer TLS connection. The inner session between your computer and the environment stays pinned and post-quantum.

## 3. Make two invites
On the hub machine, where the binary and admin token are:

```sh
export FASTCONNECT_ADMIN_TOKEN="$(sudo sed -n 's/^FASTCONNECT_HUB_ADMIN_TOKEN=//p' /etc/fastconnect/hub.env)"
fastconnect add-environment my-environment --hub https://hub.example.com
fastconnect add-client my-laptop --hub https://hub.example.com
```

Each command prints a one-time invite URL. An invite works once and expires after 10 minutes. Keep it private and make invites just before you use them.

## 4. Set up the Linux environment machine
On the environment machine, log in as your normal user and run:

```sh
git clone https://github.com/itsFuzzyDev/fastconnect.git
cd fastconnect
sudo ./scripts/install.sh environment '<environment-invite>'
```

Run it from your normal user with `sudo`, not as the root user. It enrolls the machine as you and installs `fastconnect-environment.service`. The service starts now and at each boot. Identity and config stay in `~/.config/fastconnect/environment`. The environment dials out and needs no inbound port.

Later restarts or updates reuse the saved enrollment. Run `sudo ./scripts/install.sh environment` with no invite. Check status with `systemctl status fastconnect-environment --no-pager`. To follow the logs, run `sudo journalctl -u fastconnect-environment -f`.

fastconnect does not install CuaCode or its provider keys. If you want CuaCode or another terminal program on this machine, install it and its keys yourself. To run a shell on a headless machine, install an SSH server there and forward port 22 below.

## 5. Connect from your computer
Build the binary and copy it to a directory on your PATH:

```sh
./scripts/build.sh
sudo install -m 0755 dist/fastconnect-darwin-arm64 /usr/local/bin/fastconnect
fastconnect login '<client-invite>'
fastconnect environments
```

The copy command is for an Apple Silicon Mac. Use the matching binary for your computer. The last command should say the environment is `online`. Forward a local port to a service on the environment. The first port is on your computer. The second port is on the environment loopback:

```sh
fastconnect forward my-environment 8080:3000
# open http://127.0.0.1:8080 for a service on the environment port 3000
fastconnect forward my-environment 2222:22
# in another terminal: ssh -p 2222 YOU@127.0.0.1
```

## Service commands and updates

```sh
systemctl status fastconnect-hub --no-pager
systemctl status fastconnect-environment --no-pager
sudo journalctl -u fastconnect-hub -n 50 --no-pager
sudo journalctl -u fastconnect-environment -n 50 --no-pager
```

To follow logs live, use `journalctl -u UNIT -f` with `fastconnect-hub` or `fastconnect-environment` as the unit. Press Ctrl-C to stop.

To update, pull the new code in the checkout and rerun the same install command:

```sh
git pull
sudo ./scripts/install.sh hub            # on the hub machine
sudo ./scripts/install.sh environment    # on the environment machine
```

A hub rerun keeps the admin token. An environment rerun needs no invite after the first enrollment.

## Troubleshooting
- An invite works only once and expires after 10 minutes. Run the invite commands near the time you enroll. If an invite expires, make a new one.
- If `fastconnect environments` shows the environment offline, check `systemctl status fastconnect-environment` and its logs on that machine. Also check DNS and HTTPS from that machine with `curl https://hub.example.com/healthz`. It should print `ok`.
- If the local hub health check fails, read the logs with `sudo journalctl -u fastconnect-hub -n 50 --no-pager`.
- fastconnect only carries TCP to services on the environment loopback. CuaCode, SSH, and phone access are not automatic. You set up each service yourself.

## Run the hub on a home computer
You can run the hub on an old home computer that runs Linux with systemd. The installer and the `fastconnect-hub` service work the same way there. The hub still needs a public HTTPS and WSS path to your domain, such as `hub.example.com`.

If your ISP gives you a public IPv4 address and allows inbound ports, set a DHCP reservation for the old computer in your router and forward router TCP ports 80 and 443 to that computer. Then point your domain at your public IP address. If the public IP address can change, use a dynamic DNS updater to keep the domain pointed at it.

If your router uses CGNAT or your ISP blocks inbound ports, plain port forwarding will not work. Put an outbound tunnel in front of the same loopback listener instead. Cloudflare Tunnel is the closest match to t3 remote. It can publish `hub.example.com` to `http://127.0.0.1:8787`. Tailscale Funnel or a small VPS with a reverse tunnel also works. These tools are external. fastconnect does not configure them yet, and it has no built-in outbound tunnel.

Keep the old computer powered on and connected to the internet.

## Let your agent do it

If your agent can run commands on the hub machine and the environment machine with `sudo`, give it this prompt. Change the domain and names first. Give the agent SSH access to each machine it must configure.

```text
Set up fastconnect for me. Read setup.md in the fastconnect repository and follow it. Your goal is:
- a hub at https://hub.example.com, running as fastconnect-hub.service and healthy;
- an environment named my-environment, enrolled and online as fastconnect-environment.service;
- a client invite ready for my laptop.

Use sudo where you need it. Do not ask me to run commands that you can run yourself. Ask me only for facts that you cannot find, such as the real domain, DNS access, or SSH access to a machine you cannot reach.

Check that hub.example.com resolves to the hub machine and that TCP ports 80 and 443 can reach it before you set up Caddy. Install Caddy if it is missing. Do not overwrite an existing reverse proxy configuration or firewall rules that you do not understand. Tell me what blocks you. Never expose port 8787 to the internet.

On the hub machine, run scripts/install.sh hub. Read the admin token from /etc/fastconnect/hub.env only as root. Use it to create the invites. On the environment machine, run scripts/install.sh environment with the environment invite. Change a machine only after I confirm that it is the right one. If my laptop is under your control, run fastconnect login there. If not, give me the exact login command with the client invite. Keep secrets out of your reply and out of world-readable files. Put them in a file with mode 600 and give me the path.

Do not say it works until both systemd services are active and fastconnect environments shows my-environment online. If the hub is behind NAT or CGNAT and has no usable inbound path, stop and explain my options in plain words. Do not change my network.
```
