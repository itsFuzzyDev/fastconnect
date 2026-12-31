package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/itsFuzzyDev/fastconnect/internal/identity"
)

type fakeDataResult struct {
	status byte
	err    error
}

// fakeHubDial runs the real environment agent against a fake hub that uses its
// own random identity as the TLS client. It returns the status byte the agent
// sends on the inner TLS stream.
func fakeHubDial(t *testing.T, ctx context.Context, agent *environmentAgent, fakeID *identity.Identity, port int) fakeDataResult {
	t.Helper()
	result := make(chan fakeDataResult, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			result <- fakeDataResult{err: err}
			return
		}
		defer ws.CloseNow()
		raw := websocket.NetConn(ctx, ws, websocket.MessageBinary)
		tlsCfg, err := fakeID.ClientConfig(agent.id.Fingerprint)
		if err != nil {
			result <- fakeDataResult{err: err}
			return
		}
		tlsConn := tls.Client(raw, tlsCfg)
		hctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		if err := tlsConn.HandshakeContext(hctx); err != nil {
			result <- fakeDataResult{err: err}
			return
		}
		var status [1]byte
		_ = tlsConn.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(tlsConn, status[:]); err != nil {
			result <- fakeDataResult{err: err}
			return
		}
		result <- fakeDataResult{status: status[0]}
	}))
	defer srv.Close()

	oldHub := agent.cfg.Hub
	agent.cfg.Hub = srv.URL
	defer func() { agent.cfg.Hub = oldHub }()
	done := make(chan struct{})
	go func() {
		agent.dial(ctx, "session-0123456789abcdef", port)
		close(done)
	}()
	var got fakeDataResult
	select {
	case got = <-result:
	case <-time.After(5 * time.Second):
		t.Fatal("fake hub did not get a session status")
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("environment dial did not return")
	}
	return got
}

func assertNoTargetDial(t *testing.T, ln net.Listener) {
	t.Helper()
	tcpLn := ln.(*net.TCPListener)
	_ = tcpLn.SetDeadline(time.Now().Add(75 * time.Millisecond))
	conn, err := tcpLn.Accept()
	if err == nil {
		conn.Close()
		t.Fatal("environment dialed the target for a refused client or port")
	}
	if netErr, ok := err.(net.Error); !ok || !netErr.Timeout() {
		t.Fatalf("target accept: %v", err)
	}
}

func TestEnvironmentAllowlistAndPortsControlNewSessions(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	envDir := t.TempDir()
	envID, err := identity.LoadOrCreate(envDir, "fastconnect-environment:dev")
	if err != nil {
		t.Fatal(err)
	}
	fakeID, err := identity.LoadOrCreate(t.TempDir(), "fastconnect-client:fake-hub")
	if err != nil {
		t.Fatal(err)
	}
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	port := target.Addr().(*net.TCPAddr).Port
	otherPort := port + 1
	if otherPort > 65535 {
		otherPort = port - 1
	}
	var logs bytes.Buffer
	agent := &environmentAgent{
		cfg:    savedConfig{Hub: "http://127.0.0.1:1", Name: "dev", Token: "test-token"},
		id:     envID,
		dir:    envDir,
		logger: log.New(&logs, "", 0),
	}

	// No file means no allowed clients.
	if got := fakeHubDial(t, ctx, agent, fakeID, port); got.err != nil || got.status != innerDenyFingerprint {
		t.Fatalf("default deny: status=%v err=%v, want fingerprint refusal", got.status, got.err)
	}
	assertNoTargetDial(t, target)
	if !strings.Contains(logs.String(), fakeID.Fingerprint) {
		t.Fatalf("refusal log did not include the refused fingerprint: %q", logs.String())
	}

	// Adding the fingerprint applies to a new session without a restart.
	if added, err := addAllowedClient(envDir, fakeID.Fingerprint); err != nil || !added {
		t.Fatalf("add allowed client: added=%v err=%v", added, err)
	}
	agent.allowedPorts = map[int]bool{otherPort: true}
	logs.Reset()
	if got := fakeHubDial(t, ctx, agent, fakeID, port); got.err != nil || got.status != innerDenyPort {
		t.Fatalf("disallowed port: status=%v err=%v, want port refusal", got.status, got.err)
	}
	assertNoTargetDial(t, target)

	// Removing the fingerprint takes effect for the next session too.
	if removed, err := removeAllowedClient(envDir, fakeID.Fingerprint); err != nil || !removed {
		t.Fatalf("remove allowed client: removed=%v err=%v", removed, err)
	}
	agent.allowedPorts = nil
	if got := fakeHubDial(t, ctx, agent, fakeID, port); got.err != nil || got.status != innerDenyFingerprint {
		t.Fatalf("after removal: status=%v err=%v, want fingerprint refusal", got.status, got.err)
	}
	assertNoTargetDial(t, target)

	// An allowed client can reach the target after a live allowlist change.
	if _, err := addAllowedClient(envDir, fakeID.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if got := fakeHubDial(t, ctx, agent, fakeID, port); got.err != nil || got.status != innerReady {
		t.Fatalf("allowed client: status=%v err=%v, want ready", got.status, got.err)
	}
	_ = target.(*net.TCPListener).SetDeadline(time.Now().Add(2 * time.Second))
	conn, err := target.Accept()
	if err != nil {
		t.Fatalf("allowed client did not reach target: %v", err)
	}
	conn.Close()
}

func TestEnvironmentAllowlistStorage(t *testing.T) {
	dir := t.TempDir()
	fp1 := strings.Repeat("0a", 32)
	fp2 := strings.Repeat("b3", 32)
	clients, err := readAllowedClients(dir)
	if err != nil || len(clients) != 0 {
		t.Fatalf("missing allowlist: %v len=%d, want empty and no error", err, len(clients))
	}
	if added, err := addAllowedClient(dir, fp1); err != nil || !added {
		t.Fatalf("add first: added=%v err=%v", added, err)
	}
	if added, err := addAllowedClient(dir, fp1); err != nil || added {
		t.Fatalf("repeat add: added=%v err=%v, want no change", added, err)
	}
	if added, err := addAllowedClient(dir, fp2); err != nil || !added {
		t.Fatalf("add second: added=%v err=%v", added, err)
	}
	info, err := os.Stat(filepath.Join(dir, allowedClientsFileName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("allowlist mode = %o, want 600", info.Mode().Perm())
	}
	clients, err = readAllowedClients(dir)
	if err != nil || len(clients) != 2 || !clients[fp1] || !clients[fp2] {
		t.Fatalf("stored clients = %v err=%v", clients, err)
	}
	if removed, err := removeAllowedClient(dir, fp1); err != nil || !removed {
		t.Fatalf("remove first: removed=%v err=%v", removed, err)
	}
	if removed, err := removeAllowedClient(dir, fp1); err != nil || removed {
		t.Fatalf("repeat remove: removed=%v err=%v, want no change", removed, err)
	}
	clients, err = readAllowedClients(dir)
	if err != nil || len(clients) != 1 || !clients[fp2] {
		t.Fatalf("clients after remove = %v err=%v", clients, err)
	}
	for _, bad := range []string{"", "abc", strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		if _, err := addAllowedClient(dir, bad); err == nil {
			t.Errorf("add accepted invalid fingerprint %q", bad)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, allowedClientsFileName), []byte(`{"clients":["bad"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := readAllowedClients(dir); err == nil {
		t.Fatal("readAllowedClients accepted an invalid stored fingerprint")
	}
}

func TestParseAllowPorts(t *testing.T) {
	ports, err := parseAllowPorts("22, 3000,22")
	if err != nil || len(ports) != 2 || !ports[22] || !ports[3000] {
		t.Fatalf("parseAllowPorts(22, 3000,22) = %v err=%v", ports, err)
	}
	all, err := parseAllowPorts("")
	if err != nil || all != nil {
		t.Fatalf("empty allow list = %v err=%v, want nil for all ports", all, err)
	}
	for _, bad := range []string{"0", "65536", "22,", ",22", "22,,80", "ssh", "022", "-1"} {
		if _, err := parseAllowPorts(bad); err == nil {
			t.Errorf("parseAllowPorts(%q) succeeded, want error", bad)
		}
	}
}
