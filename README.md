# fastconnect

**[Set up fastconnect](setup.md)** | [How it works](#the-three-roles) | [Use it](#use-it) | [Work on it](#work-on-fastconnect)

> [!NOTE]
> fastconnect is an early release. The Linux systemd installer has passed dry-run checks, and the hub backup and restore scripts have passed temp-directory tests. A real systemd install, a live hub update or restore under systemd, and a two-machine deployment have not run yet. Preview binaries and checksums are on the [releases page](https://github.com/itsFuzzyDev/fastconnect/releases). See [Current limits](#current-limits) before you rely on it.

fastconnect connects your computer to TCP services on your own machines. You run a small hub on a machine with a public address. Each machine you want to reach runs an environment agent. Your computer runs the fastconnect client and forwards local ports to ports on that environment.

Use it to reach a dev server on a home computer, open an admin page that listens only on localhost, or SSH into a headless Linux box. The machines you reach do not need open inbound ports. The environment dials out to the hub.

## The three roles

- **Hub** relays connections between your clients and your environments. It needs a public HTTPS address so environments and clients can reach it.
- **Environment** is a named endpoint on a machine you want to reach. Its agent connects to the hub and reaches services on that machine's loopback.
- **Client** is your computer. It logs in to the hub and forwards local ports to one environment.

The hub relays each session's ciphertext and never gets its keys. Your computer and the environment set up their own TLS 1.3 session inside that connection. Your computer remembers the first certificate it sees for each environment and refuses a different one later.

```mermaid
flowchart LR
    C["Your computer"] -->|"HTTPS and WSS"| H["Hub"]
    E["Environment agent"] -->|"dials out over WSS"| H
    C -.->|"pinned TLS 1.3 session, relayed by the hub"| E
```

## Install

[setup.md](setup.md) gives each role its own short page, with optional paths folded away. There is also a prompt you can hand to a coding agent.

| Step | Guide |
| --- | --- |
| 1. Install the hub | [Hub](setup/hub.md) |
| 2. Add a machine you want to reach | [Environment](setup/environment.md) |
| 3. Connect from your computer | [Connect your computer](setup/computer.md) |
| Let an agent do the setup | [Agent prompt](setup/agent.md) |

The short path on a Linux hub and a Linux environment:

```sh
git clone https://github.com/itsFuzzyDev/fastconnect.git
cd fastconnect
sudo ./scripts/install.sh hub
```

That installs the hub as a systemd service on loopback and prints an admin token once. It builds from the current checkout and ignores `dist/`. Then point `hub.example.com` at the machine and put Caddy in front for HTTPS. The guide has the Caddyfile, plus [update, backup, rollback, and new-VPS recovery steps](setup/hub.md#update-the-hub).

You can also use a preview binary from the [releases page](https://github.com/itsFuzzyDev/fastconnect/releases) without building from source. Download the binary for your machine and `SHA256SUMS` into one folder. Run `shasum -a 256 -c SHA256SUMS` on macOS or `sha256sum -c SHA256SUMS` on Linux. Every line must say `OK`. Make the binary executable with `chmod +x fastconnect-darwin-arm64` or `chmod +x fastconnect-linux-amd64`. To install a downloaded Linux binary as the hub service, run this from the checkout, with the absolute path to the binary:

```sh
sudo FASTCONNECT_BIN="$PWD/fastconnect-linux-amd64" ./scripts/install.sh hub
```

The installer still needs the checkout for its service scripts, but it uses the binary you name and does not build. You can also run the macOS binary directly from a terminal. The build script remains the path for contributors and for machines without a matching binary.

The build script makes binaries for Apple Silicon macOS and Linux on amd64 and arm64. The automated service install works on Linux with systemd. Apple Silicon macOS can run the binary directly from a terminal. Windows has no build yet, and Intel Macs have no prebuilt binary. Only the Linux service setup is automated today. For an old home computer or a router behind CGNAT, see the [hub options](setup/hub.md#more-ways-to-run-the-hub).

## Use it

After setup, your computer has a logged-in client:

```sh
fastconnect environments
```

The list shows each enrolled environment as `online` or `offline`.

Every command has its own help page. For example, `fastconnect forward --help` explains the port pairs, and `fastconnect environment allow --help` explains local access changes. `fastconnect help COMMAND` prints the same page.

An environment refuses every device until you allow it locally. Try to forward first. `forward` refuses the connection and prints `access denied for this device` with a six-digit pairing code and the exact command to run:

```sh
# On your computer, when forward prints a refusal:
# access denied for this device. Pairing code 482913 (works only if the environment recorded this refusal in the last 10 minutes).

# On the environment machine, as the normal user that runs the agent (never with sudo):
fastconnect environment allow --code 482913
fastconnect environment clients
```

Pairing codes last 10 minutes and only match a device that this environment recently refused over mutual TLS. If no pending device matches, or two pending devices share the code, nothing is added. Each code approval adds only one full fingerprint and removes its pending record.

You can also approve by full fingerprint instead of copying the code. `login` and `fastconnect fingerprint` print it on the device:

```sh
# On the environment machine, as the normal user that runs the agent (without sudo):
fastconnect environment allow <fingerprint>
```

`environment allow`, `environment remove` and `environment clients` refuse to run as root or with `sudo`, because root would use `/root` paths or leave root-owned files in your state directory. Run them as the user that runs the environment service.

The running agent reads the local allowlist for each new session, so it needs no restart. Only a device with an allowed fingerprint can reach an environment loopback service. The hub cannot add entries to that list. `fastconnect environment remove <fingerprint>` removes access for new sessions. The agent logs refused fingerprints and their pairing codes.

Forward a local port on your computer to a service port on the environment loopback:

```sh
fastconnect forward my-environment 8080:3000
```

When it is ready, `forward` prints `listen: 127.0.0.1:8080`. That line gives an address for any TCP service, not a URL. Open `http://127.0.0.1:8080` to reach a web service on port 3000 of `my-environment`.

To reach several services on the same environment, give several `LOCAL_PORT:REMOTE_PORT` pairs to one `forward` command. This example forwards SSH on port 22 and a web service on port 3000 in one process:

```sh
fastconnect forward my-environment 2222:22 8080:3000
ssh -p 2222 you@127.0.0.1
```

`forward` binds every local listener on `127.0.0.1` before it prints anything. If any pair is invalid, it opens no listener. If any local port is busy, it closes the listeners it already opened. Either way it exits with an error and prints no `listen:` line. When all binds succeed, it prints one `listen: 127.0.0.1:PORT` line per pair, in argument order. Use local port `0` to pick a free port, for example `0:3000`. Other local ports must not repeat. Stopping `forward` with Ctrl-C closes all its listeners. All pairs in one command must target the same environment.

Each local TCP connection gets its own session. The first number in a pair is the local port. The second number is the port on the environment loopback.

By default, an allowed device can reach any port on the environment loopback. To limit access to selected ports, start the agent with `--allow-ports 22,3000`, or pass the same flag to `scripts/install.sh environment`. A request for another port is refused before the agent dials the target. A refused or aborted session resets the local connection so the local app does not mistake it for a completed transfer.

Targets are always on the environment loopback. The agent tries `127.0.0.1` first. If that connection fails, it tries `::1`. It never dials another address. A service bound only to IPv6 loopback works without a proxy on IPv4.

### Remove access

With the admin token on the hub machine, remove a device or an environment:

```sh
fastconnect remove-client my-laptop --hub https://hub.example.com
fastconnect remove-environment my-environment --hub https://hub.example.com
```

Both commands read the admin token from `FASTCONNECT_ADMIN_TOKEN` or accept `--admin TOKEN`. Removal invalidates that credential at once. It deletes unused invites for the name, closes live data sessions for that environment or device, and frees the name for a fresh invite. Removing an environment also closes its live control socket. A removed device gets an unauthorized error on its next request. A pending dial for a removed environment or device fails.

This also recovers a lost enrollment response. If the environment or device enrolled but the response never reached it, remove the name, create a new invite, and enroll again. Removal changes the hub record only. It does not delete files or stop services on the environment or device machine. To cut off one device's access to one environment without removing it from the hub, use `fastconnect environment remove <fingerprint>` on that environment.

After a legitimate environment re-key, forget the old pin on each device that trusted the old certificate:

```sh
fastconnect forget-pin my-environment
```

This command only changes local pin state on that device. A certificate or listing mismatch still refuses the session and never forgets a pin automatically. The next allowed session pins the new certificate as a first-use pin.

## Privacy and security

The hub sees environment names, device names, certificate fingerprints, IP addresses, ports, connection times, session counts, and byte counts. It stores hashes of admin tokens, environment tokens, device tokens, and invite codes. It does not get private keys or the plaintext inside each session.

The inner pinned session requires TLS 1.3 and negotiates hybrid ML-KEM key exchange. The hub's own TLS listener also offers it. With Caddy or another proxy in front, the outer hop uses whatever key exchange the proxy offers. The inner session between your computer and the environment stays hybrid even when Caddy ends the outer TLS connection. Identity signatures are not post-quantum yet. Environment and device certificates use Ed25519. A public CA certificate uses RSA or ECDSA.

The hub is trusted to route honestly. It can stop service and can see connection metadata. It does not decide which devices may reach an environment loopback. Each environment keeps a local allowlist in `allowed-clients.json` and refuses every device until you allow it locally. The environment checks the fingerprint after the inner TLS handshake and before it dials the target. A compromised hub cannot add an entry or use its own identity to reach a target while the device is unlisted. The environment logs the refused fingerprint and a pairing code, and the device shows an access denied error with the same code.

The pairing code is derived locally from the environment certificate fingerprint and the device certificate fingerprint with SHA-256. Nothing extra is sent on the wire. A code never writes to `allowed-clients.json` on its own. Only a local command run by the normal service user can turn an unexpired, unambiguous pending code into one allowlist entry.

Use `https://` for every remote hub. fastconnect refuses plain `http://` hub URLs unless the host is `localhost`, an address in `127.0.0.0/8`, or `::1`. It checks invite URLs and admin hub arguments when it parses them, and checks the saved hub URL each time a device or environment config loads. A plaintext hub would expose tokens on the network.

On the first connection to an environment, a malicious hub can still try to stand in the middle, because the client trusts the fingerprint the hub lists until it saves that pin. After that, a different certificate or listing is refused with a warning. The device pin only guards the device against a fake environment. The local allowlist guards the environment against a fake device or a compromised hub.

## Current limits

- One owner and one hub process. Each environment refuses devices unless its local allowlist contains their fingerprint. An allowed device can use all loopback ports unless the environment sets `--allow-ports`.
- Pin changes are manual. After a legitimate environment re-key, run `fastconnect forget-pin my-environment` on each device that trusted the old certificate. A pin mismatch never changes the pin.
- Native clients only. There is no browser or phone client yet.
- Plain TCP only. No UDP, SOCKS, remote shell spawn, file transfer, or built-in coding-agent setup.
- Invites work once and expire after 10 minutes. A dropped data session does not resume. A new local connection opens a new session.
- No built-in tunnel for a hub behind CGNAT. Use a tunnel such as Cloudflare Tunnel or run the hub on a machine with a public address.

## Work on fastconnect

fastconnect is Go 1.26.2 with one dependency, `github.com/coder/websocket`. Run `./scripts/build.sh` to cross-compile binaries into `dist/`.

GitHub Actions runs the format check, `go vet`, the race tests, `./scripts/e2e.sh`, and `./scripts/build.sh` on Linux and macOS for each push to `main` and each pull request. A newer push to a pull request cancels its older run. Pull requests only need these test jobs.

A nightly schedule at 01:00 UTC or a manual workflow run also starts a soak job on both systems after the tests pass. The soak job repeats the race suite 20 times and the end-to-end checks 10 times to find timing failures and flaky tests. It does not run for pull requests or ordinary pushes to `main`.

If you are changing the code, read [AGENTS.md](AGENTS.md) for commands and rules. [PROTOCOL.md](PROTOCOL.md) describes the wire format, state, and TLS details. [setup.md](setup.md) is the deployment guide.

## License

MIT. See [LICENSE](LICENSE).
