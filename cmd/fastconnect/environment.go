package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/rand/v2"
	"net"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"syscall"
	"time"

	"github.com/coder/websocket"
	"github.com/itsFuzzyDev/fastconnect/internal/fsutil"
	"github.com/itsFuzzyDev/fastconnect/internal/identity"
	"github.com/itsFuzzyDev/fastconnect/internal/invite"
	"github.com/itsFuzzyDev/fastconnect/internal/tunnel"
)

func runEnvironment(args []string) error {
	p, err := parseFlags(args, []string{"state", "allow-ports", "code"}, []string{"enroll-only"})
	if err != nil {
		return err
	}
	if len(p.pos) > 0 {
		switch p.pos[0] {
		case "allow", "remove", "clients":
			return runEnvironmentAccess(p.pos, p, os.Geteuid())
		}
	}
	if _, ok := p.vals["code"]; ok {
		return errors.New("--code works only with environment allow")
	}
	if len(p.pos) > 1 {
		return errors.New("usage: fastconnect environment [INVITE] [--allow-ports 22,3000] [--enroll-only] [--state DIR]")
	}
	if p.bools["enroll-only"] && len(p.pos) != 1 {
		return errors.New("--enroll-only needs an invite")
	}
	rawPorts, portsGiven := p.vals["allow-ports"]
	if portsGiven && rawPorts == "" {
		return errors.New("--allow-ports needs comma-separated ports from 1 to 65535")
	}
	allowedPorts, err := parseAllowPorts(rawPorts)
	if err != nil {
		return err
	}
	dir, err := stateDir("environment", p.vals["state"])
	if err != nil {
		return err
	}
	cfgPath := filepath.Join(dir, configFileName)
	var cfg savedConfig
	if len(p.pos) == 1 {
		inv, err := invite.Parse(p.pos[0])
		if err != nil {
			return err
		}
		if inv.Kind != invite.KindEnvironment {
			return errors.New("that is a client invite; run fastconnect login '<invite>' on the device instead")
		}
		if _, exists, err := fsutil.ReadFile(cfgPath); err != nil {
			return err
		} else if exists {
			return fmt.Errorf("state dir %s already has an environment; refusing to enroll it again", dir)
		}
		id, err := identity.LoadOrCreate(dir, "fastconnect-environment:"+inv.Name)
		if err != nil {
			return err
		}
		token, err := enroll(context.Background(), inv.Hub, invite.KindEnvironment, inv.Name, inv.Code, id.Fingerprint)
		if err != nil {
			return fmt.Errorf("environment enrollment refused: %w", err)
		}
		cfg = savedConfig{Hub: inv.Hub, Name: inv.Name, Token: token}
		if err := saveConfig(cfgPath, cfg); err != nil {
			return err
		}
		fmt.Printf("enrolled environment %q on %s\n", cfg.Name, cfg.Hub)
		if p.bools["enroll-only"] {
			return nil
		}
	} else {
		cfg, err = loadConfig(cfgPath)
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("no environment config in %s; enroll first with: fastconnect environment '<invite>'", dir)
		}
		if err != nil {
			return err
		}
	}
	id, err := identity.Load(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("environment identity is missing from %s", dir)
		}
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return runEnvironmentLoop(ctx, &environmentAgent{
		cfg:          cfg,
		id:           id,
		dir:          dir,
		allowedPorts: allowedPorts,
		logger:       log.New(os.Stderr, "fastconnect environment: ", log.LstdFlags),
	})
}

func runEnvironmentAccess(pos []string, p *parsedFlags, euid int) error {
	if err := checkEnvironmentAccessUser(euid); err != nil {
		return err
	}
	if p.bools["enroll-only"] {
		return errors.New("--enroll-only works only with an environment invite")
	}
	if _, ok := p.vals["allow-ports"]; ok {
		return errors.New("--allow-ports works only when the environment service starts")
	}
	code, hasCode := p.vals["code"]
	if hasCode && pos[0] != "allow" {
		return errors.New("--code works only with environment allow")
	}
	dir, err := stateDir("environment", p.vals["state"])
	if err != nil {
		return err
	}
	switch pos[0] {
	case "allow":
		if hasCode {
			if len(pos) != 1 {
				return errors.New("use either --code CODE or FINGERPRINT with environment allow, not both")
			}
			if !validPairingCode(code) {
				return errors.New("--code must be exactly six digits (000000 to 999999)")
			}
			fp, added, err := allowPendingCode(dir, code, time.Now())
			if err != nil {
				return err
			}
			if added {
				fmt.Printf("allowed %s\n", fp)
			} else {
				fmt.Printf("already allowed %s\n", fp)
			}
			return nil
		}
		if len(pos) != 2 {
			return errors.New("usage: fastconnect environment allow FINGERPRINT [--state DIR] or fastconnect environment allow --code CODE [--state DIR]")
		}
		fp := pos[1]
		added, err := addAllowedClient(dir, fp)
		if err != nil {
			return err
		}
		// Sequential locks: addAllowedClient has already released its lock.
		if _, err := removePendingClient(dir, fp); err != nil {
			fmt.Fprintf(os.Stderr, "fastconnect: warning: allowed-clients updated, but pending record for %s could not be cleared: %v\n", fp, err)
		}
		if added {
			fmt.Printf("allowed %s\n", fp)
		} else {
			fmt.Printf("already allowed %s\n", fp)
		}
		return nil
	case "remove":
		if len(pos) != 2 {
			return errors.New("usage: fastconnect environment remove FINGERPRINT [--state DIR]")
		}
		fp := pos[1]
		removed, err := removeAllowedClient(dir, fp)
		if err != nil {
			return err
		}
		if removed {
			fmt.Printf("removed %s\n", fp)
		} else {
			fmt.Printf("not allowed %s\n", fp)
		}
		return nil
	case "clients":
		if len(pos) != 1 {
			return errors.New("usage: fastconnect environment clients [--state DIR]")
		}
		clients, err := readAllowedClients(dir)
		if err != nil {
			return err
		}
		if len(clients) == 0 {
			fmt.Println("no allowed clients")
			return nil
		}
		list := make([]string, 0, len(clients))
		for fp := range clients {
			list = append(list, fp)
		}
		sort.Strings(list)
		for _, fp := range list {
			fmt.Println(fp)
		}
		return nil
	}
	return nil
}

// jitter returns a random wait in [d/2, d].
func jitter(d time.Duration) time.Duration {
	half := d / 2
	if half <= 0 {
		return d
	}
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

type environmentAgent struct {
	cfg          savedConfig
	id           *identity.Identity
	dir          string
	allowedPorts map[int]bool
	logger       *log.Logger
}

func runEnvironmentLoop(ctx context.Context, a *environmentAgent) error {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		connected, err := a.control(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if connected {
			backoff = time.Second
		}
		wait := jitter(backoff)
		a.logger.Printf("control connection ended (%v); reconnecting in %s", err, wait.Round(10*time.Millisecond))
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
		}
		backoff *= 2
		if backoff > 30*time.Second {
			backoff = 30 * time.Second
		}
	}
}

// control holds one control connection and starts a data session for each dial
// command. It reports whether the WebSocket upgrade succeeded.
func (a *environmentAgent) control(root context.Context) (bool, error) {
	ws, err := tunnel.DialWS(root, a.cfg.Hub, "/v1/environment/control", a.cfg.Token)
	if err != nil {
		return false, err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(4096)
	a.logger.Printf("connected to %s as environment %q", a.cfg.Hub, a.cfg.Name)
	hbCtx, stopHB := context.WithCancel(root)
	defer stopHB()
	go tunnel.KeepAlive(hbCtx, ws, tunnel.HeartbeatInterval, tunnel.HeartbeatTimeout)
	for {
		typ, data, err := ws.Read(root)
		if err != nil {
			return true, err
		}
		if typ != websocket.MessageText {
			return true, errors.New("control connection sent a non-text message")
		}
		var msg struct {
			Type    string `json:"type"`
			Session string `json:"session"`
			Port    int    `json:"port"`
		}
		if err := json.Unmarshal(data, &msg); err != nil {
			return true, errors.New("control connection sent malformed JSON")
		}
		if msg.Type != "dial" {
			continue
		}
		if !validSessionID(msg.Session) || msg.Port < 1 || msg.Port > 65535 {
			a.logger.Printf("ignoring dial command with invalid session or port")
			continue
		}
		go a.dial(root, msg.Session, msg.Port)
	}
}

func validSessionID(id string) bool {
	if len(id) < 16 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

func (a *environmentAgent) dial(ctx context.Context, session string, port int) {
	ws, err := tunnel.DialWS(ctx, a.cfg.Hub, "/v1/environment/data?session="+url.QueryEscape(session), a.cfg.Token)
	if err != nil {
		a.logger.Printf("data session port %d: %v", port, err)
		return
	}
	defer ws.CloseNow()
	hbCtx, stopHB := context.WithCancel(ctx)
	defer stopHB()
	var backpressure tunnel.Backpressure
	go tunnel.KeepAliveData(hbCtx, ws, tunnel.HeartbeatInterval, tunnel.HeartbeatTimeout, backpressure.Active)

	raw := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	tlsConn := tls.Server(raw, a.id.ServerConfig())
	hctx, cancel := context.WithTimeout(ctx, tunnel.HandshakeTimeout)
	err = tlsConn.HandshakeContext(hctx)
	cancel()
	if err != nil {
		a.logger.Printf("data session port %d: inner TLS handshake failed: %v", port, err)
		ws.CloseNow()
		return
	}
	state := tlsConn.ConnectionState()
	fingerprint, err := identity.PeerFingerprint(&state)
	if err != nil {
		a.logger.Printf("data session port %d: cannot identify client: %v", port, err)
		ws.CloseNow()
		return
	}
	allowed, err := readAllowedClients(a.dir)
	status := innerReady
	if err != nil {
		a.logger.Printf("data session port %d: refused client fingerprint %s: %v", port, fingerprint, err)
		status = innerDenyFingerprint
	} else if !allowed[fingerprint] {
		status = innerDenyFingerprint
		code, codeErr := identity.PairingCode(a.id.Fingerprint, fingerprint)
		if codeErr != nil {
			a.logger.Printf("data session port %d: refused client fingerprint %s: not in local allowlist", port, fingerprint)
		} else if pendErr := recordPendingClient(a.dir, fingerprint, time.Now()); pendErr != nil {
			a.logger.Printf("data session port %d: refused client fingerprint %s: not in local allowlist; pairing code %s cannot be approved (pending record not saved: %v)", port, fingerprint, code, pendErr)
		} else {
			a.logger.Printf("data session port %d: refused client fingerprint %s: not in local allowlist; pairing code %s (valid 10 minutes), run fastconnect environment allow --code %s as the normal service user without sudo", port, fingerprint, code, code)
		}
	} else if a.allowedPorts != nil && !a.allowedPorts[port] {
		a.logger.Printf("data session port %d: refused allowed client fingerprint %s: port not in --allow-ports", port, fingerprint)
		status = innerDenyPort
	}
	if status != innerReady {
		_ = sendInnerStatus(tlsConn, status)
		tlsConn.Close()
		return
	}
	if err := sendInnerStatus(tlsConn, innerReady); err != nil {
		a.logger.Printf("data session port %d: cannot answer client: %v", port, err)
		ws.CloseNow()
		return
	}

	// Only loopback on the environment is ever a target.
	target, err := dialTarget(ctx, port)
	if err != nil {
		a.logger.Printf("data session port %d: target unavailable: %v", port, err)
		ws.CloseNow()
		return
	}
	tunnel.RelayWithBackpressure(tlsConn, target, &backpressure)
}

// dialTarget tries IPv4 loopback first and then IPv6 loopback. Both addresses are
// fixed literals, so a dial command or hub cannot choose another host.
func dialTarget(ctx context.Context, port int) (net.Conn, error) {
	d := &net.Dialer{Timeout: 5 * time.Second}
	portText := strconv.Itoa(port)
	conn, err4 := d.DialContext(ctx, "tcp4", net.JoinHostPort("127.0.0.1", portText))
	if err4 == nil {
		return conn, nil
	}
	conn, err6 := d.DialContext(ctx, "tcp6", net.JoinHostPort("::1", portText))
	if err6 == nil {
		return conn, nil
	}
	return nil, fmt.Errorf("127.0.0.1: %v; ::1: %w", err4, err6)
}
