# fastconnect protocol v1

This is enough to write an environment agent or client in another language. An environment is the named endpoint that the agent registers on a host. The reference implementation is Go. Paths are relative to the hub origin. HTTP responses are JSON unless noted. Errors use this shape: `{"error":"message"}`.

## Values and authentication

- Invite codes, admin tokens, environment tokens and device tokens are 32 random bytes encoded as unpadded base64url, 43 characters.
- Fingerprints are lowercase hex SHA-256 of the certificate DER bytes, 64 characters.
- Bearer credentials travel in `Authorization: Bearer TOKEN`. Browser WebSocket clients cannot set this header, so browser support is not part of v1.
- Names are 1 to 32 characters of `a-z`, `0-9` and `-`, starting with a letter or digit.
- The hub stores only SHA-256 hex of admin tokens, environment tokens, device tokens and invite codes. Plaintext tokens are returned once.

## HTTP endpoints

| Method and path | Credential | Purpose |
| --- | --- | --- |
| `GET /healthz` | none | Returns `ok`. |
| `GET /join` | none | Plain HTML hint for someone who opened an invite URL. The fragment never reaches the hub. |
| `POST /v1/environments` | admin bearer | Body `{"name":"dev"}`. Creates a one-time environment invite. |
| `POST /v1/clients` | admin bearer | Body `{"name":"me"}`. Creates a one-time device invite. |
| `DELETE /v1/environments/NAME` | admin bearer | Removes an enrolled environment and its unused invites. Returns `{"removed":"NAME"}`. |
| `DELETE /v1/clients/NAME` | admin bearer | Removes an enrolled device and its unused invites. Returns `{"removed":"NAME"}`. |
| `POST /v1/enroll` | invite code in body | Exchanges an environment or client invite for a bearer token. |
| `GET /v1/environments` | device bearer | Environment list for a logged-in device. |
| `GET /v1/environment/control` | environment bearer | WebSocket control connection, holds presence. |
| `GET /v1/environment/data?session=ID` | environment bearer | WebSocket data connection opened by the environment after a dial command. |
| `GET /v1/client/data?environment=NAME&port=PORT` | device bearer | WebSocket data connection opened by the device. |

Hub URLs use `https://` for any remote host. A plain `http://` hub URL is accepted only when its host is `localhost` (case-insensitive), an IPv4 loopback address in `127.0.0.0/8`, or the IPv6 loopback address `::1`. This applies when an invite link, admin `--hub` argument, or WebSocket target is parsed. It also applies each time a saved device or environment `config.json` loads. The check uses the literal URL host and a loopback IP parse. It does not do a DNS lookup, so other host names are refused even if they resolve to loopback. Plain HTTP on a loopback listener remains valid for local development and behind the TLS proxy.

Invite creation returns `201` with `{"name":"dev","code":"<43 chars>","expires_at":"<RFC3339 time>"}`. The code expires after 10 minutes and is single use. Creating an invite for an already enrolled environment or client returns `409`. A bad name returns `400`.

`GET /v1/environments` returns `200` with an array of `{"name":"dev","online":true,"fingerprint":"<64 hex>"}`, sorted by name. It contains no tokens. A wrong, missing or admin token returns `401`.

Removal endpoints take an admin bearer token only. A device or environment token gets `401`. A bad name gets `400`, and a name that is not enrolled gets `404`. On success the hub deletes the record from state and deletes every invite whose kind and name match, including expired and unused invites. The old token no longer authenticates. Removing an environment closes its live control connection and every pending or paired data session for that environment. Removing a device closes every pending or paired data session for that device. Removal returns only after state is saved and the affected sockets are closed. The name is then free: a new invite can enroll it again with a new token and fingerprint. This is also the recovery path when enrollment succeeded but its response was lost.

## Enrollment

`POST /v1/enroll` takes no bearer token. The one-time code is the credential.

```json
{"kind":"environment","name":"dev","code":"<43 chars>","fingerprint":"<64 hex>"}
```

- `kind` is `environment` or `client` and must match the invite, and `name` must match the invite.
- An environment must send a valid fingerprint of its certificate. A client may send one; the reference client does, and the hub stores it.
- On success the invite is used up and the response is `200` with `{"token":"<43 chars>"}`. For an environment the response also has `"environment":{"name":"dev","fingerprint":"<64 hex>"}`. For a client there is no `environment` field.
- An unknown, expired, already used, wrong-kind or wrong-name invite returns `401` with the same message. A mismatched kind or name does not use up the invite, and neither does a malformed fingerprint.
- A duplicate environment or client name, or an invite for one, returns `409`. A bad fingerprint returns `400`.

The environment or client generates its Ed25519 key and self-signed certificate locally before enrolling and sends only the fingerprint. The fingerprint returned for an environment is what devices pin. A removed name is not a duplicate when a new invite enrolls it again. Unused old invites for that name were deleted, so a fresh invite is required.

## WebSockets

All three are RFC 6455 text/binary WebSocket upgrades on the same HTTP listener. Authentication happens on the upgrade request. A native client sends the `Authorization` header on the upgrade. Compression is not used.

### Control, environment role

The environment connects to `/v1/environment/control` with its environment bearer token and keeps the socket open. Only one control connection per environment is active at a time. A new one replaces the old one. The hub closes the old connection and fails its pending sessions. Presence in `GET /v1/environments` means a current control connection exists. Removing the environment closes this socket immediately and its old token gets `401` on later upgrades.

The hub sends only text JSON messages with this shape:

```json
{"type":"dial","session":"<random id>","port":3000}
```

`port` is 1 to 65535. `session` is 16 to 64 characters from `A-Z a-z 0-9 - _`; the Go hub sends 32 random bytes as base64url. An environment should ignore unknown `type` values. The environment sends no application messages on this socket. It may send WebSocket ping and pong frames. Both sides send a ping every 15 seconds and close the socket if no pong arrives within 10 seconds. A closed control socket does not close data sessions that are already paired.

### Data pairing

1. The device opens `/v1/client/data?environment=NAME&port=PORT` with its device bearer token and the WebSocket upgrade headers.
2. The hub checks the token, name, port range, that the environment exists and is online, and the concurrency limits. Failures before pairing use plain HTTP status codes: `401` bad or missing token, `400` bad name or port, `426` not a WebSocket upgrade, `404` unknown environment, `503` environment offline, `429` too many sessions. If the environment does not answer in time the hub returns `504`.
3. The hub creates a random session id, registers it against the environment's current control connection and sends the `dial` text message.
4. The environment opens `/v1/environment/data?session=ID` with the same environment bearer token and WebSocket upgrade headers. The session must be pending on the environment's current control connection. An unknown or expired session returns `410`.
5. When the environment data socket arrives, the hub accepts the device's waiting upgrade with `101`. Both sockets are now paired.
6. Each side sends binary messages only. The hub reads a whole binary message, up to 1 MiB, before it writes any of it to the other socket as one binary message, in both directions at the same time. It does not inspect or transform the bytes. A larger message is rejected with close status 1009 and the peer receives no part of it. A text message from a data socket is a protocol error, closed with status 1003.

A WebSocket close from one side is passed on as a normal close to the other side. An error or abrupt disconnect closes both sockets. Each session ends both sockets and releases its concurrency slot and pending entry on every path. Removing the environment or device closes its pending and paired data sockets immediately with an abrupt close, so the relay cannot pass a clean end-of-stream to a local app.

### Inner TLS

Once paired, each binary message payload is the bytes of a TLS connection. Go uses `websocket.NetConn(ctx, conn, MessageBinary)`. Another language can treat the ordered concatenation of incoming binary messages as the read stream and may emit records as binary messages up to the hub limit.

- The environment is the TLS server. It presents its self-signed Ed25519 certificate and requires a client certificate from the device (`RequireAnyClientCert`). The certificate proves that the device holds its key during the handshake. It does not grant access to a target.
- The device is the TLS client. It presents its own self-signed certificate and verifies the environment certificate only by exact SHA-256 pin. Normal CA validation is not used.
- Both sides require TLS 1.3.
- Both sides offer the hybrid ML-KEM key exchanges `X25519MLKEM768`, `SecP256r1MLKEM768`, and `SecP384r1MLKEM1024`, with classical groups as fallback. The Go 1.26.2 reference build negotiates `X25519MLKEM768`. Certificates and handshake signatures still use Ed25519, so key exchange is post-quantum and authentication is not.
- No application bytes are sent before the inner handshake completes.

### Session status

After the inner TLS handshake and before any target bytes, the environment sends exactly one status byte on the inner TLS stream:

- `0` means the device fingerprint is allowed and the requested port is allowed. The environment then dials the target and relays data.
- `1` means the device certificate fingerprint is not in the environment local allowlist. An unreadable or malformed allowlist refuses the same way.
- `2` means the device fingerprint is allowed but the requested port is not in the local `--allow-ports` list.

Any other status value is a protocol error. The device reads exactly one byte before it relays any bytes in either direction. It logs a clear access denied error for `1` or `2`, closes the data WebSocket, and resets the local TCP connection. No pin is saved for a refused session.

The environment logs the refused client fingerprint for every `1` or `2` reply and never dials the target for a refused session. For status `1` on an unlisted fingerprint, the log also includes a six-digit pairing code. On status `1`, the device log keeps `access denied for this device`, prints the code derived from the pinned environment fingerprint and its own fingerprint (which equals the environment's code when the environment recorded the refusal), the command `fastconnect environment allow --code CODE` to run on the environment, and the full device fingerprint for manual fallback. Because status byte `1` is the same whether or not pending storage succeeded, the device states that the code works only if the environment recorded this refusal in the last 10 minutes. Neither side sends new protocol bytes for the code.

The environment reads `allowed-clients.json` again for each new session, so local additions and removals apply without a restart. Only the local CLI changes this file. The environment never adds a fingerprint automatically and never accepts an allowlist entry from the hub or from a dial command. Without `--allow-ports`, every loopback port is available to an allowed device. With it, only the listed ports are available and the check happens before the target dial.

### Pairing codes and local approval

A pairing code lets an operator approve a recently refused device on the environment machine without copying a 64-character fingerprint. It does not change the wire protocol or grant access by itself.

Both sides derive the code after the inner TLS handshake from the environment certificate fingerprint (`E`, 32 raw bytes decoded from hex) and the device certificate fingerprint (`D`, 32 raw bytes decoded from hex). Fixed order is `E` then `D`:

1. Compute `SHA-256(ASCII("fastconnect-pairing-code-v1") || 0x00 || E || D)`.
2. Take the first 8 digest bytes as an unsigned big-endian integer `n`.
3. Format `n mod 1000000` as six decimal digits with leading zeros.

Both fingerprints must be valid 64-character lowercase hex strings. The device uses the environment fingerprint it verified during certificate pinning and its own certificate fingerprint. The environment uses its own certificate fingerprint and the client certificate fingerprint from mTLS.

Pending refusal state on the environment:

- When the environment refuses an unlisted fingerprint with status `1`, it records `fingerprint` and `refused_at` (UTC time) in `pending-clients.json` in its state dir. It stores no keys or tokens.
- Writes hold an exclusive `flock` on `pending-clients.json.lock` and replace `pending-clients.json` atomically with mode `0600`.
- Reconnecting the same device refreshes its timestamp without duplicates. Expired entries are pruned on write. At most the 64 most recent unexpired entries are kept.
- Entries expire after 10 minutes. Entries with a timestamp in the future relative to the approving host clock are not treated as unexpired.
- A malformed `pending-clients.json`, invalid or duplicate fingerprint, zero timestamp, or more than 64 stored entries fails closed for `--code` approval. The agent never auto-allows from this file and does not overwrite a corrupt file during refusal recording.

`fastconnect environment allow --code CODE [--state DIR]`:

- `CODE` must be exactly six ASCII digits `0-9`. Combining `--code` with a positional `FINGERPRINT`, or passing `--code` to `remove`, `clients`, or the agent start command, is an error.
- Approval loads this environment's `identity.pem` fingerprint, filters unexpired pending records, and computes codes from the stored device fingerprints. It reads only local state and never asks the hub.
- Zero matches returns an error and leaves `allowed-clients.json` unchanged. More than one distinct matching fingerprint returns an ambiguous-code error naming the candidate fingerprints and leaves `allowed-clients.json` unchanged. An approval never adds more than one fingerprint.
- Exactly one match adds that full fingerprint through the same atomic, locked `allowed-clients.json` update as fingerprint approval and removes the matched pending record. Repeating an approval after its pending record is removed fails with no matching pending device; approving an already allowed pending fingerprint prints `already allowed`.
- `fastconnect environment allow FINGERPRINT`, `environment remove FINGERPRINT`, and `environment clients` work as before, except all three local access commands refuse to run when the effective UID is `0`. After `allow FINGERPRINT` succeeds, it also removes any pending record for that exact fingerprint under the pending lock (sequentially after releasing the allowlist lock, rewriting the pending file only if a record was removed). An `environment remove FINGERPRINT` later cannot be undone by an older pending code. They print a message telling the operator to run them as the normal user that runs the environment service, without `sudo`. They never `chown` or repair file ownership. The environment service itself is unchanged and may run under whatever user its operator configured (the systemd installer uses a normal user).

A six-digit code has about 20 bits of search space, but guessing one is not enough to grant access. A code only selects a device fingerprint that already completed mutual TLS with this environment, presented a certificate on the environment's local pending list within 10 minutes, and matched uniquely. An attacker would still need local shell access as the environment service user to run `environment allow`, which already allows editing `allowed-clients.json` directly.

Pin rule for devices:

- Fetch the environment's fingerprint from `GET /v1/environments`.
- If `pins.json` already has a fingerprint for the environment and it differs from the hub listing, refuse the session before dialing and print a pin mismatch warning. Do not change the stored pin.
- If the environment is not pinned yet, use the listed fingerprint as the expected value for this handshake. On the first allowed handshake, save it under the environment name in `pins.json` with mode 0600.
- If the certificate presented in the handshake has any other fingerprint, the handshake must fail, the session is refused with a clear warning, and nothing is saved. Never silently re-pin.
- Only the explicit local `fastconnect forget-pin ENVIRONMENT` command deletes one saved pin. A mismatch, a refused session, or a message from the hub never removes or replaces a pin. After a legitimate re-key, the operator runs `forget-pin` on each device that trusted the old certificate. The next allowed session pins the new certificate as a first-use pin.

After the handshake and a status byte of `0`, the environment dials only loopback on its own machine. It tries TCP `127.0.0.1:PORT` first. If that dial fails, it tries TCP `[::1]:PORT`. It never dials another address. Both addresses are fixed literals, and no value from the hub chooses a host. If both dials fail, it aborts the data WebSocket for that session only, without a clean TLS shutdown. The control connection and other sessions continue. The environment copies bytes between the TLS session and the target socket. The device copies bytes between the TLS session and the accepted local TCP connection. A clean EOF in one direction is sent as a write-side close to the other side (`CloseWrite` on TCP, close_notify on TLS), and the other direction continues until it also finishes. An error aborts both sides and resets any TCP connection instead of sending a clean EOF. A reset local connection tells the local application that the session failed.

The device accepts local TCP connections on `127.0.0.1` only. One `forward` process can listen on several local ports for the same environment. It binds every listener before it prints anything. If a bind fails, it closes the listeners it already opened and prints no listen lines. When all binds succeed, it prints one `listen: 127.0.0.1:PORT` line per listener in argument order. Each line is a host and port for any TCP service, not a URL, so it carries no `http://` scheme.

## Limits and timeouts

| Item | Value |
| --- | --- |
| Invite lifetime | 10 minutes, one use |
| Pairing code lifetime | 10 minutes from the device refusal; at most 64 pending devices stored |
| Control connections per environment | 1 current, a new one replaces the old |
| Concurrent sessions per environment, per device | 32 each |
| Wait for the environment data socket after dial | 10 seconds |
| Control heartbeat | Ping every 15 seconds; no pong for 10 seconds closes the socket; both hub and environment send pings |
| Data heartbeat | The environment and the device each send a ping every 15 seconds while their local relay write is not in progress. The hub sends no pings on data sockets and never answers pings with pongs on data sockets. A missing pong never closes a data socket. A ping timeout, including the library's 5 second control write lock timeout, never closes a data socket. Other ping errors close the data socket. See [Data socket liveness](#data-socket-liveness). |
| Data WebSocket message at the hub | 1 MiB |
| Control WebSocket message at the hub | 4096 bytes |
| HTTP JSON request body | 4096 bytes |
| Ports | 1 to 65535; local forward port 0 picks a free port |
| Hub HTTP server | 5 second header timeout, 15 second read timeout, 60 second idle timeout, 64 KiB max headers |

### Data socket liveness

A data socket does not use pongs as proof of liveness. A paused local reader stops the relay from reading its WebSocket. A write lock held by a stalled relay write can also delay a ping past the library's 5 second control write timeout. Either case can leave a healthy session without pongs.

The hub never sends pings or pongs on data sockets. On the hub, `OnPingReceived` returns `false` for data sockets, so the hub `Read` loop never writes a pong frame. A pong write would share the socket write lock with relay writes, and a relay write blocked for more than 5 seconds would fail that pong write and fail `Read`. Suppressing pongs on the hub read path removes that dependency: a peer ping cannot fail the hub read no matter when it arrives or how long a relay write stays blocked. Sending no hub data pings also means the hub never triggers an automatic pong write on a peer whose relay write is blocked. Only control sockets use a pong timeout to decide liveness. Peers keep automatic pong replies on data sockets, which hub traffic never triggers because the hub sends no data pings.

The environment and the device send their own pings on data sockets with `KeepAliveData`, so idle paths from peer to hub carry traffic. `KeepAliveData` skips a ping while its `stalled` callback reports a blocked local relay write. The environment and the device pass their local relay backpressure state. The hub does not run `KeepAliveData` on data sockets. Keeping idle ping traffic peer to hub avoids sending pings into a peer whose relay write lock is held.

`KeepAliveData` treats any `context.DeadlineExceeded` error returned by `Ping` as a timeout and continues the loop. This covers both a pong that does not arrive within `wait` (10 seconds in production) and the library's inner 5 second timeout on acquiring the socket write lock to write the ping. The inner timeout can fire first in production because `wait` is 10 seconds while the library write lock timeout is 5 seconds. A non-timeout ping error closes the data socket. Examples are a closed socket and a TCP connection reset. Dead data peers are removed by TCP keepalive and the kernel retransmission timers below.

All hub connections and all device and environment hub connections use TCP keepalive. The settings are idle 30 seconds, interval 10 seconds, and count 3. Each platform also bounds unacknowledged TCP retransmissions where the kernel supports it:

| Platform | Dead data peer cleanup |
| --- | --- |
| Linux | `TCP_USER_TIMEOUT` is 60000 milliseconds. A peer that stops acknowledging data or keepalive probes is dropped after about 60 seconds. The keepalive settings would also drop an idle dead peer after about 30 + 3 * 10 = 60 seconds. |
| macOS | `TCP_RXT_CONNDROPTIME` is 60 seconds. The kernel drops a connection that stays in a retransmission episode for about 60 seconds. Keepalive drops an idle dead peer after about 30 + 3 * 10 = 60 seconds of unanswered probes. |
| Other systems | Only the keepalive settings are set. Their kernel retransmission timeout still applies. |

These timers apply to each TCP connection that fastconnect owns. A reverse proxy between the device and the hub terminates its own TCP connections. Its timeouts apply to those hops.

## Local state files

All are written atomically with mode 0600 in directories created mode 0700.

- Hub `hub.json`: `version`, `admin_token_sha256`, `environments` and `clients` keyed by name with `name`, `token_sha256`, `fingerprint`, `created_at`, and `invites` keyed by `code_sha256` with `kind`, `name`, `code_sha256`, `expires_at`.
- Environment `config.json`: `{"hub":"https://...","name":"dev","token":"..."}` plus `identity.pem` holding its private key and certificate, plus optional `allowed-clients.json`: `{"clients":["<64 hex fingerprint>","..."]}` sorted by fingerprint. A missing file means no client is allowed. Optional `pending-clients.json`: `{"pending":[{"fingerprint":"<64 hex>","refused_at":"<RFC3339 time>"}]}` holds unexpired refused unlisted devices for code approval (mode 0600, `pending-clients.json.lock` lock). Neither file is ever sent to the hub.
- Client `config.json`: same shape for the device, plus `identity.pem`, plus `pins.json`: `{"environments":{"dev":"<64 hex fingerprint>"}}`. Only `fastconnect forget-pin dev` removes that entry. Deleting it is never automatic.
