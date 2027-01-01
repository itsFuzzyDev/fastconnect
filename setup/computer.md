# Connect your computer

[Start here](../setup.md) | [Hub](hub.md) | [Environment](environment.md) | **Your computer** | [Agent prompt](agent.md)

The client is the computer you connect from. You build the binary once, log in with a one-time invite, and forward local ports to services on an environment. You need Go 1.26.2 to run the build script.

## 1. Install the client binary

Clone the repository and build the binaries:

```sh
git clone https://github.com/itsFuzzyDev/fastconnect.git
cd fastconnect
./scripts/build.sh
```

Copy the binary for your computer into a directory on your `PATH`. This example is for an Apple Silicon Mac:

```sh
sudo install -m 0755 dist/fastconnect-darwin-arm64 /usr/local/bin/fastconnect
```

Use the matching file for your system:

| Computer | Binary |
| --- | --- |
| Apple Silicon Mac | `dist/fastconnect-darwin-arm64` |
| Linux on amd64 | `dist/fastconnect-linux-amd64` |
| Linux on arm64 | `dist/fastconnect-linux-arm64` |
| Intel Mac | No prebuilt binary. It builds from source and has not been tested. |
| Windows | Not supported yet |

## 2. Log in

On the hub machine, make a client invite:

```sh
export FASTCONNECT_ADMIN_TOKEN="$(sudo sed -n 's/^FASTCONNECT_HUB_ADMIN_TOKEN=//p' /etc/fastconnect/hub.env)"
fastconnect add-client my-laptop --hub https://hub.example.com
```

Copy the printed invite URL. It works once and expires after 10 minutes. On your computer, run:

```sh
fastconnect login '<client-invite>'
fastconnect fingerprint
fastconnect environments
```

`login` prints the device's full fingerprint. The `fingerprint` command prints it again later. You do not need to copy that 64-character value to allow the device. Start a forward and open a connection to it. The first session is refused, and `forward` logs a six-digit pairing code with the exact command to run. On the environment machine, as the normal user that runs the agent and without `sudo`, run:

```sh
fastconnect environment allow --code 482913
```

Use the code your `forward` printed, within 10 minutes. Or run `fastconnect environment allow <fingerprint>` on the environment with the full fingerprint from `fingerprint`.

The environment refuses this device until it is allowed locally. On a refused session, `forward` logs `access denied for this device`, prints the pairing code and full fingerprint, and resets the local connection. It saves no pin for a refused session. The environment logs the refused fingerprint and pairing code. Changes to the allowlist apply to new sessions without a restart.

The `environments` command lists enrolled environments. The environment you set up should say `online`. If it says `offline`, check the environment service first. Being listed as `online` does not allow this device yet. You must allow it on the environment.

## 3. Forward a port

Pick the service you want to reach on the environment loopback. The first port is local to your computer. The second port is on the environment.

| Goal | Command | Then |
| --- | --- | --- |
| Web service on environment port 3000 | `fastconnect forward my-environment 8080:3000` | Open `http://127.0.0.1:8080` |
| SSH on the environment | `fastconnect forward my-environment 2222:22` | Run `ssh -p 2222 you@127.0.0.1` |

When it is ready, `forward` prints `listen: 127.0.0.1:LOCAL_PORT`. That line is an address without a URL scheme, so the same forward works for HTTP, SSH, or another TCP service. Add `http://` only when a browser or HTTP client needs a URL. For SSH, give `ssh` the host `127.0.0.1` and the local port.

Each local TCP connection gets its own session. A dropped session does not resume. A new local connection opens a new session. A refused or aborted session resets the local connection so a local app cannot mistake it for a complete transfer.

If `forward` reports `access denied for this device`, the environment does not allow this device yet. Run the `fastconnect environment allow --code <code>` command from the refusal log on the environment within 10 minutes, as the normal service user without `sudo`. Or allow the full fingerprint with `fastconnect fingerprint`. If it reports that the port is not allowed, the environment started with `--allow-ports` and the list does not include that port. The environment owner must add it there.

> [!TIP]
> The local listener binds to `127.0.0.1` on your computer. Other machines cannot use it. Use `--state DIR` on any command to move its state, or set `FASTCONNECT_HOME` to replace `~/.config/fastconnect`.

### Forget a saved pin after a re-key

Your computer saves the first environment certificate it sees. A later certificate or hub listing with another fingerprint is refused and the saved pin stays. After a legitimate environment re-key, run this on your computer only when you trust the new key:

```sh
fastconnect forget-pin my-environment
```

The next allowed session pins the new certificate. No failed check forgets a pin automatically. To remove this computer from the hub, the hub owner runs `fastconnect remove-client my-laptop --hub https://hub.example.com` on the [hub machine](hub.md#remove-a-client-or-environment).

## Use a service through the tunnel

For a web app, leave `fastconnect forward my-environment 8080:3000` running in one terminal and open `http://127.0.0.1:8080` in a browser.

For CuaCode or another terminal program on a headless environment, install an SSH server there. Leave `fastconnect forward my-environment 2222:22` running in one terminal, then run `ssh -p 2222 you@127.0.0.1` in another. Start `cuacode` inside that SSH session. fastconnect does not install CuaCode or its provider keys.
