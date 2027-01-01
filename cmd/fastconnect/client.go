package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"

	"github.com/coder/websocket"
	"github.com/itsFuzzyDev/fastconnect/internal/fsutil"
	"github.com/itsFuzzyDev/fastconnect/internal/identity"
	"github.com/itsFuzzyDev/fastconnect/internal/invite"
	"github.com/itsFuzzyDev/fastconnect/internal/tunnel"
)

const pinsFileName = "pins.json"

type pinsFile struct {
	Environments map[string]string `json:"environments"`
}

// pinStore remembers the environment certificate fingerprints this device has seen.
// Every check reads the file again, and remember merges under a file lock, so
// separate forward processes do not overwrite each other's pins.
type pinStore struct {
	mu       sync.Mutex
	path     string
	lockPath string
}

func readPins(path string) (map[string]string, error) {
	environments := map[string]string{}
	data, ok, err := fsutil.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return environments, nil
	}
	var f pinsFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("pins file %s is unreadable; refusing to guess: %w", path, err)
	}
	for name, fp := range f.Environments {
		if !invite.ValidName(name) || !identity.ValidFingerprint(fp) {
			return nil, fmt.Errorf("pins file %s has an invalid entry for environment %q; refusing to guess", path, name)
		}
		environments[name] = fp
	}
	return environments, nil
}

func loadPins(dir string) (*pinStore, error) {
	p := &pinStore{
		path:     filepath.Join(dir, pinsFileName),
		lockPath: filepath.Join(dir, pinsFileName+".lock"),
	}
	if _, err := readPins(p.path); err != nil {
		return nil, err
	}
	return p, nil
}

// check returns the fingerprint a session must present. When the environment is
// already pinned, a different hub listing is reported as a mismatch.
func (p *pinStore) check(name, listedFP string) (expected string, pinned bool, err error) {
	if !identity.ValidFingerprint(listedFP) {
		return "", false, fmt.Errorf("hub listed an invalid fingerprint for environment %q", name)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	environments, err := readPins(p.path)
	if err != nil {
		return "", false, err
	}
	if fp, ok := environments[name]; ok {
		if fp != listedFP {
			return "", true, &identity.PinMismatchError{Got: listedFP, Want: fp}
		}
		return fp, true, nil
	}
	return listedFP, false, nil
}

// remember stores the pin on first successful contact. It never replaces an
// existing, different pin.
func (p *pinStore) remember(name, fp string) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	lock, err := os.OpenFile(p.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("lock pins: %w", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock pins: %w", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	environments, err := readPins(p.path)
	if err != nil {
		return err
	}
	if cur, ok := environments[name]; ok {
		if cur != fp {
			return &identity.PinMismatchError{Got: fp, Want: cur}
		}
		return nil
	}
	environments[name] = fp
	data, err := json.MarshalIndent(pinsFile{Environments: environments}, "", "  ")
	if err != nil {
		return err
	}
	if err := fsutil.WriteFile(p.path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("save pins: %w", err)
	}
	return nil
}

// forget removes one saved environment pin. Only an explicit local command
// calls it; a mismatch never changes the pin store.
func (p *pinStore) forget(name string) (bool, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	lock, err := os.OpenFile(p.lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, fmt.Errorf("lock pins: %w", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return false, fmt.Errorf("lock pins: %w", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

	environments, err := readPins(p.path)
	if err != nil {
		return false, err
	}
	if _, ok := environments[name]; !ok {
		return false, nil
	}
	delete(environments, name)
	data, err := json.MarshalIndent(pinsFile{Environments: environments}, "", "  ")
	if err != nil {
		return false, err
	}
	if err := fsutil.WriteFile(p.path, append(data, '\n'), 0o600); err != nil {
		return false, fmt.Errorf("save pins: %w", err)
	}
	return true, nil
}

func warnPinMismatch(environment, expected, got, detail string) {
	const line = "!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!!"
	fmt.Fprintln(os.Stderr)
	fmt.Fprintln(os.Stderr, line)
	fmt.Fprintf(os.Stderr, "fastconnect: CERTIFICATE PIN MISMATCH for environment %q\n", environment)
	fmt.Fprintf(os.Stderr, "  expected fingerprint: %s\n", expected)
	fmt.Fprintf(os.Stderr, "  received fingerprint: %s (%s)\n", got, detail)
	fmt.Fprintln(os.Stderr, "  REFUSING this session. The stored pin was NOT changed.")
	fmt.Fprintf(os.Stderr, "  If the environment was legitimately re-keyed, run: fastconnect forget-pin %s\n", environment)
	fmt.Fprintln(os.Stderr, line)
}

func parsePortSpec(spec string) (local, remote int, err error) {
	localStr, remoteStr, ok := strings.Cut(spec, ":")
	if !ok {
		return 0, 0, errors.New("port spec must look like LOCAL_PORT:REMOTE_PORT")
	}
	local, err = strconv.Atoi(localStr)
	if err != nil || local < 0 || local > 65535 {
		return 0, 0, fmt.Errorf("invalid local port %q", localStr)
	}
	remote, err = strconv.Atoi(remoteStr)
	if err != nil || remote < 1 || remote > 65535 {
		return 0, 0, fmt.Errorf("invalid remote port %q: must be 1-65535", remoteStr)
	}
	return local, remote, nil
}

type portPair struct {
	local  int
	remote int
}

// parsePortPairs validates every pair before any listener opens. Local port 0
// may repeat; explicit local ports must be unique. One remote port may be
// forwarded to several local ports.
func parsePortPairs(specs []string) ([]portPair, error) {
	if len(specs) == 0 {
		return nil, errors.New("at least one LOCAL_PORT:REMOTE_PORT pair is required")
	}
	pairs := make([]portPair, 0, len(specs))
	seenLocal := map[int]bool{}
	for _, spec := range specs {
		local, remote, err := parsePortSpec(spec)
		if err != nil {
			return nil, fmt.Errorf("invalid port pair %q: %w", spec, err)
		}
		if local != 0 {
			if seenLocal[local] {
				return nil, fmt.Errorf("duplicate local port %d: use different local ports or 0", local)
			}
			seenLocal[local] = true
		}
		pairs = append(pairs, portPair{local: local, remote: remote})
	}
	return pairs, nil
}

func runForward(args []string) error {
	p, err := parseFlags(args, []string{"state"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) < 2 {
		return errors.New("usage: fastconnect forward ENVIRONMENT LOCAL_PORT:REMOTE_PORT [LOCAL_PORT:REMOTE_PORT ...] [--state DIR]")
	}
	environmentName := p.pos[0]
	if !invite.ValidName(environmentName) {
		return fmt.Errorf("invalid environment name %q", environmentName)
	}
	pairs, err := parsePortPairs(p.pos[1:])
	if err != nil {
		return err
	}
	dir, err := stateDir("client", p.vals["state"])
	if err != nil {
		return err
	}
	cfg, err := loadConfig(filepath.Join(dir, configFileName))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("not logged in: no client config in %s; run fastconnect login '<invite>' first", dir)
	}
	if err != nil {
		return err
	}
	id, err := identity.Load(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("client identity is missing from %s; log in again with a new invite", dir)
		}
		return err
	}
	pins, err := loadPins(dir)
	if err != nil {
		return err
	}

	listeners := make([]net.Listener, 0, len(pairs))
	closeAll := func() {
		for _, ln := range listeners {
			ln.Close()
		}
	}
	defer closeAll()
	for _, pair := range pairs {
		ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(pair.local)))
		if err != nil {
			closeAll()
			return fmt.Errorf("listen on 127.0.0.1:%d: %w", pair.local, err)
		}
		listeners = append(listeners, ln)
	}
	for _, ln := range listeners {
		fmt.Printf("listen: 127.0.0.1:%d\n", ln.Addr().(*net.TCPAddr).Port)
	}

	logger := log.New(os.Stderr, "fastconnect forward: ", log.LstdFlags)
	sigCtx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithCancel(sigCtx)
	defer cancel()

	errCh := make(chan error, len(listeners))
	var wg sync.WaitGroup
	for i, ln := range listeners {
		remotePort := pairs[i].remote
		wg.Add(1)
		go func(ln net.Listener, remotePort int) {
			defer wg.Done()
			for {
				conn, err := ln.Accept()
				if err != nil {
					errCh <- err
					return
				}
				go forwardConn(ctx, cfg, id, pins, environmentName, remotePort, conn, logger)
			}
		}(ln, remotePort)
	}

	var acceptErr error
	select {
	case <-ctx.Done():
	case err := <-errCh:
		if ctx.Err() == nil {
			acceptErr = err
		}
	}
	cancel()
	closeAll()
	wg.Wait()
	return acceptErr
}

// forwardConn gives one accepted local TCP connection its own hub session to
// the chosen loopback port on the environment.
func forwardConn(ctx context.Context, cfg savedConfig, id *identity.Identity, pins *pinStore, environmentName string, remotePort int, local net.Conn, logger *log.Logger) {
	reachedRelay := false
	defer func() {
		if reachedRelay {
			local.Close()
			return
		}
		tunnel.Reset(local)
	}()

	listCtx, cancelList := context.WithTimeout(ctx, tunnel.HandshakeTimeout)
	list, err := listEnvironments(listCtx, cfg)
	cancelList()
	if err != nil {
		logger.Printf("environment %q port %d: cannot list environments: %v", environmentName, remotePort, err)
		return
	}
	var entry *environmentListing
	for i := range list {
		if list[i].Name == environmentName {
			entry = &list[i]
			break
		}
	}
	if entry == nil {
		logger.Printf("environment %q port %d: hub does not list that environment", environmentName, remotePort)
		return
	}
	expected, pinned, err := pins.check(environmentName, entry.Fingerprint)
	if err != nil {
		var mm *identity.PinMismatchError
		if errors.As(err, &mm) {
			warnPinMismatch(environmentName, mm.Want, mm.Got, "in the hub's environment list; pins.json has a different pin")
		} else {
			logger.Printf("environment %q port %d: %v", environmentName, remotePort, err)
		}
		return
	}
	if !entry.Online {
		logger.Printf("environment %q port %d: environment is offline", environmentName, remotePort)
		return
	}

	query := url.Values{"environment": {environmentName}, "port": {strconv.Itoa(remotePort)}}.Encode()
	ws, err := tunnel.DialWS(ctx, cfg.Hub, "/v1/client/data?"+query, cfg.Token)
	if err != nil {
		logger.Printf("environment %q port %d: %v", environmentName, remotePort, err)
		return
	}
	sessCtx, cancelSess := context.WithCancel(ctx)
	defer cancelSess()
	var backpressure tunnel.Backpressure
	go tunnel.KeepAliveData(sessCtx, ws, tunnel.HeartbeatInterval, tunnel.HeartbeatTimeout, backpressure.Active)
	raw := websocket.NetConn(sessCtx, ws, websocket.MessageBinary)
	tlsCfg, err := id.ClientConfig(expected)
	if err != nil {
		logger.Printf("environment %q port %d: %v", environmentName, remotePort, err)
		ws.CloseNow()
		return
	}
	tlsConn := tls.Client(raw, tlsCfg)
	hctx, cancelHandshake := context.WithTimeout(sessCtx, tunnel.HandshakeTimeout)
	err = tlsConn.HandshakeContext(hctx)
	cancelHandshake()
	if err != nil {
		var mm *identity.PinMismatchError
		if errors.As(err, &mm) {
			warnPinMismatch(environmentName, mm.Want, mm.Got, "in the environment's TLS certificate")
		} else {
			logger.Printf("environment %q port %d: inner TLS handshake failed: %v", environmentName, remotePort, err)
		}
		ws.CloseNow()
		return
	}
	status, err := readInnerStatus(tlsConn)
	if err != nil {
		logger.Printf("environment %q port %d: no access answer from the environment: %v", environmentName, remotePort, err)
		ws.CloseNow()
		return
	}
	switch status {
	case innerReady:
	case innerDenyFingerprint:
		if code, codeErr := identity.PairingCode(expected, id.Fingerprint); codeErr == nil {
			logger.Printf("environment %q port %d: access denied for this device. Pairing code %s (works only if the environment recorded this refusal in the last 10 minutes). Run on the environment as the normal user that runs the service, without sudo: fastconnect environment allow --code %s. Full device fingerprint: %s (or run: fastconnect environment allow %s)", environmentName, remotePort, code, code, id.Fingerprint, id.Fingerprint)
		} else {
			logger.Printf("environment %q port %d: access denied for this device. Ask the environment owner to allow fingerprint %s with: fastconnect environment allow %s", environmentName, remotePort, id.Fingerprint, id.Fingerprint)
		}
		ws.CloseNow()
		return
	case innerDenyPort:
		logger.Printf("environment %q port %d: access denied. The environment does not allow port %d. Add it to --allow-ports on the environment.", environmentName, remotePort, remotePort)
		ws.CloseNow()
		return
	default:
		logger.Printf("environment %q port %d: environment sent unknown session status %d", environmentName, remotePort, status)
		ws.CloseNow()
		return
	}
	if err := pins.remember(environmentName, expected); err != nil {
		var mm *identity.PinMismatchError
		if errors.As(err, &mm) {
			warnPinMismatch(environmentName, mm.Want, mm.Got, "in the environment's TLS certificate")
		} else {
			logger.Printf("environment %q port %d: %v; refusing session", environmentName, remotePort, err)
		}
		ws.CloseNow()
		return
	}
	if !pinned {
		logger.Printf("pinned environment %q fingerprint %s on first use", environmentName, expected[:16])
	}
	reachedRelay = true
	tunnel.RelayWithBackpressure(tlsConn, local, &backpressure)
}
