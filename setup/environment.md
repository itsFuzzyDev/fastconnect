# Install an environment

[Start here](../setup.md) | [Hub](hub.md) | **Environment** | [Your computer](computer.md) | [Agent prompt](agent.md)

An environment is a named endpoint on a machine you want to reach. Its agent dials out to the hub and reaches services on that machine's loopback. The environment needs no inbound ports.

## 1. Make an environment invite

On the hub machine, where the binary and admin token are, run:

```sh
export FASTCONNECT_ADMIN_TOKEN="$(sudo sed -n 's/^FASTCONNECT_HUB_ADMIN_TOKEN=//p' /etc/fastconnect/hub.env)"
fastconnect add-environment my-environment --hub https://hub.example.com
```

The command prints a one-time invite URL. It works once and expires after 10 minutes. Keep it private and make it shortly before you enroll.

## 2. Install the environment service

On the environment machine, log in as your normal user and run:

```sh
git clone https://github.com/itsFuzzyDev/fastconnect.git
cd fastconnect
sudo ./scripts/install.sh environment '<environment-invite>'
```

Run it from your normal user with `sudo`, not as the root user. The script sets up these items:

| Item | Where it lives |
| --- | --- |
| Binary | `/usr/local/bin/fastconnect` |
| Service | `fastconnect-environment.service`, enabled now and at boot |
| Runs as | your normal user |
| State | `~/.config/fastconnect/environment` |
| Inbound ports | none |

The script enrolls first. Only after enrollment succeeds does it write and start the systemd unit.

## 3. Check the service

```sh
systemctl status fastconnect-environment --no-pager
sudo journalctl -u fastconnect-environment -n 50 --no-pager
```

To follow the logs live, run `sudo journalctl -u fastconnect-environment -f`. Press Ctrl-C to stop. After you log in on your computer, `fastconnect environments` should list `my-environment` as `online`.

## Restarts and updates

Later starts reuse the saved enrollment. Run `sudo ./scripts/install.sh environment` with no invite. To update, pull the new code in the checkout and run that command again.

> [!NOTE]
> fastconnect does not install CuaCode or its provider keys. Install those on this machine yourself. For a terminal on a headless machine, install an SSH server there, then forward port 22 from the [computer page](computer.md).

## Other systems

<details>
<summary>Apple Silicon macOS without systemd</summary>

macOS can run the environment agent from a terminal. It does not get a background service from `scripts/install.sh`.

```sh
git clone https://github.com/itsFuzzyDev/fastconnect.git
cd fastconnect
./scripts/build.sh
dist/fastconnect-darwin-arm64 environment '<environment-invite>'
```

The command enrolls, saves state in `~/.config/fastconnect/environment`, and reconnects in the foreground. Press Ctrl-C to stop it. To start it again from saved config, run `dist/fastconnect-darwin-arm64 environment`.

</details>

<details>
<summary>Intel Mac and Windows</summary>

Intel Macs can build the binary from source after adding a `darwin/amd64` target. It has not been tested. Windows does not build yet. There is no launchd or Windows service installer.

</details>
