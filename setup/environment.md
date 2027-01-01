# Install an environment

[Start here](../setup.md) | [Hub](hub.md) | **Environment** | [Your computer](computer.md) | [Agent prompt](agent.md)

An environment is a named endpoint on a machine you want to reach. Its agent dials out to the hub and reaches services on that machine's loopback. The environment needs no inbound ports. It refuses every device until you add that device's fingerprint on the environment machine.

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

To limit which loopback ports allowed devices can reach, add `--allow-ports` with a comma-separated list:

```sh
sudo ./scripts/install.sh environment '<environment-invite>' --allow-ports 22,3000
```

Without that flag, allowed devices can reach every loopback port. With it, a request for another port is refused before the agent dials the target.

Targets are always on the loopback of the environment machine. The agent tries `127.0.0.1` first, then `::1` if the first dial fails. It never dials another host. A service bound only to IPv6 loopback works through the same forward command.

## 3. Allow your device

A new environment refuses every device. Try to use the environment from your computer first, for example with `fastconnect forward my-environment 8080:3000`. On a refused session, `forward` logs `access denied for this device` and prints a six-digit pairing code plus the exact command to run. On the environment machine, run that command as the same normal user that runs the service, without `sudo`:

```sh
fastconnect environment allow --code 482913
fastconnect environment clients
```

Replace `482913` with the code your device printed. You can also read codes from the agent log with `sudo journalctl -u fastconnect-environment -n 50 --no-pager`, but run `fastconnect environment allow` itself without `sudo`. The command refuses to run as root so it cannot create root-owned files in your state directory or write to `/root`.

Pairing codes expire after 10 minutes and only match a device refused by this environment in that window. If two pending devices share a code, the command refuses and adds nothing.

You can still allow a full 64-character fingerprint instead. Run `fastconnect fingerprint` on your computer, then run `fastconnect environment allow <fingerprint>` on the environment as the normal service user without `sudo`.

`environment clients` lists the allowed full fingerprints. The running service reads this local list for each new session. It needs no restart after you add or remove an entry. To remove access for new sessions, run `fastconnect environment remove <fingerprint>` as that same user without `sudo`. Removing a fingerprint blocks new sessions from that device. It leaves the environment enrolled and its hub token valid. To revoke the environment itself, use `fastconnect remove-environment` on the [hub](hub.md#remove-a-client-or-environment).

The hub cannot add entries to this list. Approve only codes from sessions you started yourself and fingerprints you read from your own logged-in devices.

## 4. Check the service

```sh
systemctl status fastconnect-environment --no-pager
sudo journalctl -u fastconnect-environment -n 50 --no-pager
```

To follow the logs live, run `sudo journalctl -u fastconnect-environment -f`. Press Ctrl-C to stop. After you log in on your computer, `fastconnect environments` should list `my-environment` as `online`. After you allow the device with a code or fingerprint, a `fastconnect forward` session should reach the target.

## Restarts and updates

Later starts reuse the saved enrollment. Run `sudo ./scripts/install.sh environment` with no invite. To update, pull the new code in the checkout and run that command again. The installer builds from the current checkout and ignores `dist/`; pass `FASTCONNECT_BIN` to use a specific binary. Pass `--allow-ports` again on later installs to keep a port limit. Without the flag, the rewritten unit allows every loopback port.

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

The command enrolls, saves state in `~/.config/fastconnect/environment`, and reconnects in the foreground. Press Ctrl-C to stop it. To start it again from saved config, run `dist/fastconnect-darwin-arm64 environment`. Add `--allow-ports 22,3000` to either command to limit the allowed loopback ports. Run `dist/fastconnect-darwin-arm64 environment allow --code <code>` or `dist/fastconnect-darwin-arm64 environment allow <fingerprint>` as the same normal user without `sudo` to allow a device.

</details>

<details>
<summary>Intel Mac and Windows</summary>

Intel Macs can build the binary from source after adding a `darwin/amd64` target. It has not been tested. Windows does not build yet. There is no launchd or Windows service installer.

</details>
