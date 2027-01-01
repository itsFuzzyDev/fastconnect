# Agent guide

Instructions for coding agents that change this repository. If you are only deploying fastconnect, read [setup.md](setup.md) instead.

## What this repository is

fastconnect is an open-source connection hub built from one Go binary. The same binary runs as three roles:

- `hub`: a small relay on a public address. It pairs clients and environments and copies ciphertext. It also serves the auth API and gives out one-time invites.
- `environment`: an agent on a machine you want to reach. It dials out to the hub and connects only to loopback services on that machine, trying `127.0.0.1:PORT` first and then `[::1]:PORT`.
- client commands on your computer: `login`, `environments`, and `forward` reach an environment through the hub.

Use `environment` for the named endpoint and `host` for the machine. Never bring back `box` or `boxes` as public names. `fastuse` is the old name; the project is `fastconnect`.

The project is deliberately small. Use the standard library and the existing WebSocket dependency first. Add a dependency or abstraction only when the task needs it. Prefer deleting code to adding it. Keep changes in small, tested slices.

## Where things live

- `cmd/fastconnect/`: CLI entry, hub command, environment agent, client commands, invites, state paths.
- `internal/hub/`: HTTP and WebSocket handlers, pairing, auth, invite state, hub storage.
- `internal/identity/`: Ed25519 identities, certificate fingerprints, pinned TLS, post-quantum TLS preferences.
- `internal/invite/`: invite names, URL fragments, hub origin checks.
- `internal/tunnel/`: WebSocket dialing, relay copies, heartbeat.
- `internal/fsutil/`: atomic file reads and writes.
- `scripts/build.sh`: cross-compiles into gitignored `dist/`.
- `scripts/e2e.sh`: builds the real binary and exercises the full flow on loopback.
- `scripts/install.sh`: installs the Linux systemd services. `--dry-run` prints the plan and unit files.
- `scripts/backup-hub.sh` and `scripts/restore-hub.sh`: back up and restore `hub.json` and `hub.env` on Linux as root. Tests use `FASTCONNECT_ROOT` and restore's `--no-restart` to run in temp dirs. `FASTCONNECT_ROOT` values that resolve to `/` must stay refused after canonicalization.
- `scripts/test-hub-recovery.sh`: runs those scripts and installer dry-runs against temp dirs without root.
- `README.md`: overview and usage for people.
- `setup.md`: short setup start page with links to each role.
- `setup/hub.md`, `setup/environment.md`, `setup/computer.md`: deployment pages for people. Optional platforms and home-hub paths stay inside `<details>` blocks.
- `setup/agent.md`: copy-paste prompt that sends a setup agent through the guide.
- `PROTOCOL.md`: wire format, roles, TLS, state, and limits.

## Commands to run

From the repository root:

```sh
gofmt -l .
go vet ./...
CGO_ENABLED=0 go test -count=1 ./...
./scripts/e2e.sh
./scripts/build.sh
```

For a race check, run `go test -race -count=1 ./...`. Set `FASTCONNECT_E2E_DIR` to a scratch directory outside the repository when you want to keep the end-to-end run directory for inspection. `scripts/e2e.sh` needs `python3` and `curl`.

Installer checks that do not change the machine:

```sh
bash -n scripts/install.sh scripts/backup-hub.sh scripts/restore-hub.sh scripts/test-hub-recovery.sh
./scripts/test-hub-recovery.sh
./scripts/install.sh --dry-run hub
FASTCONNECT_USER=ubuntu FASTCONNECT_TARGET_HOME=/home/ubuntu ./scripts/install.sh --dry-run environment 'https://hub.example.com/join#example'
```

`scripts/test-hub-recovery.sh` needs `python3` and standard shell tools, runs without root, and leaves real `/etc`, `/var`, and systemd untouched.

A real `scripts/install.sh` run requires root on Linux with systemd and changes `/usr/local/bin`, `/etc/fastconnect`, `/var/lib/fastconnect`, and systemd units. On hub updates with an existing `hub.json` it also writes a pre-update archive to `/var/backups/fastconnect` before replacing the binary. Do not run it on a shared machine or on macOS. The dry-run was checked on macOS. A real systemd install, live update, systemd backup/restore run, or VPS recovery has not yet been tested.

## Platform facts

- Prebuilt targets are `darwin/arm64`, `linux/amd64`, and `linux/arm64`. `darwin/amd64` builds, but Windows fails because `cmd/fastconnect/client.go` uses Unix `syscall.Flock`.
- Do not claim Windows or Intel Mac support without adding a build and testing it. Do not claim launchd or Windows service support; only the Linux systemd installer exists.
- Do not say a real VPS or two-machine run was tested. Tests run on one Mac over loopback.
- `crypto/tls` in Go 1.26 does not configure TLS 1.3 record ciphers or expose ML-DSA. Key exchange is hybrid ML-KEM. Signatures remain Ed25519 or public-CA RSA/ECDSA. Do not describe the whole stack as post-quantum.

## Rules for changes

- The hub must stay blind to payloads and plaintext secrets. Never log tokens, invite URLs, private keys, or payload contents. Tests check hub state and logs for leaked markers and secrets.
- Environment and client secrets are files with mode `0600`. Use `internal/fsutil` for atomic writes. The hub stores hashes of tokens and invite codes. Invite codes live in the URL fragment so they stay out of HTTP request paths.
- `hub.env` holds the plaintext admin token. Backups contain `hub.json` and `hub.env`, use mode `0600`, never overwrite an existing archive, and never delete old backups automatically. State version changes need explicit migrations; do not add silent migrations.
- New auth, protocol, or storage behavior needs a test that fails without the fix. `scripts/e2e.sh` should cover user-visible flows through the real binary. Run the full suite before saying it works.
- Keep docs and comments in plain English. Short sentences, active voice, no em dashes or curly quotes. Do not use promotional words.
- Keep CLI help, `README.md`, the `setup.md` pages, and `PROTOCOL.md` aligned when flags or behavior change. The [agent prompt](setup/agent.md) must only tell an agent to run commands that exist. Keep GitHub Markdown plain: no raw `<style>` or scripts, and test relative links when pages move.
- Leave commits, pushes, tags, releases, and repository visibility changes to the maintainer unless the task asks for them.

## Commits

Each subject has the form `type(scope): summary`. Use lowercase for the type and the scope. For example: `fix(tunnel): keep paused data sockets through a missed pong timeout`.

- Types: `feat` for new behavior, `fix` for broken behavior, `docs` for documentation only, `test` for tests only, `refactor` for code that behaves the same, `ci` for workflows, and `chore` for everything else. Do not invent other types.
- Scopes map to paths: `hub`, `tunnel`, `identity`, `invite`, and `fsutil` for `internal/<name>/`; `cli` for `cmd/fastconnect/`, including the hub, environment, and invite commands there; `scripts` for `scripts/`; `workflows` for `.github/workflows/`; and `docs` for Markdown files (`README.md`, `PROTOCOL.md`, `AGENTS.md`, `setup.md`, and `setup/`). Use the scope that covers most of the changed lines. Add a new scope only when none of these fit.
- Write the summary in the imperative mood, in plain English. Do not end it with a period. Keep code names, function names, and file paths out of it.
- Keep each commit to one behavior. A change that touches one scope gets at most 2 commits. A change that spans several scopes gets at most 4. If one behavior per commit would exceed that limit, combine closely related edits rather than make extra commits.
- Add a body only when the subject cannot say why. Use two or three sentences: what the old code did, then what it does now. Keep code, function names, and file lists out of it.
- End every commit message with a final line that starts `Tested:` and lists the checks that passed for this commit. This line is required even when the rest of the body is empty. If a check you would normally run for this change did not run, put a `Not run:` line directly before `Tested:`, name each skipped check, and give the reason. Never say a check passed if you did not run it. If no check ran, write `Tested: none`. Shell check commands belong only on the `Tested:` and `Not run:` lines, not in the summary or body.
