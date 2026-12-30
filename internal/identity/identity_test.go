package identity

import (
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func handshake(t *testing.T, serverID, clientID *Identity, pin string) (clientErr, serverErr error, serverFP string) {
	t.Helper()
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	deadline := time.Now().Add(3 * time.Second)
	_ = a.SetDeadline(deadline)
	_ = b.SetDeadline(deadline)

	clientCfg, err := clientID.ClientConfig(pin)
	if err != nil {
		t.Fatalf("client config: %v", err)
	}
	clientConn := tls.Client(a, clientCfg)
	serverConn := tls.Server(b, serverID.ServerConfig())

	done := make(chan error, 1)
	go func() {
		err := serverConn.Handshake()
		if err == nil {
			state := serverConn.ConnectionState()
			serverFP, err = PeerFingerprint(&state)
		}
		done <- err
	}()
	clientErr = clientConn.Handshake()
	if clientErr != nil {
		// Break the synchronous pipe so the server side sees the abort now.
		a.Close()
	}
	serverErr = <-done
	return clientErr, serverErr, serverFP
}

func TestPinnedHandshakeSucceedsAndIdentifiesClient(t *testing.T) {
	server, err := generate("fastconnect-environment:test")
	if err != nil {
		t.Fatal(err)
	}
	client, err := generate("fastconnect-client:test")
	if err != nil {
		t.Fatal(err)
	}
	cerr, serr, gotClient := handshake(t, server, client, server.Fingerprint)
	if cerr != nil || serr != nil {
		t.Fatalf("client=%v server=%v", cerr, serr)
	}
	if gotClient != client.Fingerprint {
		t.Fatalf("server saw client %s, want %s", gotClient, client.Fingerprint)
	}
}

func TestPinMismatchIsRejected(t *testing.T) {
	server, _ := generate("fastconnect-environment:test")
	other, _ := generate("fastconnect-environment:other")
	client, _ := generate("fastconnect-client:test")
	cerr, serr, _ := handshake(t, server, client, other.Fingerprint)
	if cerr == nil {
		t.Fatal("client accepted a server with the wrong fingerprint")
	}
	var mismatch *PinMismatchError
	if !errors.As(cerr, &mismatch) {
		t.Fatalf("client error %v is not PinMismatchError", cerr)
	}
	if mismatch.Got != server.Fingerprint || mismatch.Want != other.Fingerprint {
		t.Fatalf("mismatch details: %+v", mismatch)
	}
	if serr == nil {
		t.Fatal("server handshake reported success after client rejected the certificate")
	}
}

func TestHandshakeRequiresAClientCertificate(t *testing.T) {
	server, _ := generate("fastconnect-environment:test")
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	_ = a.SetDeadline(time.Now().Add(3 * time.Second))
	_ = b.SetDeadline(time.Now().Add(3 * time.Second))
	cfg, err := (&Identity{Cert: server.Cert}).ClientConfig(server.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	// A client config with no certificates of its own.
	cfg.Certificates = nil
	clientConn := tls.Client(a, cfg)
	serverConn := tls.Server(b, server.ServerConfig())
	done := make(chan error, 1)
	go func() { done <- serverConn.Handshake() }()
	cerr := clientConn.Handshake()
	a.Close()
	serr := <-done
	if serr == nil {
		t.Fatalf("server accepted a client without a certificate (client error: %v)", cerr)
	}
}

func isHybridPQCurve(id tls.CurveID) bool {
	switch id {
	case tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024:
		return true
	}
	return false
}

func TestInnerTLSNegotiatesHybridPostQuantumKeyExchange(t *testing.T) {
	server, err := generate("fastconnect-environment:test")
	if err != nil {
		t.Fatal(err)
	}
	client, err := generate("fastconnect-client:test")
	if err != nil {
		t.Fatal(err)
	}
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	_ = a.SetDeadline(time.Now().Add(3 * time.Second))
	_ = b.SetDeadline(time.Now().Add(3 * time.Second))
	cfg, err := client.ClientConfig(server.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	cc := tls.Client(a, cfg)
	sc := tls.Server(b, server.ServerConfig())
	done := make(chan error, 1)
	go func() { done <- sc.Handshake() }()
	if err := cc.Handshake(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	for name, state := range map[string]tls.ConnectionState{"client": cc.ConnectionState(), "server": sc.ConnectionState()} {
		if state.Version != tls.VersionTLS13 {
			t.Fatalf("%s negotiated TLS version %x", name, state.Version)
		}
		if !isHybridPQCurve(state.CurveID) {
			t.Fatalf("%s negotiated key exchange %v, want a hybrid ML-KEM group", name, state.CurveID)
		}
		t.Logf("%s negotiated key exchange %v with %s", name, state.CurveID, tls.CipherSuiteName(state.CipherSuite))
	}
}

func TestTLSVersionIs13(t *testing.T) {
	server, _ := generate("fastconnect-environment:test")
	client, _ := generate("fastconnect-client:test")
	a, b := net.Pipe()
	defer a.Close()
	defer b.Close()
	_ = a.SetDeadline(time.Now().Add(3 * time.Second))
	_ = b.SetDeadline(time.Now().Add(3 * time.Second))
	cfg, err := client.ClientConfig(server.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	cc := tls.Client(a, cfg)
	sc := tls.Server(b, server.ServerConfig())
	done := make(chan error, 1)
	go func() { done <- sc.Handshake() }()
	if err := cc.Handshake(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if v := cc.ConnectionState().Version; v != tls.VersionTLS13 {
		t.Fatalf("client negotiated TLS version %x", v)
	}
	if v := sc.ConnectionState().Version; v != tls.VersionTLS13 {
		t.Fatalf("server negotiated TLS version %x", v)
	}
}

func TestIdentityPersistsWithPrivatePermissions(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "client")
	id, err := LoadOrCreate(dir, "fastconnect-client:test")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, FileName)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("identity mode %o, want 600", info.Mode().Perm())
	}
	loaded, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Fingerprint != id.Fingerprint {
		t.Fatalf("fingerprint changed after reload")
	}
	again, err := LoadOrCreate(dir, "fastconnect-client:test")
	if err != nil {
		t.Fatal(err)
	}
	if again.Fingerprint != id.Fingerprint {
		t.Fatalf("LoadOrCreate replaced an existing identity")
	}
	if _, err := Load(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing identity: got %v", err)
	}
}

func TestFingerprintValidation(t *testing.T) {
	id, _ := generate("fastconnect-client:test")
	if !ValidFingerprint(id.Fingerprint) {
		t.Fatalf("generated fingerprint rejected: %s", id.Fingerprint)
	}
	for _, bad := range []string{"", "abc", id.Fingerprint + "0", "ABCDEF" + id.Fingerprint[6:]} {
		if ValidFingerprint(bad) {
			t.Fatalf("accepted bad fingerprint %q", bad)
		}
	}
}
