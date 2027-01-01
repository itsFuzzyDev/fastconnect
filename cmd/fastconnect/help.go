package main

import (
	"fmt"
	"strings"
)

const hubHelp = `fastconnect hub - relay connections and serve invites

Usage:
  fastconnect hub [options]

Options:
  --listen ADDR         Address to listen on. The default is :8787.
  --tls-cert FILE       TLS certificate for HTTPS and secure WebSocket clients.
  --tls-key FILE        TLS private key for the certificate. Give both TLS flags together.
  --state DIR           State directory. Overrides FASTCONNECT_HOME and the default location.
  --admin-token TOKEN   Admin token. Overrides FASTCONNECT_HUB_ADMIN_TOKEN.
  --insecure            Allow plain HTTP on a non-loopback address behind a TLS proxy.

Without TLS flags, the hub refuses a non-loopback listen address unless --insecure is set.
Use --insecure only when a proxy such as Caddy terminates TLS in front of the hub.
The hub stores only a hash of the admin token. If no token is stored, it prints one once.
`

const addEnvironmentHelp = `fastconnect add-environment - create a one-time invite for an environment

Usage:
  fastconnect add-environment NAME --hub URL [--admin TOKEN]

Arguments:
  NAME          Environment name. Use 1-32 lowercase letters, digits or hyphens, starting with a letter or digit.

Options:
  --hub URL     Public hub address. Use https:// for a remote hub.
  --admin TOKEN Admin token. Overrides FASTCONNECT_ADMIN_TOKEN.

The invite expires after 10 minutes. It works once. The invite code stays in the URL fragment.
`

const addClientHelp = `fastconnect add-client - create a one-time invite for a client device

Usage:
  fastconnect add-client NAME --hub URL [--admin TOKEN]

Arguments:
  NAME          Device name. Use 1-32 lowercase letters, digits or hyphens, starting with a letter or digit.

Options:
  --hub URL     Public hub address. Use https:// for a remote hub.
  --admin TOKEN Admin token. Overrides FASTCONNECT_ADMIN_TOKEN.

The invite expires after 10 minutes. It works once. The invite code stays in the URL fragment.
`

const removeEnvironmentHelp = `fastconnect remove-environment - revoke an environment and free its name

Usage:
  fastconnect remove-environment NAME --hub URL [--admin TOKEN]

Removal invalidates the environment token, deletes unused invites for that name, closes live
sessions, and lets you enroll a new environment with the same name. It does not delete files or
stop services on the environment machine.

Options:
  --hub URL     Public hub address.
  --admin TOKEN Admin token. Overrides FASTCONNECT_ADMIN_TOKEN.
`

const removeClientHelp = `fastconnect remove-client - revoke a client device and free its name

Usage:
  fastconnect remove-client NAME --hub URL [--admin TOKEN]

Removal invalidates the device token, deletes unused invites for that name, closes live sessions,
and lets you enroll a new device with the same name. It does not change allowlists on environments.

Options:
  --hub URL     Public hub address.
  --admin TOKEN Admin token. Overrides FASTCONNECT_ADMIN_TOKEN.
`

const environmentHelp = `fastconnect environment - enroll or run an environment agent

Usage:
  fastconnect environment '<invite>' [options]
  fastconnect environment [options]
  fastconnect environment allow FINGERPRINT [--state DIR]
  fastconnect environment allow --code CODE [--state DIR]
  fastconnect environment remove FINGERPRINT [--state DIR]
  fastconnect environment clients [--state DIR]

With an invite, the agent enrolls this machine and then starts. Without an invite, it starts from
the saved configuration. The agent dials out to the hub and reaches only loopback services.

Options for enrollment and start:
  --allow-ports LIST   Comma-separated target ports, for example 22,3000. Without it, allowed devices
                       can reach every loopback port. The value is not saved across restarts.
  --enroll-only        Save the enrolled config and identity, then exit without starting the agent.
  --state DIR          State directory for this environment. Overrides FASTCONNECT_HOME and the default.

Access commands (run as the normal service user, without sudo; root is refused):
  allow FINGERPRINT    Add one device certificate fingerprint to the local allowlist.
  allow --code CODE    Allow one recent refused device that matches six-digit pairing code CODE.
  remove FINGERPRINT   Remove one fingerprint from the local allowlist.
  clients              List allowed fingerprints. Prints no allowed clients when the list is empty.

Run fastconnect environment allow --help for details about an access command.
`

const environmentAllowHelp = `fastconnect environment allow - allow one device on this environment

Usage:
  fastconnect environment allow FINGERPRINT [--state DIR]
  fastconnect environment allow --code CODE [--state DIR]

With --code, CODE is the six-digit pairing code that a refused device prints. It matches only
a device refused by this environment in the last 10 minutes. A wrong, expired, corrupt or
ambiguous code adds nothing. Full fingerprint mode adds FINGERPRINT directly. Both modes
write the full fingerprint to the local allowlist and remove any matching pending entry.

The hub cannot add a device to this list. Changes apply to new sessions without a restart.
Run this as the normal user that runs the environment service, without sudo. Running as root
is refused.

Options:
  --code CODE   Six-digit pairing code from a refused device session (000000 to 999999).
  --state DIR   Environment state directory. Overrides FASTCONNECT_HOME and the default.
`

const environmentRemoveHelp = `fastconnect environment remove - revoke one device on this environment

Usage:
  fastconnect environment remove FINGERPRINT [--state DIR]

The fingerprint is removed from the local allowlist. New sessions from that device are refused.
Existing sessions are not closed. Run this as the normal user that runs the environment service,
without sudo. Running as root is refused.

Options:
  --state DIR   Environment state directory. Overrides FASTCONNECT_HOME and the default.
`

const environmentClientsHelp = `fastconnect environment clients - list devices allowed on this environment

Usage:
  fastconnect environment clients [--state DIR]

Each line is the full certificate fingerprint of one allowed device. When the list is empty, the command
prints no allowed clients. Run this as the normal user that runs the environment service, without sudo.
Running as root is refused.

Options:
  --state DIR   Environment state directory. Overrides FASTCONNECT_HOME and the default.
`

const loginHelp = `fastconnect login - enroll this device as a client

Usage:
  fastconnect login '<invite>' [--state DIR]

The invite must be for a client. Login saves the device identity and token, then prints the full
device fingerprint. Allow this device on each environment this device needs to reach, either with
the pairing code from a refused session or with this fingerprint.

Options:
  --state DIR   Client state directory. Overrides FASTCONNECT_HOME and the default.
`

const fingerprintHelp = `fastconnect fingerprint - print this device's certificate fingerprint

Usage:
  fastconnect fingerprint [--state DIR]

Print the full fingerprint of the logged-in client device. Use this value with
fastconnect environment allow on an environment machine, or use the six-digit pairing code
that fastconnect forward prints when a session is refused.

Options:
  --state DIR   Client state directory. Overrides FASTCONNECT_HOME and the default.
`

const environmentsHelp = `fastconnect environments - list environments on the hub

Usage:
  fastconnect environments [--state DIR]

Each line gives an environment name, whether it is online, and the first 16 characters of its
certificate fingerprint. The command uses the saved hub address and device token.

Options:
  --state DIR   Client state directory. Overrides FASTCONNECT_HOME and the default.
`

const forwardHelp = `fastconnect forward - forward local TCP ports to an environment

Usage:
  fastconnect forward ENVIRONMENT LOCAL_PORT:REMOTE_PORT [LOCAL_PORT:REMOTE_PORT ...] [--state DIR]

Arguments:
  ENVIRONMENT            Environment name on the hub. See fastconnect environments.
                         All pairs target this environment.
  LOCAL_PORT:REMOTE_PORT Local port on 127.0.0.1 and port on the environment loopback.
                         Repeat to forward more ports on the same environment. Use local
                         port 0 to pick a free port. Remote port range is 1-65535.
                         Explicit local ports must be unique.

Examples:
  fastconnect forward my-environment 2222:22
  fastconnect forward my-environment 2222:22 8080:3000

Every local listener binds 127.0.0.1 before forward prints anything. When all binds succeed,
forward prints one listen: 127.0.0.1:PORT line per listener, in argument order. When a
connection arrives, forward opens a new session through the hub and checks the environment
certificate pin. The service must listen on 127.0.0.1 or ::1 on the environment. Ctrl-C
closes all listeners.

Options:
  --state DIR   Client state directory. Overrides FASTCONNECT_HOME and the default.
`

const forgetPinHelp = `fastconnect forget-pin - forget a saved environment certificate pin

Usage:
  fastconnect forget-pin ENVIRONMENT [--state DIR]

Use this only after a legitimate environment re-key. The next allowed session saves a new pin on
first use. A certificate mismatch never changes a pin automatically.

Options:
  --state DIR   Client state directory. Overrides FASTCONNECT_HOME and the default.
`

var commandHelp = map[string]string{
	"hub":                 hubHelp,
	"add-environment":     addEnvironmentHelp,
	"add-client":          addClientHelp,
	"remove-environment":  removeEnvironmentHelp,
	"remove-client":       removeClientHelp,
	"environment":         environmentHelp,
	"environment allow":   environmentAllowHelp,
	"environment remove":  environmentRemoveHelp,
	"environment clients": environmentClientsHelp,
	"login":               loginHelp,
	"fingerprint":         fingerprintHelp,
	"environments":        environmentsHelp,
	"forward":             forwardHelp,
	"forget-pin":          forgetPinHelp,
}

func wantsHelp(args []string) bool {
	for _, arg := range args {
		if arg == "-h" || arg == "--help" {
			return true
		}
	}
	return false
}

// printHelp prints global help or help for one command. Words are command names.
func printHelp(words []string) error {
	var names []string
	for _, word := range words {
		if word == "" || word == "-h" || word == "--help" {
			continue
		}
		if strings.HasPrefix(word, "-") {
			return fmt.Errorf("usage: fastconnect help [COMMAND]")
		}
		names = append(names, word)
	}
	if len(names) == 0 {
		fmt.Print(usageText)
		return nil
	}
	key := strings.Join(names, " ")
	if text, ok := commandHelp[key]; ok {
		fmt.Print(text)
		return nil
	}
	return fmt.Errorf("unknown help topic %q; run fastconnect help", key)
}

// printCommandHelp handles fastconnect COMMAND --help, including the access
// subcommands under environment.
func printCommandHelp(cmd string, args []string) error {
	if cmd == "environment" {
		for i := 0; i < len(args); i++ {
			arg := args[i]
			// Skip flag values so a state directory named allow or clients is not a help topic.
			if arg == "--state" || arg == "--allow-ports" || arg == "--code" {
				i++
				continue
			}
			if strings.HasPrefix(arg, "--state=") || strings.HasPrefix(arg, "--allow-ports=") || strings.HasPrefix(arg, "--code=") {
				continue
			}
			if arg == "allow" || arg == "remove" || arg == "clients" {
				fmt.Print(commandHelp["environment "+arg])
				return nil
			}
		}
	}
	if text, ok := commandHelp[cmd]; ok {
		fmt.Print(text)
		return nil
	}
	return fmt.Errorf("unknown command %q; run fastconnect help", cmd)
}
