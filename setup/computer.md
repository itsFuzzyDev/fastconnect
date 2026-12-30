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
fastconnect environments
```

The second command lists enrolled environments. The environment you set up should say `online`. If it says `offline`, check the environment service first.

## 3. Forward a port

Pick the service you want to reach on the environment loopback. The first port is local to your computer. The second port is on the environment.

| Goal | Command | Then |
| --- | --- | --- |
| Web service on environment port 3000 | `fastconnect forward my-environment 8080:3000` | Open `http://127.0.0.1:8080` |
| SSH on the environment | `fastconnect forward my-environment 2222:22` | Run `ssh -p 2222 you@127.0.0.1` |

Each local TCP connection gets its own session. A dropped session does not resume. A new local connection opens a new session.

> [!TIP]
> The local listener binds to `127.0.0.1` on your computer. Other machines cannot use it. Use `--state DIR` on any command to move its state, or set `FASTCONNECT_HOME` to replace `~/.config/fastconnect`.

## Use a service through the tunnel

For a web app, leave `fastconnect forward my-environment 8080:3000` running in one terminal and open `http://127.0.0.1:8080` in a browser.

For CuaCode or another terminal program on a headless environment, install an SSH server there. Leave `fastconnect forward my-environment 2222:22` running in one terminal, then run `ssh -p 2222 you@127.0.0.1` in another. Start `cuacode` inside that SSH session. fastconnect does not install CuaCode or its provider keys.
