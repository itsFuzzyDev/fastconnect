# fastconnect

fastconnect is one Go binary that relays TCP connections from your devices to services on your own hosts. A small hub on a VPS matches devices to environments and copies ciphertext. An environment is a named fastconnect endpoint that runs on a host, such as a home server or a small VPS. Each environment and device then talk in their own pinned TLS 1.3 session, so the hub never holds the keys or sees the payloads.

For the short install guide with systemd services and HTTPS, read [setup.md](setup.md). The manual steps are below.

## How a session works

1. An environment dials out to the hub over a WebSocket control connection (`/v1/environment/control`) and registers with the token it got when its one-time invite was exchanged.
2. A logged-in device asks the hub for the environment list and opens a WebSocket to `/v1/client/data?environment=NAME&port=PORT`. The hub sends one `dial` command over the environment's control socket.
3. The environment opens a second WebSocket for that session (`/v1/environment/data?session=...`). Every accepted local TCP connection on `fastconnect forward` gets its own session. There is no stream multiplexing.
4. Over those paired WebSockets the environment runs a TLS 1.3 server and the device runs a TLS 1.3 client. The device checks the environment certificate's SHA-256 fingerprint, presents its own self-signed client certificate, and the environment requires a client certificate. The hub only forwards binary WebSocket messages, which are already ciphertext.
5. Inside TLS the environment connects only to `127.0.0.1:PORT` on itself and copies bytes to the target. The device copies bytes to the local TCP connection on `127.0.0.1:LOCAL_PORT`. FIN and TLS close_notify are passed through.

## Quickstart on a VPS

Build a Linux binary on your machine and copy it up:

```sh
./scripts/build.sh
scp dist/fastconnect-linux-amd64 vps:/usr/local/bin/fastconnect
```

Run the hub. With a certificate for `hub.example`, listening on 8787:

```sh
fastconnect hub --listen :8787 --tls-cert /etc/letsencrypt/live/hub.example/fullchain.pem --tls-key /etc/letsencrypt/live/hub.example/privkey.pem
```

Without `--admin-token` on first start the hub prints a random admin token once. Save it. Later starts reuse the stored hash and print nothing. Passing `--admin-token` on a later start replaces the stored hash and rotates the admin token. Environments and devices keep their own tokens. State lives in `~/.config/fastconnect/hub/hub.json` unless you pass `--state DIR`.

You can terminate TLS in Caddy or nginx on the same VPS instead. Point it at the loopback listener, for example `fastconnect hub --listen 127.0.0.1:8787`. A plain non-loopback listener is refused unless you pass `--insecure`, which means you are promising a TLS proxy sits in front of it. Loopback plain HTTP is for local development.

On your admin machine, with `FASTCONNECT_ADMIN_TOKEN` set to that token:

```sh
export FASTCONNECT_ADMIN_TOKEN='...'
fastconnect add-environment dev --hub https://hub.example:8787
```

The command prints an invite URL and the exact command for the host that will run the environment. The environment dials out, so that host may be behind NAT:

```sh
fastconnect environment 'https://hub.example:8787/join#...'
```

The invite is valid for 10 minutes and works once. The environment agent runs on the host, generates the environment's Ed25519 identity locally, enrolls, saves its config in `~/.config/fastconnect/environment`, and stays in the foreground, reconnecting by itself until Ctrl-C.

Back on the admin machine:

```sh
fastconnect add-client me --hub https://hub.example:8787
fastconnect login 'https://hub.example:8787/join#...'
```

On the device, forward a local port to a service listening on the environment's loopback. The service port is the second number:

```sh
fastconnect forward dev 8080:3000
# listens on http://127.0.0.1:8080 and forwards each connection to 127.0.0.1:3000 on dev
curl http://127.0.0.1:8080/
```

Open `http://127.0.0.1:LOCAL` in a browser to use a web service on the host through its environment. `fastconnect environments` lists enrolled environments with online state and the first 16 hex digits of each fingerprint. Use `--state DIR` on any command to move its state, or set `FASTCONNECT_HOME` to replace `~/.config/fastconnect`.

## What the hub can see

The hub sees environment and device names, certificate fingerprints, IP addresses, connection timings, requested ports, session counts and ciphertext byte counts. It stores SHA-256 hashes of the admin token, environment tokens, device tokens and invite codes, never the values themselves.

The hub does not get private keys or inner TLS plaintext, and its state or logs are not enough to recover payloads or the original tokens. It is trusted to route honestly and to enforce which device tokens may reach which environments. A fully malicious hub can deny service at any time. On a device's very first contact with an environment it can also attempt an active man-in-the-middle, because v1 trusts the fingerprint the hub lists until the device has pinned it. After that, a different certificate or listing is refused with a warning. The certificates are self-signed and pinned, not issued by a CA.

## Post-quantum protection

Both TLS layers require TLS 1.3 and offer hybrid ML-KEM key exchange. A hybrid group combines ML-KEM with a classical ECDH group, so the session key stays safe if either method holds. The reference build with Go 1.26.2 negotiates `X25519MLKEM768` on the inner pinned session. It also negotiates `X25519MLKEM768` on the outer WSS link when `fastconnect hub` terminates TLS itself. Go's default record cipher on this hardware is AES-128-GCM. Go does not let the application choose a different TLS 1.3 record cipher.

This protects session confidentiality against a future quantum computer. It does not yet give post-quantum identity signatures. The environment and device certificates use Ed25519, and a public CA certificate on the outer hop uses RSA or ECDSA. The pinned fingerprints are SHA-256, and bearer tokens are 256 random bits. Go 1.26 has no ML-DSA in `crypto/tls`. If a TLS proxy such as Caddy or nginx terminates the outer hop, the key exchange on that hop depends on the proxy; the inner session between reference endpoints stays hybrid. Keep `GODEBUG=tlsmlkem=0` and `tlssecpmlkem=0` off the hub, environment, and device hosts. They remove the hybrid groups.

## Limits in v1

- One hub process and one owner. Every approved device can reach every enrolled environment. No roles, account recovery or recovery codes.
- No revoke or remove commands. To revoke, delete the environment or client record from `hub.json` while the hub is stopped, or delete hub state for a full reset. No key rotation command; remove an entry from `pins.json` by hand after a legitimate environment re-key.
- Secrets are plain files with mode 0600 on the environment and device. Anyone who can read them is enrolled.
- The outer hop needs TLS in real use. `--insecure` and loopback plain HTTP are for development or a TLS terminator on the same host.
- Native clients only. Browser WebSockets cannot send the `Authorization` header; a browser ticket endpoint could be added later.
- Plain TCP forwarding only. No UDP, SOCKS, exec, TTY, file transfer, setup presets, coding-agent presets, browser support, UI or database. Provider keys never pass through the hub because nothing above raw TCP is built in.
- Invites expire after 10 minutes and work once. Limits are 32 concurrent sessions per environment and per device, 1 MiB per data WebSocket message and 10 seconds for the environment to answer a dial.
- The hub and environment ping each other on the control socket. The environment and device ping each other on each data session. A ping goes out every 15 seconds and a missing pong for 10 seconds closes that socket. This detects a silent network drop and keeps idle sessions alive through proxies. It does not make a dropped data session resume; a new local connection opens a new session.
- Distribution is the Go binary built from source or a GitHub release. The project is not published to npm or PyPI.

## What was tested

`go test ./...` covers invite encoding and name rules, one-time and expiring invites, hashed hub state, bearer separation, pinned TLS handshakes including mismatch rejection, shared pin files across forward processes, the relay message limit in both directions, the heartbeat against silent and responsive peers, and hybrid ML-KEM negotiation on the inner and outer TLS links. `scripts/e2e.sh` builds the real binary and runs it on one Mac over loopback: enroll environment and client, `environments` online state, forwarded HTTP body match, two concurrent 8 MiB transfers, pin on first use, wrong tokens, fresh unlogged client, bogus and replayed invites, hub restart with reconnect, environment restart from saved config, a closed target port, a tampered pin warning and a grep showing payload markers and plaintext secrets never reach hub state or logs. The darwin and Linux builds cross-compile from the same source. `scripts/install.sh --dry-run` was checked on macOS. A real install through systemd has not yet run. The project has not yet run on a real Linux VPS or across two machines.

## License

MIT. See `LICENSE`.
