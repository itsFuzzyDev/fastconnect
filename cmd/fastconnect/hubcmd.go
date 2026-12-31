package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/itsFuzzyDev/fastconnect/internal/hub"
	"github.com/itsFuzzyDev/fastconnect/internal/identity"
	"github.com/itsFuzzyDev/fastconnect/internal/tunnel"
)

func isLoopbackListen(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil || host == "" {
		return false
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func runHub(args []string) error {
	p, err := parseFlags(args, []string{"listen", "tls-cert", "tls-key", "state", "admin-token"}, []string{"insecure"})
	if err != nil {
		return err
	}
	if len(p.pos) != 0 {
		return errors.New("hub takes no positional arguments")
	}
	listen := p.vals["listen"]
	if listen == "" {
		listen = ":8787"
	}
	cert, key := p.vals["tls-cert"], p.vals["tls-key"]
	if (cert == "") != (key == "") {
		return errors.New("--tls-cert and --tls-key must be given together")
	}
	if _, _, err := net.SplitHostPort(listen); err != nil {
		return fmt.Errorf("invalid --listen address %q: %w", listen, err)
	}
	useTLS := cert != ""
	if useTLS {
		if _, err := tls.LoadX509KeyPair(cert, key); err != nil {
			return fmt.Errorf("cannot load TLS certificate: %w", err)
		}
	}
	if !useTLS && !p.bools["insecure"] && !isLoopbackListen(listen) {
		return fmt.Errorf("refusing to listen on non-loopback address %q without TLS: pass --tls-cert and --tls-key, or --insecure if a TLS proxy (Caddy, nginx) terminates TLS in front of this listener", listen)
	}
	dir, err := stateDir("hub", p.vals["state"])
	if err != nil {
		return err
	}

	lc := net.ListenConfig{KeepAliveConfig: tunnel.TCPKeepAliveConfig(), Control: tunnel.TCPControl}
	ln, err := lc.Listen(context.Background(), "tcp", listen)
	if err != nil {
		return fmt.Errorf("listen %s: %w", listen, err)
	}
	defer ln.Close()

	adminToken := p.vals["admin-token"]
	if adminToken == "" {
		adminToken = os.Getenv("FASTCONNECT_HUB_ADMIN_TOKEN")
	}
	logger := log.New(os.Stderr, "", log.LstdFlags)
	h, generated, err := hub.Open(hub.Options{StateDir: dir, AdminToken: adminToken, Logger: logger})
	if err != nil {
		return err
	}
	defer h.Close()
	if generated != "" {
		fmt.Fprintln(os.Stdout, "No admin token is stored yet, so one was generated. Save it now; it will not be shown again:")
		fmt.Fprintln(os.Stdout, generated)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		h.Close()
	}()

	srv := &http.Server{
		Handler:           h.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    1 << 16,
		TLSConfig: &tls.Config{
			MinVersion:       tls.VersionTLS13,
			CurvePreferences: identity.PQCurvePreferences(),
		},
	}
	scheme := "http"
	if useTLS {
		scheme = "https"
	}
	logger.Printf("hub listening on %s://%s", scheme, ln.Addr())
	if p.bools["insecure"] && !useTLS && !isLoopbackListen(listen) {
		logger.Printf("WARNING: --insecure is set on a non-loopback listener; nothing is encrypted unless a TLS proxy sits in front")
	}
	errCh := make(chan error, 1)
	go func() {
		if useTLS {
			errCh <- srv.ServeTLS(ln, cert, key)
		} else {
			errCh <- srv.Serve(ln)
		}
	}()
	select {
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case <-ctx.Done():
		logger.Printf("hub shutting down")
		sctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		return nil
	}
}
