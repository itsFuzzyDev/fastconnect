package identity

import (
	"crypto/tls"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const testSHA256ABC = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"

func mustGenerate(t *testing.T, label string) *Identity {
	t.Helper()
	id, err := generate(label)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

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
	server := mustGenerate(t, "fastconnect-environment:test")
	client := mustGenerate(t, "fastconnect-client:test")
	cerr, serr, gotClient := handshake(t, server, client, server.Fingerprint)
	if cerr != nil || serr != nil {
		t.Fatalf("client=%v server=%v", cerr, serr)
	}
	if gotClient != client.Fingerprint {
		t.Fatalf("server saw client %s, want %s", gotClient, client.Fingerprint)
	}
}

func TestPinMismatchIsRejected(t *testing.T) {
	server := mustGenerate(t, "fastconnect-environment:test")
	other := mustGenerate(t, "fastconnect-environment:other")
	client := mustGenerate(t, "fastconnect-client:test")
	if server.Fingerprint == other.Fingerprint {
		t.Fatal("two generated identities have the same fingerprint")
	}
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
	server := mustGenerate(t, "fastconnect-environment:test")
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
	server := mustGenerate(t, "fastconnect-environment:test")
	client := mustGenerate(t, "fastconnect-client:test")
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
	server := mustGenerate(t, "fastconnect-environment:test")
	client := mustGenerate(t, "fastconnect-client:test")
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

func TestFingerprintMatchesPublishedSHA256Vector(t *testing.T) {
	if got := Fingerprint([]byte("abc")); got != testSHA256ABC {
		t.Fatalf("Fingerprint(abc) = %s, want SHA-256 test vector %s", got, testSHA256ABC)
	}
}

func TestFingerprintValidation(t *testing.T) {
	valid := []string{
		testSHA256ABC,
		strings.Repeat("0", 64),
		strings.Repeat("ab", 32),
		strings.Repeat("f", 64),
	}
	for _, fp := range valid {
		if !ValidFingerprint(fp) {
			t.Errorf("ValidFingerprint(%q) = false, want true", fp)
		}
	}
	bad := map[string]string{
		"empty":         "",
		"short":         strings.Repeat("a", 63),
		"long":          strings.Repeat("a", 65),
		"uppercase":     "AB" + strings.Repeat("0", 62),
		"non-hex":       "g" + strings.Repeat("0", 63),
		"leading space": " " + strings.Repeat("0", 63),
		"newline":       strings.Repeat("0", 63) + "\n",
	}
	for name, fp := range bad {
		if ValidFingerprint(fp) {
			t.Errorf("%s: ValidFingerprint(%q) = true, want false", name, fp)
		}
	}
}

func TestClientConfigRejectsInvalidPin(t *testing.T) {
	client := mustGenerate(t, "fastconnect-client:test")
	for _, pin := range []string{"", "abc", strings.Repeat("A", 64), strings.Repeat("z", 64)} {
		if _, err := client.ClientConfig(pin); err == nil {
			t.Errorf("ClientConfig(%q) succeeded, want error", pin)
		}
	}
	if _, err := client.ClientConfig(testSHA256ABC); err != nil {
		t.Fatalf("ClientConfig rejected a valid fingerprint: %v", err)
	}
}
