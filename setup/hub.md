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

The first install builds the binary from the current checkout and ignores `dist/`. The installer prints a random admin token once. Copy it. The script sets up these items:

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

## Update the hub

To see recent logs at any time, run `sudo journalctl -u fastconnect-hub -n 50 --no-pager`. To follow logs live, use `-f` instead and press Ctrl-C to stop.

Pull the new code and run the installer again:

```sh
git pull --ff-only
sudo ./scripts/install.sh hub
```

The rerun keeps `hub.env` and the admin token. It builds a fresh binary from the pulled source and ignores `dist/`, so a binary left over from an earlier `build.sh` run is never installed by accident. To install a binary you already built and verified, pass its path explicitly:

```sh
sudo FASTCONNECT_BIN=/path/to/fastconnect ./scripts/install.sh hub
```

Before replacing `/usr/local/bin/fastconnect` on a hub that already has `/var/lib/fastconnect/hub/hub.json`, the installer runs `scripts/backup-hub.sh` into `/var/backups/fastconnect`. Each archive is named `hub-pre-update-<UTC timestamp>-<pid>.tar`, owned by `root:root` with mode `0600` inside a `0700` directory. The installer runs the backup with `FASTCONNECT_ROOT` unset so it always reads the real system paths. The installer never overwrites an existing archive, never deletes old archives, and never keeps `.bak` copies of old binaries. A first install with no `hub.json` skips this backup. If the pre-update backup fails, the installer stops before replacing the binary and prints an error without rollback steps, because nothing was replaced.

After an update, check that the service is active and both health endpoints print `ok`:

```sh
systemctl is-active fastconnect-hub
curl http://127.0.0.1:8787/healthz
curl https://hub.example.com/healthz
```

From a logged-in computer, run `fastconnect environments` and confirm your environments show `online`.

> [!NOTE]
> The installer has passed dry-run checks on macOS, and backup and restore scripts have passed temp-directory tests on macOS. A real systemd install, live update, and restore under systemd have not yet been run on a real Linux host. Test on a non-production Linux machine first.

## Roll back a failed update

The installer does not roll back by itself. It prints rollback steps only when the update had existing hub state and its pre-update state backup succeeded. A failure in that pre-update backup stops before anything is replaced and prints the backup error without rollback steps. A first install with no prior state prints its failure error (plus journal logs when the service fails) without rollback steps.

When an updated hub fails to restart, stay active, or pass the health check, put a known-good binary back in place by copying it directly. Do not rerun `scripts/install.sh hub` to replace the binary, because rerunning it takes a new pre-update backup of the already broken state and offers that newer backup in its rollback message:

1. Copy a known-good binary directly to `/usr/local/bin/fastconnect`:

   ```sh
   sudo install -m 0755 -o root -g root /path/to/known-good-fastconnect /usr/local/bin/fastconnect
   ```

2. Choose what to do with hub state. Use one of the two options below.

   - To put back the pre-update state archive (the path is in the installer's failure output and in `/var/backups/fastconnect`), run `restore-hub.sh`. It stops the service, restores `hub.json` and `hub.env` with their correct owners and modes, restarts the service, and checks health:

     ```sh
     sudo ./scripts/restore-hub.sh --yes /var/backups/fastconnect/hub-pre-update-YYYYMMDDTHHMMSSZ-<pid>.tar
     ```

   - To keep the current hub state and only run the known-good binary, restart the service and check health yourself:

     ```sh
     sudo systemctl restart fastconnect-hub.service
     curl http://127.0.0.1:8787/healthz
     ```

     The last command should print `ok`.

`hub.json` carries a `version` field (currently `1`). A binary refuses a state file with a different version, and fastconnect has no automatic state migrations. When a newer binary wrote a newer state version, running the older binary against current state fails to start until you restore the matching pre-update state with `restore-hub.sh`. Restoring the pre-update state rolls back any invites created or enrollments added after that backup, so re-check recent enrollments after a state rollback.

## Back up and restore the hub

A hub backup holds the two files that decide what the hub trusts:

- `/var/lib/fastconnect/hub/hub.json` holds enrolled environment and client names, token hashes, certificate fingerprints, pending invite hashes, and the admin token hash.
- `/etc/fastconnect/hub.env` holds `FASTCONNECT_HUB_ADMIN_TOKEN`. On startup the hub hashes this token into its admin check, so the archive contains your admin token in plain text. Treat every backup like a password.

The backup does not include Caddy configuration or certificates, DNS records, or the private keys and tokens stored on each environment or client machine. Those keys and tokens stay on their own machines, which is why a restored hub recognizes your existing environments and clients without re-enrolling them.

Run backup as root on Linux from the checkout. Pass a path that does not exist yet:

```sh
sudo ./scripts/backup-hub.sh /root/fastconnect-hub-$(date -u +%Y%m%dT%H%M%SZ).tar
```

`backup-hub.sh` uses only standard Linux tools (`tar`, `mktemp`, `ln`, `chmod`). It writes an uncompressed tar archive containing exactly two regular files at its root, `hub.json` and `hub.env`. The archive gets mode `0600`. The script refuses to overwrite any existing file or symlink, never deletes any backup, and never prints token values. The hub writes `hub.json` atomically, so a backup reads a complete state file even while the service is running. Schedule regular backups and keep off-site copies, because an archive on the same disk dies with that VPS.

To restore on an existing Linux hub:

```sh
sudo ./scripts/restore-hub.sh /path/to/backup.tar
```

Restore validates the archive before it touches the service or any live file. It accepts only an archive holding `hub.json` and `hub.env` as regular files, and rejects extra entries, missing entries, directories, symlinks, hard links, duplicate names, and path traversal names. If `hub.json` already exists and is non-empty, restore asks you to type `yes` on a terminal. For non-interactive runs, pass `--yes` after checking the backup path yourself:

```sh
sudo ./scripts/restore-hub.sh --yes /path/to/backup.tar
```

Once validated and confirmed, restore ensures `/var/lib/fastconnect` and the state directory are `0700` `fastconnect:fastconnect` and `/etc/fastconnect` is `0750` `root:fastconnect`, then stops `fastconnect-hub.service`, replaces the files with their required owners and modes (`hub.json` at `0600` `fastconnect:fastconnect`, `hub.env` at `0640` `root:fastconnect`), restarts the service, waits for `systemctl is-active`, and checks `http://127.0.0.1:8787/healthz` when `curl` is installed. Restore never deletes the backup archive. `--no-restart` exists only for tests: it refuses to run without `FASTCONNECT_ROOT` pointing at a temp directory that does not resolve to `/`, skips `chown`, and never touches systemd.

### Off-site copies

Keep more than one dated copy away from the VPS, for example on your own computer and in encrypted storage. Never make the archive group- or world-readable to move it, and never commit it to git.

To pull a copy to your computer without widening permissions on the server or printing secrets, run on your computer:

```sh
(umask 077; ssh youruser@hub.example.com 'sudo cat /root/fastconnect-hub-YYYYMMDDTHHMMSSZ.tar' > fastconnect-hub-backup.tar)
```

The subshell `umask 077` makes the local file mode `0600` from creation. Copy `fastconnect-hub-backup.tar` into your backup storage. Keep several dated copies rather than replacing one file each time, and prune old copies yourself only after checking newer ones.

## Recover on a new VPS

Use these steps when the old VPS is gone and you have an off-site backup archive on your computer.

1. Create a fresh Linux VPS with the same architecture and open TCP ports 80 and 443. Install `git`, `tar`, and `curl` (or `wget`). Clone the repository and check out a commit whose state version matches your backup:

   ```sh
   git clone https://github.com/itsFuzzyDev/fastconnect.git
   cd fastconnect
   git checkout <commit-your-backup-came-from>
   ```

   Because state versions are not migrated automatically, do not pick a newer commit that expects a different `hub.json` version.

2. Point the `hub.example.com` DNS `A` or `AAAA` record at the new VPS public IP. Clients and environments already use `https://hub.example.com`, so once DNS and TLS point at the new machine they reconnect with their saved tokens and pins.

3. Run the installer once to create the `fastconnect` user, directories, systemd unit, and an initial state:

   ```sh
   sudo ./scripts/install.sh hub
   ```

   This first run prints a fresh admin token. You can discard that token because the restore replaces both `hub.json` and `hub.env` from your backup.

4. Copy the off-site archive from your computer into `/root/hub-backup.tar` on the new VPS. The remote `umask 077` creates it mode `0600` inside `/root`:

   ```sh
   ssh youruser@new-hub-ip 'sudo sh -c "umask 077; cat > /root/hub-backup.tar"' < fastconnect-hub-backup.tar
   ```

5. Restore state and token config on the new VPS:

   ```sh
   sudo ./scripts/restore-hub.sh --yes /root/hub-backup.tar
   ```

   Restore checks local health on `127.0.0.1:8787`, so Caddy does not need to be installed yet for this step to pass.

6. Set up Caddy and DNS TLS for `hub.example.com` using [step 2](#2-put-https-in-front-of-the-hub), then check `curl https://hub.example.com/healthz` (expect `ok`). From your computer run `fastconnect environments` and confirm your environments come back `online`. Confirm the restored admin token works by creating an invite as described in [step 2 of your computer guide](computer.md#2-log-in).

Full VPS recovery under real systemd has not been tested yet. Run through it once on a spare VPS before you depend on it for production.

Next: [Install an environment](environment.md) on the machine you want to reach.
