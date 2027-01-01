package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/itsFuzzyDev/fastconnect/internal/hub"
	"github.com/itsFuzzyDev/fastconnect/internal/identity"
	"github.com/itsFuzzyDev/fastconnect/internal/invite"
)

type lockedLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// independentPairingCode computes the documented formula directly from PROTOCOL.md.
func independentPairingCode(t *testing.T, envFP, devFP string) string {
	t.Helper()
	envRaw, err := hex.DecodeString(envFP)
	if err != nil {
		t.Fatal(err)
	}
	devRaw, err := hex.DecodeString(devFP)
	if err != nil {
		t.Fatal(err)
	}
	input := append([]byte("fastconnect-pairing-code-v1\x00"), envRaw...)
	input = append(input, devRaw...)
	sum := sha256.Sum256(input)
	return fmt.Sprintf("%06d", binary.BigEndian.Uint64(sum[:8])%1_000_000)
}

// readPendingJSON reads pending-clients.json without calling the code under test.
func readPendingJSON(t *testing.T, dir string) []map[string]any {
	t.Helper()
	path := filepath.Join(dir, pendingClientsFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Pending []map[string]any `json:"pending"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("pending-clients.json is not valid documented JSON: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("pending-clients.json mode = %v err=%v, want 0600", info, err)
	}
	return raw.Pending
}

// runAllowCode runs the real environment access command as a non-root user.
func runAllowCode(t *testing.T, dir string, extra ...string) (string, error) {
	t.Helper()
	args := append([]string{"allow"}, extra...)
	args = append(args, "--state", dir)
	p, err := parseFlags(args, []string{"state", "code"}, []string{"enroll-only"})
	if err != nil {
		return "", err
	}
	return captureStdout(t, func() error { return runEnvironmentAccess(p.pos, p, 1000) })
}

func wrongCodeFor(t *testing.T, code string) string {
	t.Helper()
	var n int
	if _, err := fmt.Sscanf(code, "%d", &n); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("%06d", (n+1)%1_000_000)
}

func mustInMemoryIdentity(t *testing.T) *identity.Identity {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "fastconnect-client:collision"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth, x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, priv)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &identity.Identity{
		Cert:        tls.Certificate{Certificate: [][]byte{der}, PrivateKey: priv, Leaf: leaf},
		Fingerprint: identity.Fingerprint(der),
	}
}

func mustDeviceID(t *testing.T) *identity.Identity {
	t.Helper()
	id, err := identity.LoadOrCreate(t.TempDir(), "fastconnect-client:test-device")
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestPairingRefusalRecordsPendingAndApprovesByCode(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	envDir := t.TempDir()
	envID, err := identity.LoadOrCreate(envDir, "fastconnect-environment:dev")
	if err != nil {
		t.Fatal(err)
	}
	devID := mustDeviceID(t)
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	port := target.Addr().(*net.TCPAddr).Port
	logs := &lockedLogBuffer{}
	agent := &environmentAgent{
		cfg:    savedConfig{Hub: "http://127.0.0.1:1", Name: "dev", Token: "test-token"},
		id:     envID,
		dir:    envDir,
		logger: log.New(logs, "", 0),
	}

	wantCode, err := identity.PairingCode(envID.Fingerprint, devID.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	if indep := independentPairingCode(t, envID.Fingerprint, devID.Fingerprint); indep != wantCode {
		t.Fatalf("PairingCode = %s, independent spec formula = %s", wantCode, indep)
	}

	// 1. Refusal writes one pending record and logs the six-digit code.
	if got := fakeHubDial(t, ctx, agent, devID, port); got.err != nil || got.status != innerDenyFingerprint {
		t.Fatalf("first refusal: status=%d err=%v", got.status, got.err)
	}
	assertNoTargetDial(t, target)
	rawPending := readPendingJSON(t, envDir)
	if len(rawPending) != 1 || rawPending[0]["fingerprint"] != devID.Fingerprint {
		t.Fatalf("pending entries after refusal = %v", rawPending)
	}
	if _, ok := rawPending[0]["refused_at"].(string); !ok {
		t.Fatalf("pending entry has no refused_at time: %v", rawPending[0])
	}
	if len(rawPending[0]) != 2 {
		t.Fatalf("pending entry stores extra fields: %v", rawPending[0])
	}
	for _, info := range []string{pendingClientsFileName, pendingClientsFileName + ".lock"} {
		fi, err := os.Stat(filepath.Join(envDir, info))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode err=%v fi=%v, want 0600", info, err, fi)
		}
	}
	envLog := logs.String()
	if !strings.Contains(envLog, "refused client fingerprint "+devID.Fingerprint) || !strings.Contains(envLog, "pairing code "+wantCode) {
		t.Fatalf("environment refusal log missing fingerprint or code %s: %q", wantCode, envLog)
	}

	// Reconnecting refreshes the timestamp without duplicates.
	firstTime := rawPending[0]["refused_at"].(string)
	if err := recordPendingClient(envDir, devID.Fingerprint, time.Now().Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	rawPending = readPendingJSON(t, envDir)
	if len(rawPending) != 1 || rawPending[0]["refused_at"] == firstTime {
		t.Fatalf("reconnect did not refresh single pending record: %v", rawPending)
	}

	// A wrong code is refused and never allows or dials the target.
	wrong := wrongCodeFor(t, wantCode)
	if _, err := runAllowCode(t, envDir, "--code", wrong); err == nil {
		t.Fatalf("wrong code %s succeeded", wrong)
	}
	clients, err := readAllowedClients(envDir)
	if err != nil || clients[devID.Fingerprint] {
		t.Fatalf("wrong code modified allowlist: %v err=%v", clients, err)
	}
	if got := fakeHubDial(t, ctx, agent, devID, port); got.err != nil || got.status != innerDenyFingerprint {
		t.Fatalf("after wrong code: status=%d err=%v, want refusal", got.status, got.err)
	}
	assertNoTargetDial(t, target)

	// Malformed codes and mixing forms are rejected.
	badArgs := [][]string{
		{"--code", "12345"},
		{"--code", "1234567"},
		{"--code", " 12345"},
		{"--code", "123456\n"},
		{"--code", "+12345"},
		{"--code", "abcdef"},
		{"--code", ""},
		{"--code", wantCode, devID.Fingerprint},
	}
	for _, extra := range badArgs {
		if _, err := runAllowCode(t, envDir, extra...); err == nil {
			t.Errorf("runAllowCode(%v) succeeded, want error", extra)
		}
	}
	p, err := parseFlags([]string{"remove", devID.Fingerprint, "--code", wantCode}, []string{"state", "code"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := runEnvironmentAccess(p.pos, p, 1000); err == nil {
		t.Error("--code with environment remove succeeded")
	}
	p, err = parseFlags([]string{"clients", "--code", wantCode}, []string{"state", "code"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := runEnvironmentAccess(p.pos, p, 1000); err == nil {
		t.Error("--code with environment clients succeeded")
	}
	if err := runEnvironment([]string{"--code", wantCode, "--state", envDir}); err == nil || !strings.Contains(err.Error(), "--code works only with environment allow") {
		t.Fatalf("agent start with --code error = %v", err)
	}

	// Correct code approves the exact fingerprint and removes its pending record.
	if os.Geteuid() != 0 {
		out, err := captureStdout(t, func() error {
			return run("environment", []string{"allow", "--code", wantCode, "--state", envDir})
		})
		if err != nil {
			t.Fatalf("CLI allow --code failed: %v", err)
		}
		if !strings.Contains(out, "allowed "+devID.Fingerprint) {
			t.Fatalf("CLI allow --code output = %q", out)
		}
	} else {
		out, err := runAllowCode(t, envDir, "--code", wantCode)
		if err != nil {
			t.Fatalf("allow --code failed: %v", err)
		}
		if !strings.Contains(out, "allowed "+devID.Fingerprint) {
			t.Fatalf("allow --code output = %q", out)
		}
	}
	clients, err = readAllowedClients(envDir)
	if err != nil || len(clients) != 1 || !clients[devID.Fingerprint] {
		t.Fatalf("allowlist after code approval = %v err=%v", clients, err)
	}
	if info, err := os.Stat(filepath.Join(envDir, allowedClientsFileName)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("allowed-clients.json mode err=%v, want 0600", err)
	}
	remaining, err := readPendingClients(envDir)
	if err != nil || len(remaining) != 0 {
		t.Fatalf("pending list after approval = %v err=%v, want empty", remaining, err)
	}

	// Repeating the same code approval after removal fails clearly and changes nothing.
	if _, err := runAllowCode(t, envDir, "--code", wantCode); err == nil {
		t.Fatal("second allow --code after pending removal succeeded, want clear no-pending error")
	}

	// The next session through the running agent reaches the target without restart.
	if got := fakeHubDial(t, ctx, agent, devID, port); got.err != nil || got.status != innerReady {
		t.Fatalf("after code approval: status=%d err=%v, want ready", got.status, got.err)
	}
	_ = target.(*net.TCPListener).SetDeadline(time.Now().Add(2 * time.Second))
	conn, err := target.Accept()
	if err != nil {
		t.Fatalf("allowed device did not reach target: %v", err)
	}
	conn.Close()

	// Existing full fingerprint allow and remove still work through the CLI.
	if os.Geteuid() != 0 {
		if err := run("environment", []string{"remove", devID.Fingerprint, "--state", envDir}); err != nil {
			t.Fatalf("CLI fingerprint remove failed: %v", err)
		}
	} else if err := runEnvironmentAccess([]string{"remove", devID.Fingerprint}, &parsedFlags{vals: map[string]string{"state": envDir}}, 1000); err != nil {
		t.Fatalf("fingerprint remove failed: %v", err)
	}
	if got := fakeHubDial(t, ctx, agent, devID, port); got.err != nil || got.status != innerDenyFingerprint {
		t.Fatalf("after fingerprint remove: status=%d, want refusal", got.status)
	}
	assertNoTargetDial(t, target)
	if os.Geteuid() != 0 {
		if err := run("environment", []string{"allow", devID.Fingerprint, "--state", envDir}); err != nil {
			t.Fatalf("CLI fingerprint allow failed: %v", err)
		}
	} else if err := runEnvironmentAccess([]string{"allow", devID.Fingerprint}, &parsedFlags{vals: map[string]string{"state": envDir}}, 1000); err != nil {
		t.Fatalf("fingerprint allow failed: %v", err)
	}
	if got := fakeHubDial(t, ctx, agent, devID, port); got.err != nil || got.status != innerReady {
		t.Fatalf("after fingerprint re-allow: status=%d, want ready", got.status)
	}
	_ = target.(*net.TCPListener).SetDeadline(time.Now().Add(2 * time.Second))
	conn, err = target.Accept()
	if err != nil {
		t.Fatalf("fingerprint-allowed device did not reach target: %v", err)
	}
	conn.Close()
}

func TestPairingCodeExpiredAmbiguousAndCorruptFailClosed(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	port := target.Addr().(*net.TCPAddr).Port

	t.Run("expired code refuses and never dials target", func(t *testing.T) {
		subEnvDir := t.TempDir()
		eid, err := identity.LoadOrCreate(subEnvDir, "fastconnect-environment:dev")
		if err != nil {
			t.Fatal(err)
		}
		devID := mustDeviceID(t)
		subAgent := &environmentAgent{id: eid, dir: subEnvDir, logger: log.New(io.Discard, "", 0), cfg: savedConfig{}}
		if got := fakeHubDial(t, ctx, subAgent, devID, port); got.status != innerDenyFingerprint {
			t.Fatalf("refusal status = %d", got.status)
		}
		// Age the pending record past the 10 minute window.
		old := time.Now().Add(-11 * time.Minute)
		if err := writePendingClients(subEnvDir, []pendingClient{{Fingerprint: devID.Fingerprint, RefusedAt: old}}); err != nil {
			t.Fatal(err)
		}
		code, err := identity.PairingCode(eid.Fingerprint, devID.Fingerprint)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := runAllowCode(t, subEnvDir, "--code", code); err == nil || !strings.Contains(err.Error(), "no unexpired pending device") {
			t.Fatalf("expired code error = %v", err)
		}
		if got := fakeHubDial(t, ctx, subAgent, devID, port); got.status != innerDenyFingerprint {
			t.Fatalf("expired code allowed session: status=%d", got.status)
		}
		assertNoTargetDial(t, target)

		// Exact boundary: 10 minutes old is expired, 10 minutes minus 1 second is valid.
		now := time.Now()
		if err := writePendingClients(subEnvDir, []pendingClient{{Fingerprint: devID.Fingerprint, RefusedAt: now.Add(-10 * time.Minute)}}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := allowPendingCode(subEnvDir, code, now); err == nil {
			t.Fatal("code aged exactly 10 minutes was accepted")
		}
		// Re-age to 9m59s before boundary approval since failed call left the file untouched.
		if err := writePendingClients(subEnvDir, []pendingClient{{Fingerprint: devID.Fingerprint, RefusedAt: now.Add(-10*time.Minute + time.Second)}}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := allowPendingCode(subEnvDir, code, now); err != nil {
			t.Fatalf("code aged 9m59s was refused: %v", err)
		}
	})

	t.Run("ambiguous code from two real mTLS refusals allows neither device", func(t *testing.T) {
		subEnvDir := t.TempDir()
		eid, err := identity.LoadOrCreate(subEnvDir, "fastconnect-environment:dev")
		if err != nil {
			t.Fatal(err)
		}
		subAgent := &environmentAgent{id: eid, dir: subEnvDir, logger: log.New(io.Discard, "", 0), cfg: savedConfig{}}

		// Generate real device certificates in memory until two share a pairing code.
		byCode := map[string]*identity.Identity{}
		var idA, idB *identity.Identity
		var collision string
		for i := 0; i < 20000; i++ {
			id := mustInMemoryIdentity(t)
			c, err := identity.PairingCode(eid.Fingerprint, id.Fingerprint)
			if err != nil {
				t.Fatal(err)
			}
			if prev, ok := byCode[c]; ok {
				idA, idB, collision = prev, id, c
				break
			}
			byCode[c] = id
		}
		if collision == "" {
			t.Fatal("no code collision found in 20000 generated certificates")
		}
		// Both devices hit the real agent and are refused, creating real pending entries.
		for _, devID := range []*identity.Identity{idA, idB} {
			if got := fakeHubDial(t, ctx, subAgent, devID, port); got.err != nil || got.status != innerDenyFingerprint {
				t.Fatalf("pre-approval refusal: status=%d err=%v", got.status, got.err)
			}
		}
		assertNoTargetDial(t, target)
		if pend := readPendingJSON(t, subEnvDir); len(pend) != 2 {
			t.Fatalf("expected 2 pending records for colliding devices, got %v", pend)
		}

		_, err = runAllowCode(t, subEnvDir, "--code", collision)
		if err == nil || !strings.Contains(err.Error(), "ambiguous") {
			t.Fatalf("ambiguous code error = %v, want ambiguous refusal", err)
		}
		clients, err := readAllowedClients(subEnvDir)
		if err != nil || len(clients) != 0 {
			t.Fatalf("ambiguous code modified allowlist: %v err=%v", clients, err)
		}
		if pend := readPendingJSON(t, subEnvDir); len(pend) != 2 {
			t.Fatalf("ambiguous refusal removed pending records: %v", pend)
		}
		// Neither colliding device reaches the target after the ambiguous approval attempt.
		for _, devID := range []*identity.Identity{idA, idB} {
			if got := fakeHubDial(t, ctx, subAgent, devID, port); got.err != nil || got.status != innerDenyFingerprint {
				t.Fatalf("post-ambiguous session was not refused: status=%d err=%v", got.status, got.err)
			}
			assertNoTargetDial(t, target)
		}
	})

	t.Run("corrupt pending state fails closed even after reconnect", func(t *testing.T) {
		devID := mustDeviceID(t)
		nowStr := time.Now().UTC().Format(time.RFC3339)
		fiveEntries := func(n int) string {
			parts := make([]string, n)
			for i := range parts {
				parts[i] = fmt.Sprintf(`{"fingerprint":"%064x","refused_at":%q}`, i+1, nowStr)
			}
			return `{"pending":[` + strings.Join(parts, ",") + `]}`
		}
		corruptPayloads := []string{
			`{"pending":[`,
			`not json`,
			`{"pending":[{"fingerprint":"bad","refused_at":` + fmt.Sprintf("%q", nowStr) + `}]}`,
			fmt.Sprintf(`{"pending":[{"fingerprint":%q,"refused_at":"0001-01-01T00:00:00Z"}]}`, devID.Fingerprint),
			fmt.Sprintf(`{"pending":[{"fingerprint":%q,"refused_at":%q},{"fingerprint":%q,"refused_at":%q}]}`, devID.Fingerprint, nowStr, devID.Fingerprint, nowStr),
			fiveEntries(maxPendingClients + 1),
		}
		for i, payload := range corruptPayloads {
			subEnvDir := t.TempDir()
			subEnvID, err := identity.LoadOrCreate(subEnvDir, "fastconnect-environment:dev")
			if err != nil {
				t.Fatal(err)
			}
			subAgent := &environmentAgent{id: subEnvID, dir: subEnvDir, logger: log.New(io.Discard, "", 0), cfg: savedConfig{}}
			code, err := identity.PairingCode(subEnvID.Fingerprint, devID.Fingerprint)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(subEnvDir, pendingClientsFileName), []byte(payload), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := runAllowCode(t, subEnvDir, "--code", code); err == nil {
				t.Fatalf("corrupt case %d: --code succeeded, want fail closed", i)
			}
			// A new refusal must not overwrite the corrupt file into a valid allow.
			if got := fakeHubDial(t, ctx, subAgent, devID, port); got.err != nil || got.status != innerDenyFingerprint {
				t.Fatalf("corrupt case %d: refusal session status=%d err=%v, want fingerprint denial", i, got.status, got.err)
			}
			if _, err := runAllowCode(t, subEnvDir, "--code", code); err == nil {
				t.Fatalf("corrupt case %d: --code succeeded after refusal reconnect", i)
			}
			clients, err := readAllowedClients(subEnvDir)
			if err != nil || len(clients) != 0 {
				t.Fatalf("corrupt case %d: allowlist changed: %v err=%v", i, clients, err)
			}
			assertNoTargetDial(t, target)
		}
	})

	t.Run("corrupt allowlist blocks code approval too", func(t *testing.T) {
		subEnvDir := t.TempDir()
		subEnvID, err := identity.LoadOrCreate(subEnvDir, "fastconnect-environment:dev")
		if err != nil {
			t.Fatal(err)
		}
		devID := mustDeviceID(t)
		if err := recordPendingClient(subEnvDir, devID.Fingerprint, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(subEnvDir, allowedClientsFileName), []byte(`{"clients":["bad"]}`), 0o600); err != nil {
			t.Fatal(err)
		}
		code, _ := identity.PairingCode(subEnvID.Fingerprint, devID.Fingerprint)
		if _, err := runAllowCode(t, subEnvDir, "--code", code); err == nil {
			t.Fatal("--code succeeded despite corrupt allowlist")
		}
	})
}

func TestPendingClientsBoundedAndConcurrent(t *testing.T) {
	dir := t.TempDir()
	base := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < maxPendingClients+20; i++ {
		fp := fmt.Sprintf("%064x", i+1)
		if err := recordPendingClient(dir, fp, base.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	entries, err := readPendingClients(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != maxPendingClients {
		t.Fatalf("pending entries = %d, want bounded at %d", len(entries), maxPendingClients)
	}
	if entries[0].Fingerprint != fmt.Sprintf("%064x", 21) || entries[len(entries)-1].Fingerprint != fmt.Sprintf("%064x", maxPendingClients+20) {
		t.Fatalf("pending list did not keep most recent entries: first=%s last=%s", entries[0].Fingerprint, entries[len(entries)-1].Fingerprint)
	}

	// Pre-existing wider permissions on the file are replaced with 0600.
	if err := os.Chmod(filepath.Join(dir, pendingClientsFileName), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := recordPendingClient(dir, fmt.Sprintf("%064x", 500), time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(filepath.Join(dir, pendingClientsFileName)); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("recordPendingClient left wide permissions: %v %v", info, err)
	}

	// Concurrent refusals and failed approvals never corrupt either file.
	if _, err := identity.LoadOrCreate(dir, "fastconnect-environment:dev"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for g := 0; g < 12; g++ {
		wg.Add(2)
		go func(g int) {
			defer wg.Done()
			fp := fmt.Sprintf("%064x", 1000+g)
			for j := 0; j < 10; j++ {
				_ = recordPendingClient(dir, fp, time.Now())
			}
		}(g)
		go func(g int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				_, _, _ = allowPendingCode(dir, fmt.Sprintf("%06d", (g*97+j)%1000000), time.Now())
			}
		}(g)
	}
	wg.Wait()
	if _, err := readPendingClients(dir); err != nil {
		t.Fatalf("pending file corrupt after concurrent writers: %v", err)
	}
	if _, err := readAllowedClients(dir); err != nil {
		t.Fatalf("allowlist corrupt after concurrent writers: %v", err)
	}
}

func TestEnvironmentAccessRootGuard(t *testing.T) {
	if err := checkEnvironmentAccessUser(0); err == nil || !strings.Contains(err.Error(), "normal user") || !strings.Contains(err.Error(), "sudo") {
		t.Fatalf("root guard error = %v, want normal user without sudo message", err)
	}
	if err := checkEnvironmentAccessUser(501); err != nil {
		t.Fatalf("non-root guard rejected euid 501: %v", err)
	}

	base := t.TempDir()
	for _, cmd := range []string{"allow", "remove", "clients"} {
		args := []string{cmd}
		if cmd != "clients" {
			args = append(args, strings.Repeat("ab", 32))
		}
		p, err := parseFlags(append(args, "--state", filepath.Join(base, "state")), []string{"state", "code"}, []string{"enroll-only"})
		if err != nil {
			t.Fatal(err)
		}
		err = runEnvironmentAccess(p.pos, p, 0)
		if err == nil || !strings.Contains(err.Error(), "without sudo") {
			t.Fatalf("runEnvironmentAccess %s as root: err=%v, want refusal", cmd, err)
		}
		if _, statErr := os.Stat(filepath.Join(base, "state")); !os.IsNotExist(statErr) {
			t.Fatalf("root run of %s touched state dir: %v", cmd, statErr)
		}
	}
}

// TestForwardClientPairingCodeEndToEnd runs a real hub, real environment loop and
// real forwardConn. It proves the client derives the same code from the pinned
// environment fingerprint and its own fingerprint, logs the exact allow command,
// saves no pin on refusal, and reaches the target after code approval.
func TestForwardClientPairingCodeEndToEnd(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	const adminToken = "test-admin-token-0123456789"
	h, _, err := hub.Open(hub.Options{StateDir: t.TempDir(), AdminToken: adminToken, Logger: log.New(io.Discard, "", 0)})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	hubSrv := httptest.NewServer(h.Handler())
	defer hubSrv.Close()

	envDir := t.TempDir()
	envID, err := identity.LoadOrCreate(envDir, "fastconnect-environment:dev")
	if err != nil {
		t.Fatal(err)
	}
	clientDir := t.TempDir()
	clientID, err := identity.LoadOrCreate(clientDir, "fastconnect-client:me")
	if err != nil {
		t.Fatal(err)
	}

	enrollRole := func(kind, name, dir string, id *identity.Identity) savedConfig {
		t.Helper()
		path := "/v1/environments"
		if kind == invite.KindClient {
			path = "/v1/clients"
		}
		var inv inviteResponse
		if err := apiJSON(ctx, http.MethodPost, hubSrv.URL+path, adminToken, map[string]string{"name": name}, &inv); err != nil {
			t.Fatalf("invite %s: %v", kind, err)
		}
		token, err := enroll(ctx, hubSrv.URL, kind, name, inv.Code, id.Fingerprint)
		if err != nil {
			t.Fatalf("enroll %s: %v", kind, err)
		}
		cfg := savedConfig{Hub: hubSrv.URL, Name: name, Token: token}
		if err := saveConfig(filepath.Join(dir, configFileName), cfg); err != nil {
			t.Fatal(err)
		}
		return cfg
	}
	envCfg := enrollRole(invite.KindEnvironment, "dev", envDir, envID)
	clientCfg := enrollRole(invite.KindClient, "me", clientDir, clientID)

	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	var targetDials atomic.Int32
	go func() {
		for {
			conn, err := target.Accept()
			if err != nil {
				return
			}
			targetDials.Add(1)
			go func(c net.Conn) {
				defer c.Close()
				_, _ = c.Write([]byte("target-ok\n"))
				_, _ = io.Copy(io.Discard, c)
			}(conn)
		}
	}()
	port := target.Addr().(*net.TCPAddr).Port

	envLogs := &lockedLogBuffer{}
	agentDone := make(chan struct{})
	go func() {
		defer close(agentDone)
		_ = runEnvironmentLoop(ctx, &environmentAgent{
			cfg:    envCfg,
			id:     envID,
			dir:    envDir,
			logger: log.New(envLogs, "", 0),
		})
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		list, err := listEnvironments(ctx, clientCfg)
		online := false
		for _, e := range list {
			if e.Name == "dev" && e.Online {
				online = true
			}
		}
		if err == nil && online {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("environment did not come online on real hub")
		}
		time.Sleep(20 * time.Millisecond)
	}

	runForwardSession := func() (string, string, error) {
		pins, err := loadPins(clientDir)
		if err != nil {
			return "", "", err
		}
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return "", "", err
		}
		defer ln.Close()
		localClient, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			return "", "", err
		}
		defer localClient.Close()
		localAgentSide, err := ln.Accept()
		if err != nil {
			return "", "", err
		}
		defer localAgentSide.Close()
		var fLogs lockedLogBuffer
		done := make(chan struct{})
		go func() {
			defer close(done)
			forwardConn(ctx, clientCfg, clientID, pins, "dev", port, localAgentSide, log.New(&fLogs, "", 0))
		}()
		buf := make([]byte, len("target-ok\n"))
		_ = localClient.SetReadDeadline(time.Now().Add(2 * time.Second))
		n, readErr := io.ReadFull(localClient, buf)
		if readErr == nil && string(buf[:n]) == "target-ok\n" {
			// Allowed relay: close sockets so forwardConn finishes cleanly.
			_ = localClient.Close()
			_ = localAgentSide.Close()
		}
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			return fLogs.String(), "", fmt.Errorf("forwardConn did not finish in time; logs: %s", fLogs.String())
		}
		return fLogs.String(), string(buf[:n]), nil
	}

	// First session is refused by the real environment.
	denyLog, body, err := runForwardSession()
	if err != nil {
		t.Fatal(err)
	}
	wantCode, err := identity.PairingCode(envID.Fingerprint, clientID.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(denyLog, "access denied for this device") ||
		!strings.Contains(denyLog, "Pairing code "+wantCode) ||
		!strings.Contains(denyLog, "fastconnect environment allow --code "+wantCode) ||
		!strings.Contains(denyLog, clientID.Fingerprint) {
		t.Fatalf("client refusal log missing code or fallback details:\n%s\nwant code %s and fp %s", denyLog, wantCode, clientID.Fingerprint)
	}
	if !strings.Contains(denyLog, "works only if the environment recorded this refusal") || strings.Contains(denyLog, "valid 10 minutes") {
		t.Fatalf("client refusal log promises unconditional code validity:\n%s", denyLog)
	}
	if !strings.Contains(envLogs.String(), "pairing code "+wantCode) {
		t.Fatalf("environment did not log matching pairing code %s:\n%s", wantCode, envLogs.String())
	}
	if targetDials.Load() != 0 || strings.Contains(body, "target-ok") {
		t.Fatalf("refused session reached target: dials=%d body=%q", targetDials.Load(), body)
	}
	if _, err := os.Stat(filepath.Join(clientDir, pinsFileName)); !os.IsNotExist(err) {
		t.Fatalf("refused session saved pins.json: err=%v", err)
	}
	if pend := readPendingJSON(t, envDir); len(pend) != 1 || pend[0]["fingerprint"] != clientID.Fingerprint {
		t.Fatalf("pending state after real session = %v", pend)
	}

	// Approve by code on the environment and forward again with no restart.
	if _, err := runAllowCode(t, envDir, "--code", wantCode); err != nil {
		t.Fatalf("allow --code failed: %v", err)
	}
	okLog, body, err := runForwardSession()
	if err != nil {
		t.Fatalf("post-approval forwardConn failed: %v\n%s", err, okLog)
	}
	if body != "target-ok\n" {
		t.Fatalf("post-approval forward body = %q, want target-ok; logs: %s", body, okLog)
	}
	if targetDials.Load() != 1 {
		t.Fatalf("target dials after approval = %d, want 1", targetDials.Load())
	}
	pins, err := readPins(filepath.Join(clientDir, pinsFileName))
	if err != nil || pins["dev"] != envID.Fingerprint {
		t.Fatalf("pin after allowed session = %v err=%v, want %s", pins, err, envID.Fingerprint)
	}

	// When pending storage fails on the environment, the client's refusal message
	// stays conditional and the displayed code still cannot approve the device.
	if _, err := removeAllowedClient(envDir, clientID.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(envDir, pendingClientsFileName), []byte(`{"pending":[`), 0o600); err != nil {
		t.Fatal(err)
	}
	unrecordedLog, _, err := runForwardSession()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(unrecordedLog, "access denied for this device") ||
		!strings.Contains(unrecordedLog, "Pairing code "+wantCode) ||
		!strings.Contains(unrecordedLog, "works only if the environment recorded this refusal") ||
		strings.Contains(unrecordedLog, "valid 10 minutes") ||
		!strings.Contains(unrecordedLog, "fastconnect environment allow --code "+wantCode) ||
		!strings.Contains(unrecordedLog, clientID.Fingerprint) {
		t.Fatalf("unrecorded refusal log wording wrong:\n%s", unrecordedLog)
	}
	if !strings.Contains(envLogs.String(), "pending record not saved") {
		t.Fatalf("environment log did not report pending save failure:\n%s", envLogs.String())
	}
	if _, err := runAllowCode(t, envDir, "--code", wantCode); err == nil {
		t.Fatal("code from an unrecorded refusal approved a device with corrupt pending file")
	}
	if clients, err := readAllowedClients(envDir); err != nil || clients[clientID.Fingerprint] {
		t.Fatalf("unrecorded refusal added device to allowlist: %v err=%v", clients, err)
	}
	if targetDials.Load() != 1 {
		t.Fatalf("unrecorded refusal reached target: dials=%d", targetDials.Load())
	}

	cancel()
	<-agentDone
}

func TestFingerprintAllowClearsPendingSoOldCodeCannotUndoRemove(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	envDir := t.TempDir()
	envID, err := identity.LoadOrCreate(envDir, "fastconnect-environment:dev")
	if err != nil {
		t.Fatal(err)
	}
	devA := mustDeviceID(t)
	devB := mustDeviceID(t)
	target, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer target.Close()
	port := target.Addr().(*net.TCPAddr).Port
	agent := &environmentAgent{
		cfg:    savedConfig{Hub: "http://127.0.0.1:1", Name: "dev", Token: "test-token"},
		id:     envID,
		dir:    envDir,
		logger: log.New(io.Discard, "", 0),
	}
	for _, dev := range []*identity.Identity{devA, devB} {
		if got := fakeHubDial(t, ctx, agent, dev, port); got.err != nil || got.status != innerDenyFingerprint {
			t.Fatalf("refusal for %s: status=%d err=%v", dev.Fingerprint, got.status, got.err)
		}
	}
	assertNoTargetDial(t, target)
	if pend := readPendingJSON(t, envDir); len(pend) != 2 {
		t.Fatalf("pending count before allow = %d, want 2", len(pend))
	}
	codeA, err := identity.PairingCode(envID.Fingerprint, devA.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}
	codeB, err := identity.PairingCode(envID.Fingerprint, devB.Fingerprint)
	if err != nil {
		t.Fatal(err)
	}

	allowByFP := func(fp string) error {
		p, err := parseFlags([]string{"allow", fp, "--state", envDir}, []string{"state", "code"}, nil)
		if err != nil {
			return err
		}
		return runEnvironmentAccess(p.pos, p, 1000)
	}
	if err := allowByFP(devA.Fingerprint); err != nil {
		t.Fatalf("fingerprint allow failed: %v", err)
	}
	pend, err := readPendingClients(envDir)
	if err != nil || len(pend) != 1 || pend[0].Fingerprint != devB.Fingerprint {
		t.Fatalf("pending after fingerprint allow of A = %+v err=%v, want only B", pend, err)
	}

	// Repeating allow for an already allowed fingerprint must not rewrite the pending file.
	beforeInfo, err := os.Stat(filepath.Join(envDir, pendingClientsFileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := allowByFP(devA.Fingerprint); err != nil {
		t.Fatal(err)
	}
	afterInfo, err := os.Stat(filepath.Join(envDir, pendingClientsFileName))
	if err != nil || !os.SameFile(beforeInfo, afterInfo) {
		t.Fatalf("pending file was rewritten with no matching pending entry: err=%v", err)
	}

	// Removing A must not be undone by A's old pairing code.
	if os.Geteuid() != 0 {
		if err := run("environment", []string{"remove", devA.Fingerprint, "--state", envDir}); err != nil {
			t.Fatalf("fingerprint remove failed: %v", err)
		}
	} else {
		p, _ := parseFlags([]string{"remove", devA.Fingerprint, "--state", envDir}, []string{"state", "code"}, nil)
		if err := runEnvironmentAccess(p.pos, p, 1000); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := runAllowCode(t, envDir, "--code", codeA); err == nil {
		t.Fatal("old pairing code still allowed A after fingerprint allow and remove")
	}
	clients, err := readAllowedClients(envDir)
	if err != nil || clients[devA.Fingerprint] {
		t.Fatalf("device A is allowed after remove and old code attempt: %v err=%v", clients, err)
	}
	if got := fakeHubDial(t, ctx, agent, devA, port); got.status != innerDenyFingerprint {
		t.Fatalf("device A session status = %d after remove, want refusal", got.status)
	}
	assertNoTargetDial(t, target)

	// Unrelated pending entry B survived and its own code still works.
	if _, err := runAllowCode(t, envDir, "--code", codeB); err != nil {
		t.Fatalf("unrelated device B code failed after A operations: %v", err)
	}
	if got := fakeHubDial(t, ctx, agent, devB, port); got.status != innerReady {
		t.Fatalf("device B session status = %d, want ready", got.status)
	}
	_ = target.(*net.TCPListener).SetDeadline(time.Now().Add(2 * time.Second))
	conn, err := target.Accept()
	if err != nil {
		t.Fatalf("device B did not reach target: %v", err)
	}
	conn.Close()
}
