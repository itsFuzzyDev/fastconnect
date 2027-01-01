package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

const usageText = `fastconnect relays TCP connections to services on your own environments through a hub.

Usage:
  fastconnect help [COMMAND]
  fastconnect COMMAND --help
  fastconnect hub [--listen :8787] [--tls-cert FILE --tls-key FILE] [--state DIR] [--admin-token TOKEN] [--insecure]
  fastconnect add-environment NAME --hub URL [--admin TOKEN]
  fastconnect add-client NAME --hub URL [--admin TOKEN]
  fastconnect remove-environment NAME --hub URL [--admin TOKEN]
  fastconnect remove-client NAME --hub URL [--admin TOKEN]
  fastconnect environment '<invite>' [--allow-ports 22,3000] [--enroll-only] [--state DIR]
  fastconnect environment [--allow-ports 22,3000] [--state DIR]
  fastconnect environment allow FINGERPRINT [--state DIR]
  fastconnect environment allow --code CODE [--state DIR]
  fastconnect environment remove FINGERPRINT [--state DIR]
  fastconnect environment clients [--state DIR]
  fastconnect login '<invite>' [--state DIR]
  fastconnect fingerprint [--state DIR]
  fastconnect environments [--state DIR]
  fastconnect forward ENVIRONMENT LOCAL_PORT:REMOTE_PORT [LOCAL_PORT:REMOTE_PORT ...] [--state DIR]
  fastconnect forget-pin ENVIRONMENT [--state DIR]

Forward targets one environment and prints one listen: 127.0.0.1:PORT line per
listener when all listeners are ready, in argument order. Each line is an address
for any TCP service, not a URL. Run fastconnect help COMMAND for options and details.

Environment access:
  An environment refuses every device until you allow it. A refused device prints
  a six-digit pairing code. Run fastconnect environment allow --code CODE on the
  environment within 10 minutes, or pass the full device fingerprint from
  fastconnect fingerprint. Run allow, remove and clients as the normal user
  that runs the environment service, without sudo. Without --allow-ports, allowed
  devices can reach every loopback port. With it, they can reach only the listed
  ports. Targets are always on environment loopback: the agent tries 127.0.0.1
  first, then ::1, and never another address.

Removal:
  remove-client and remove-environment invalidate the credential, delete
  unused invites for that name, close live sessions, and free the name.
  forget-pin removes one saved environment pin on this device. A failed pin
  check never changes it.

Hub URLs:
  Use https:// for a remote hub. Plain http:// is accepted only for
  localhost, a 127.0.0.0/8 address, or ::1. Saved configs with any other
  plain http hub URL are refused when they load.

Environment:
  FASTCONNECT_ADMIN_TOKEN      used by add-environment, add-client, remove-environment and remove-client when --admin is not given
  FASTCONNECT_HUB_ADMIN_TOKEN  used by hub when --admin-token is not given
  FASTCONNECT_HOME             replaces ~/.config/fastconnect as the parent of hub, environment and client state dirs
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usageText)
		os.Exit(2)
	}
	if err := run(os.Args[1], os.Args[2:]); err != nil {
		fmt.Fprintln(os.Stderr, "fastconnect: "+err.Error())
		os.Exit(1)
	}
}

func run(cmd string, args []string) error {
	if cmd == "help" || cmd == "-h" || cmd == "--help" {
		return printHelp(args)
	}
	if wantsHelp(args) {
		return printCommandHelp(cmd, args)
	}
	switch cmd {
	case "hub":
		return runHub(args)
	case "add-environment":
		return runAddInvite("environment", args)
	case "add-client":
		return runAddInvite("client", args)
	case "remove-environment":
		return runRemove("environment", args)
	case "remove-client":
		return runRemove("client", args)
	case "environment":
		return runEnvironment(args)
	case "login":
		return runLogin(args)
	case "fingerprint":
		return runFingerprint(args)
	case "environments":
		return runEnvironments(args)
	case "forward":
		return runForward(args)
	case "forget-pin":
		return runForgetPin(args)
	default:
		return fmt.Errorf("unknown command %q; run fastconnect help", cmd)
	}
}

type parsedFlags struct {
	pos   []string
	vals  map[string]string
	bools map[string]bool
}

// parseFlags accepts value flags as --name value or --name=value and boolean
// flags as --name, interleaved with positional arguments in any order.
func parseFlags(args []string, valueNames, boolNames []string) (*parsedFlags, error) {
	values := map[string]bool{}
	for _, n := range valueNames {
		values[n] = true
	}
	bools := map[string]bool{}
	for _, n := range boolNames {
		bools[n] = true
	}
	p := &parsedFlags{vals: map[string]string{}, bools: map[string]bool{}}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			p.pos = append(p.pos, args[i+1:]...)
			break
		}
		if len(arg) > 1 && arg[0] == '-' {
			name := strings.TrimLeft(arg, "-")
			value, hasValue := "", false
			if n, v, ok := strings.Cut(name, "="); ok {
				name, value, hasValue = n, v, true
			}
			switch {
			case values[name]:
				if !hasValue {
					i++
					if i >= len(args) {
						return nil, fmt.Errorf("flag --%s needs a value", name)
					}
					value = args[i]
				}
				p.vals[name] = value
			case bools[name]:
				if hasValue {
					b, err := strconv.ParseBool(value)
					if err != nil {
						return nil, fmt.Errorf("flag --%s needs true or false", name)
					}
					p.bools[name] = b
				} else {
					p.bools[name] = true
				}
			default:
				return nil, fmt.Errorf("unknown flag %q", arg)
			}
			continue
		}
		p.pos = append(p.pos, arg)
	}
	return p, nil
}

// stateDir resolves --state, then FASTCONNECT_HOME/<role>, then ~/.config/fastconnect/<role>.
func stateDir(role, flagValue string) (string, error) {
	if flagValue != "" {
		return flagValue, nil
	}
	if home := os.Getenv("FASTCONNECT_HOME"); home != "" {
		return filepath.Join(home, role), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", errors.New("cannot find your home directory; pass --state DIR")
	}
	return filepath.Join(home, ".config", "fastconnect", role), nil
}
