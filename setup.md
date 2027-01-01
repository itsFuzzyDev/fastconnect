# Set up fastconnect

[**Start here**](setup.md) | [Hub](setup/hub.md) | [Environment](setup/environment.md) | [Your computer](setup/computer.md) | [Agent prompt](setup/agent.md)

fastconnect has three roles. A hub connects them. An environment runs on the machine you want to reach. A client runs on the computer you connect from.

You can set up the roles in this order. Each role has its own short page.

| Step | Machine | What it does | Guide |
| --- | --- | --- | --- |
| 1 | Hub | Relays connections and gives out invites. It needs a public HTTPS address. | [Install the hub](setup/hub.md) |
| 2 | Environment | Dials out to the hub and reaches services on its own loopback. It refuses every device until you allow its fingerprint. | [Install an environment](setup/environment.md) |
| 3 | Your computer | Logs in to the hub and forwards a local port to an environment. | [Connect your computer](setup/computer.md) |

> [!TIP]
> Want an agent to do the work? Copy the [agent prompt](setup/agent.md). It tells the agent to read these pages, check each step, and prove the environment is online.

## Before you start

- You need a domain name for the hub, such as `hub.example.com`.
- The hub machine must stay on and accept inbound TCP ports 80 and 443 from the internet.
- The environment machine needs outbound internet access. It does not need open inbound ports.
- The Linux installer for the hub and environment needs `git`, `tar`, and `curl` or `wget`. It downloads Go 1.26.2 into a temp dir when Go is missing. It does not install Go on the system.
- To build the client binary from source you need Go 1.26.2 on your computer.

## What works today

These roles do not belong to one operating system. The automated service setup uses Linux with systemd. Other systems can run the binary in a terminal.

| System | Hub | Environment | Client |
| --- | --- | --- | --- |
| Linux amd64 or arm64 | Installer and systemd | Installer and systemd | Prebuilt binary |
| Apple Silicon Mac | Run the binary in a terminal | Run the binary in a terminal | Prebuilt binary |
| Intel Mac | Builds from source, not tested | Builds from source, not tested | Builds from source, not tested |
| Windows | Not supported yet | Not supported yet | Not supported yet |

The [hub page](setup/hub.md#other-systems) and [environment page](setup/environment.md#other-systems) show the macOS terminal commands. Only Linux has the one-command service installer.

## If a step fails

- **Invite refused or expired.** Invites work once and expire after 10 minutes. Make a new invite and run the enroll command again.
- **Environment shows offline.** On the environment machine run `systemctl status fastconnect-environment --no-pager` and `sudo journalctl -u fastconnect-environment -n 50 --no-pager`. Also run `curl https://hub.example.com/healthz` there. It should print `ok`.
- **Local hub health check fails.** On the hub machine run `sudo journalctl -u fastconnect-hub -n 50 --no-pager`.
- **Client cannot log in.** Check that the client invite came from `fastconnect add-client` and that the hub address starts with `https://`.
- **Client reports access denied.** The environment has not allowed this device yet. The refusal message on your computer prints a six-digit pairing code and the exact `fastconnect environment allow --code <code>` command. Run that command on the environment within 10 minutes as the normal user that runs the agent, without `sudo`. You can also run `fastconnect fingerprint` on the computer and allow that full fingerprint on the environment. If the message says the port is not allowed, add that port to the environment `--allow-ports` list.

fastconnect only carries TCP to services on the environment loopback. Install CuaCode or another service on that machine separately. Phone and browser clients do not exist yet.
