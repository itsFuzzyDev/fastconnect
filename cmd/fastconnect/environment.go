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
	p, err := parseFlags(args, []string{"state"}, []string{"enroll-only"})
	if err != nil {
		return err
	}
	if len(p.pos) > 1 {
		return errors.New("usage: fastconnect environment [INVITE] [--enroll-only] [--state DIR]")
	}
	if p.bools["enroll-only"] && len(p.pos) != 1 {
		return errors.New("--enroll-only needs an invite")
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
	return runEnvironmentLoop(ctx, cfg, id, log.New(os.Stderr, "fastconnect environment: ", log.LstdFlags))
}

// jitter returns a random wait in [d/2, d].
func jitter(d time.Duration) time.Duration {
	half := d / 2
	if half <= 0 {
		return d
	}
	return half + time.Duration(rand.Int64N(int64(half)+1))
}

func runEnvironmentLoop(ctx context.Context, cfg savedConfig, id *identity.Identity, logger *log.Logger) error {
	backoff := time.Second
	for {
		if ctx.Err() != nil {
			return nil
		}
		connected, err := runEnvironmentControl(ctx, cfg, id, logger)
		if ctx.Err() != nil {
			return nil
		}
		if connected {
			backoff = time.Second
		}
		wait := jitter(backoff)
		logger.Printf("control connection ended (%v); reconnecting in %s", err, wait.Round(10*time.Millisecond))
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

// runEnvironmentControl holds one control connection and starts a data session for
// each dial command. It reports whether the WebSocket upgrade succeeded.
func runEnvironmentControl(root context.Context, cfg savedConfig, id *identity.Identity, logger *log.Logger) (bool, error) {
	ws, err := tunnel.DialWS(root, cfg.Hub, "/v1/environment/control", cfg.Token)
	if err != nil {
		return false, err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(4096)
	logger.Printf("connected to %s as environment %q", cfg.Hub, cfg.Name)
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
			logger.Printf("ignoring dial command with invalid session or port")
			continue
		}
		go handleEnvironmentDial(root, cfg, id, msg.Session, msg.Port, logger)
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

func handleEnvironmentDial(ctx context.Context, cfg savedConfig, id *identity.Identity, session string, port int, logger *log.Logger) {
	ws, err := tunnel.DialWS(ctx, cfg.Hub, "/v1/environment/data?session="+url.QueryEscape(session), cfg.Token)
	if err != nil {
		logger.Printf("data session port %d: %v", port, err)
		return
	}
	defer ws.CloseNow()
	hbCtx, stopHB := context.WithCancel(ctx)
	defer stopHB()
	var backpressure tunnel.Backpressure
	go tunnel.KeepAliveData(hbCtx, ws, tunnel.HeartbeatInterval, tunnel.HeartbeatTimeout, backpressure.Active)

	raw := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	tlsConn := tls.Server(raw, id.ServerConfig())
	hctx, cancel := context.WithTimeout(ctx, tunnel.HandshakeTimeout)
	err = tlsConn.HandshakeContext(hctx)
	cancel()
	if err != nil {
		logger.Printf("data session port %d: inner TLS handshake failed: %v", port, err)
		ws.CloseNow()
		return
	}

	// Only loopback on the environment is ever a target.
	target, err := (&net.Dialer{Timeout: 5 * time.Second}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		logger.Printf("data session port %d: target unavailable: %v", port, err)
		ws.CloseNow()
		return
	}
	tunnel.RelayWithBackpressure(tlsConn, target, &backpressure)
}
