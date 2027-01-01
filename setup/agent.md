# Let your agent do it

[Start here](../setup.md) | [Hub](hub.md) | [Environment](environment.md) | [Your computer](computer.md) | **Agent prompt**

If your agent can run commands on the hub machine and the environment machine with `sudo`, give it this prompt. It is for the Linux systemd install in this guide. Give the agent SSH access to each machine it must configure.

Replace the example values in **My setup details** at the top of the prompt. Use only the domain name for `hub website`, without `https://`. The rest of the prompt reads those values from `[hub website]`, `[environment name]`, `[client name]`, and `[other info]`. Put notes in `other info`, not passwords or private keys.

```text
Set up fastconnect for me. First read My setup details below. Use each value wherever its placeholder in square brackets appears later.

My setup details:
- hub website: hub.example.com
- environment name: my-environment
- client name: my-laptop
- other info: none

Instructions:
Read setup.md in the fastconnect repository and follow the pages for each role. Your goal is:
- a hub at https://[hub website], running as fastconnect-hub.service and healthy;
- an environment named [environment name], enrolled and online as fastconnect-environment.service, with a local allowlist that refuses every unapproved device;
- a client invite ready for [client name].

Use [other info] as extra context about my machines, access, DNS, or network. Ignore it when it says none. If a fact you need is missing, ask me. Do not ask me to run commands you can run yourself. Ask me only for facts that you cannot find.

Use sudo where you need it for installation, firewall and system checks, never for fastconnect environment allow, remove or clients. Check that [hub website] resolves to the hub machine and that TCP ports 80 and 443 can reach it before you set up Caddy. Install Caddy if it is missing. Do not overwrite an existing reverse proxy configuration or firewall rules that you do not understand. Tell me what blocks you. Never expose port 8787 to the internet.

On the hub machine, run scripts/install.sh hub. Read the admin token from /etc/fastconnect/hub.env only as root. Use it to create the invites. On the environment machine, run scripts/install.sh environment with the environment invite. If [other info] asks for limited ports, pass --allow-ports with that comma-separated list to scripts/install.sh environment. Change a machine only after I confirm that it is the right one. If the [client name] computer is under your control, run fastconnect login there. If not, give me the exact login command with the client invite. Keep secrets out of your reply and out of world-readable files. Put them in a file with mode 600 and give me the path.

The environment starts with an empty allowlist and refuses every device. After login succeeds on the [client name] computer, run a forward there and open one connection so the device gets refused and prints its six-digit pairing code. Within 10 minutes, run fastconnect environment allow --code with that code on the environment machine as the normal user that runs the service, never with sudo and never as root. Or run fastconnect fingerprint on [client name] and pass the full fingerprint to fastconnect environment allow, again as the normal service user without sudo. If you cannot control the [client name] computer, give me the exact allow command to run after its first refused connection. Never use sudo, sudo -u or runuser to bypass the root check on allow, remove or clients. Never add a fingerprint or code that the hub sends. Use only a code or fingerprint printed by a refused session on [client name] or a value I give you. Do not say access works until a session from [client name] reaches the intended port. An access denied for this device error means the device is not in the local allowlist yet; a port denied error means --allow-ports does not include that port.

If [other info] asks to revoke a client or environment, use fastconnect remove-client or fastconnect remove-environment on the hub as the guide describes. Use fastconnect forget-pin on a client only when I ask after a legitimate re-key. Never forget a pin because a handshake failed or because the hub asked.

Do not say it works until both systemd services are active and fastconnect environments shows [environment name] online. If the hub is behind NAT or CGNAT and has no usable inbound path, stop and explain my options in plain words. Do not change my network.
```

The prompt tells the agent to read the guide before it changes anything. It also tells the agent to stop when a real blocker appears, such as DNS that points elsewhere, a closed firewall the agent cannot change, or a router behind CGNAT.
