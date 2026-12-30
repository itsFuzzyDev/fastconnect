# fastconnect

**[Set up fastconnect](setup.md)** | [How it works](#the-three-roles) | [Use it](#use-it) | [Work on it](#work-on-fastconnect)

> [!NOTE]
> fastconnect is an early release. The Linux systemd installer has passed dry-run checks, but a real systemd install and a two-machine deployment have not run yet. No release binaries are published yet. Version 1 has no revoke command. See [Current limits](#current-limits) before you rely on it.

fastconnect connects your computer to TCP services on your own machines. You run a small hub on a machine with a public address. Each machine you want to reach runs an environment agent. Your computer runs the fastconnect client and forwards a local port to a port on that environment.

Use it to reach a dev server on a home computer, open an admin page that listens only on localhost, or SSH into a headless Linux box. The machines you reach do not need open inbound ports. The environment dials out to the hub.

## The three roles

- **Hub** relays connections between your clients and your environments. It needs a public HTTPS address so environments and clients can reach it.
- **Environment** is a named endpoint on a machine you want to reach. Its agent connects to the hub and reaches services on that machine's loopback.
- **Client** is your computer. It logs in to the hub and forwards a local port over a connection to one environment.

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

That installs the hub as a systemd service on loopback and prints an admin token once. Then point `hub.example.com` at the machine and put Caddy in front for HTTPS. The guide has the Caddyfile.

The build script makes binaries for Apple Silicon macOS and Linux on amd64 and arm64. The automated service install works on Linux with systemd. Apple Silicon macOS can run the binary directly from a terminal. Windows has no build yet, and Intel Macs have no prebuilt binary. Only the Linux service setup is automated today. For an old home computer or a router behind CGNAT, see the [hub options](setup/hub.md#more-ways-to-run-the-hub).

## Use it

After setup, your computer has a logged-in client:

```sh
fastconnect environments
```

The list shows each enrolled environment as `online` or `offline`. Forward a local port on your computer to a service port on the environment loopback:

```sh
fastconnect forward my-environment 8080:3000
```

Open `http://127.0.0.1:8080` to reach a web service on port 3000 of `my-environment`. For SSH, forward port 22 and connect with an SSH client:

```sh
fastconnect forward my-environment 2222:22
ssh -p 2222 you@127.0.0.1
```

Each local TCP connection gets its own session. The first number is the local port. The second number is the port on the environment loopback.

## Privacy and security

The hub sees environment names, device names, certificate fingerprints, IP addresses, ports, connection times, session counts, and byte counts. It stores hashes of admin tokens, environment tokens, device tokens, and invite codes. It does not get private keys or the plaintext inside each session.

The inner pinned session requires TLS 1.3 and negotiates hybrid ML-KEM key exchange. The hub's own TLS listener also offers it. With Caddy or another proxy in front, the outer hop uses whatever key exchange the proxy offers. The inner session between your computer and the environment stays hybrid even when Caddy ends the outer TLS connection. Identity signatures are not post-quantum yet. Environment and device certificates use Ed25519. A public CA certificate uses RSA or ECDSA.

The hub is trusted to route honestly and to enforce which devices may reach which environments. A malicious hub can stop service. On the first connection to an environment, it can also try to stand in the middle, because the client trusts the fingerprint the hub lists until it saves that pin. After that, a different certificate or listing is refused with a warning.

## Current limits

- One owner and one hub process. Every logged-in device can reach every enrolled environment.
- No revoke or remove command yet. Revoking means editing the hub state file while the hub is stopped. After a legitimate environment re-key, remove its old entry from `pins.json` by hand.
- Native clients only. There is no browser or phone client yet.
- Plain TCP only. No UDP, SOCKS, remote shell spawn, file transfer, or built-in coding-agent setup.
- Invites work once and expire after 10 minutes. A dropped data session does not resume. A new local connection opens a new session.
- No built-in tunnel for a hub behind CGNAT. Use a tunnel such as Cloudflare Tunnel or run the hub on a machine with a public address.

## Work on fastconnect

fastconnect is Go 1.26.2 with one dependency, `github.com/coder/websocket`. Run `./scripts/build.sh` to cross-compile binaries into `dist/`.

If you are changing the code, read [AGENTS.md](AGENTS.md) for commands and rules. [PROTOCOL.md](PROTOCOL.md) describes the wire format, state, and TLS details. [setup.md](setup.md) is the deployment guide.

## License

MIT. See [LICENSE](LICENSE).
