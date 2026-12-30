package hub

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

const testAdmin = "test-admin-token-0123456789"

var testFP = strings.Repeat("ab", 32)

func sha256HexForTest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func validSecretForTest(s string) bool {
	if len(s) != 43 || strings.ContainsAny(s, "=+/ ") {
		return false
	}
	raw, err := base64.RawURLEncoding.DecodeString(s)
	return err == nil && len(raw) == 32
}

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

func openTestHub(t *testing.T, admin string) (*Hub, *testClock, string) {
	t.Helper()
	dir := t.TempDir()
	clk := &testClock{t: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)}
	h, generated, err := Open(Options{StateDir: dir, AdminToken: admin, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	if generated != "" {
		t.Fatalf("unexpected generated admin token with explicit token")
	}
	t.Cleanup(h.Close)
	return h, clk, dir
}

func call(t *testing.T, method, url, bearer string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, url, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, data
}

func createInvite(t *testing.T, base, admin, kind, name string) inviteResponse {
	t.Helper()
	path := "/v1/environments"
	if kind == "client" {
		path = "/v1/clients"
	}
	status, body := call(t, http.MethodPost, base+path, admin, map[string]string{"name": name})
	if status != http.StatusCreated {
		t.Fatalf("create %s invite: status %d body %s", kind, status, body)
	}
	var out inviteResponse
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGeneratedAdminTokenIsShownOnceAndStoredHashed(t *testing.T) {
	dir := t.TempDir()
	h, generated, err := Open(Options{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if generated == "" {
		t.Fatal("first start without an admin token did not generate one")
	}
	srv := httptest.NewServer(h.Handler())
	if status, body := call(t, http.MethodPost, srv.URL+"/v1/environments", generated, map[string]string{"name": "first"}); status != http.StatusCreated {
		t.Fatalf("generated admin token did not authorize a request: status %d body %s", status, body)
	}
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/environments", generated+"x", map[string]string{"name": "wrong-suffix"}); status != http.StatusUnauthorized {
		t.Fatalf("changed admin token was accepted: status %d", status)
	}
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/environments", "", map[string]string{"name": "missing"}); status != http.StatusUnauthorized {
		t.Fatalf("missing admin token was accepted: status %d", status)
	}
	srv.Close()
	h.Close()

	raw, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), generated) {
		t.Fatal("generated admin token appears in plaintext in hub.json")
	}
	var st state
	if err := json.Unmarshal(raw, &st); err != nil {
		t.Fatal(err)
	}
	if want := sha256HexForTest(generated); st.AdminTokenSHA256 != want {
		t.Fatalf("stored admin hash = %q, want independent SHA-256 %q", st.AdminTokenSHA256, want)
	}
	again, generatedAgain, err := Open(Options{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if generatedAgain != "" {
		t.Fatal("admin token was generated or printed again on a later start")
	}
	srvAgain := httptest.NewServer(again.Handler())
	defer srvAgain.Close()
	if status, body := call(t, http.MethodPost, srvAgain.URL+"/v1/environments", generated, map[string]string{"name": "second"}); status != http.StatusCreated {
		t.Fatalf("original admin token failed after restart: status %d body %s", status, body)
	}
}

func TestInviteIsOneTimeAndOnlyHashesReachDisk(t *testing.T) {
	dir := t.TempDir()
	clk := &testClock{t: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)}
	h, _, err := Open(Options{StateDir: dir, AdminToken: testAdmin, Now: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()

	// Missing or wrong admin tokens are refused.
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/environments", "", map[string]string{"name": "dev"}); status != http.StatusUnauthorized {
		t.Fatalf("create without admin token: status %d", status)
	}
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/environments", "wrong", map[string]string{"name": "dev"}); status != http.StatusUnauthorized {
		t.Fatalf("create with wrong admin token: status %d", status)
	}
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/environments", testAdmin, map[string]string{"name": "Bad_Name"}); status != http.StatusBadRequest {
		t.Fatalf("create with invalid name: status %d", status)
	}

	created := createInvite(t, srv.URL, testAdmin, "environment", "dev")
	if created.Name != "dev" || !validSecretForTest(created.Code) {
		t.Fatalf("unexpected invite response: %+v", created)
	}
	wantExpiry := clk.Now().Add(10 * time.Minute)
	if !created.ExpiresAt.Equal(wantExpiry) {
		t.Fatalf("expires_at = %v, want %v", created.ExpiresAt, wantExpiry)
	}
	statePath := filepath.Join(dir, stateFileName)
	before, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(before), created.Code) || strings.Contains(string(before), testAdmin) {
		t.Fatal("invite code or admin token appears in plaintext in hub.json")
	}
	info, err := os.Stat(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("hub.json mode = %o, want 600", info.Mode().Perm())
	}

	enrollBody := map[string]string{"kind": "environment", "name": "dev", "code": created.Code, "fingerprint": testFP}
	// A mismatched kind or name must not use up the invite.
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{"kind": "client", "name": "dev", "code": created.Code, "fingerprint": testFP}); status != http.StatusUnauthorized {
		t.Fatalf("enroll with wrong kind: status %d", status)
	}
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{"kind": "environment", "name": "other", "code": created.Code, "fingerprint": testFP}); status != http.StatusUnauthorized {
		t.Fatalf("enroll with wrong name: status %d", status)
	}
	status, body := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", enrollBody)
	if status != http.StatusOK {
		t.Fatalf("enroll: status %d body %s", status, body)
	}
	var enrolled enrollResponse
	if err := json.Unmarshal(body, &enrolled); err != nil {
		t.Fatal(err)
	}
	if !validSecretForTest(enrolled.Token) || enrolled.Token == created.Code {
		t.Fatalf("environment token is not a fresh 32-byte secret")
	}
	if enrolled.Environment == nil || enrolled.Environment.Name != "dev" || enrolled.Environment.Fingerprint != testFP {
		t.Fatalf("enroll response environment details: %+v", enrolled.Environment)
	}

	// The same invite cannot enroll a second time, even into a fresh name.
	replay := map[string]string{"kind": "environment", "name": "dev", "code": created.Code, "fingerprint": testFP}
	if status, body := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", replay); status != http.StatusUnauthorized || strings.Contains(string(body), enrolled.Token) {
		t.Fatalf("replayed enroll: status %d body %s", status, body)
	}
	replay["name"] = "other"
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", replay); status != http.StatusUnauthorized {
		t.Fatalf("replayed enroll with another name: status %d", status)
	}
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/environments", testAdmin, map[string]string{"name": "dev"}); status != http.StatusConflict {
		t.Fatalf("invite for already enrolled environment: status %d", status)
	}

	// The device token is a bearer credential; the admin token is not.
	if status, _ := call(t, http.MethodGet, srv.URL+"/v1/environments", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("list environments without token: status %d", status)
	}
	if status, _ := call(t, http.MethodGet, srv.URL+"/v1/environments", enrolled.Token+"x", nil); status != http.StatusUnauthorized {
		t.Fatalf("list environments with wrong token: status %d", status)
	}
	if status, _ := call(t, http.MethodGet, srv.URL+"/v1/environments", testAdmin, nil); status != http.StatusUnauthorized {
		t.Fatalf("list environments with admin token: status %d", status)
	}
	after, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{testAdmin, created.Code, enrolled.Token} {
		if strings.Contains(string(after), secret) {
			t.Fatalf("plaintext secret %q reached hub.json", secret)
		}
	}
	if !strings.Contains(string(after), testFP) {
		t.Fatal("hub.json lost the environment fingerprint")
	}
	var st state
	if err := json.Unmarshal(after, &st); err != nil {
		t.Fatal(err)
	}
	rec, ok := st.Environments["dev"]
	if want := sha256HexForTest(enrolled.Token); !ok || rec.TokenSHA256 != want || len(st.Invites) != 0 {
		t.Fatalf("stored environment record or invite removal is wrong: %+v invites=%d, want token hash %s", rec, len(st.Invites), want)
	}
	afterInfo, err := os.Stat(statePath)
	if err != nil {
		t.Fatal(err)
	}
	if afterInfo.Mode().Perm() != 0o600 {
		t.Fatalf("hub.json mode after enroll = %o, want 600", afterInfo.Mode().Perm())
	}
}

func TestClientInviteEnrollsAndListsEnvironments(t *testing.T) {
	h, _, _ := openTestHub(t, testAdmin)
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	environmentInvite := createInvite(t, srv.URL, testAdmin, "environment", "dev")
	status, body := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{"kind": "environment", "name": "dev", "code": environmentInvite.Code, "fingerprint": testFP})
	if status != http.StatusOK {
		t.Fatalf("environment enroll: %d %s", status, body)
	}
	clientInvite := createInvite(t, srv.URL, testAdmin, "client", "me")
	status, body = call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{"kind": "client", "name": "me", "code": clientInvite.Code, "fingerprint": strings.Repeat("cd", 32)})
	if status != http.StatusOK {
		t.Fatalf("client enroll: %d %s", status, body)
	}
	var enrolled enrollResponse
	if err := json.Unmarshal(body, &enrolled); err != nil || enrolled.Token == "" || enrolled.Environment != nil {
		t.Fatalf("unexpected client enroll response: %s", body)
	}
	status, body = call(t, http.MethodGet, srv.URL+"/v1/environments", enrolled.Token, nil)
	if status != http.StatusOK {
		t.Fatalf("list environments: %d %s", status, body)
	}
	var list []environmentListEntry
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "dev" || list[0].Online || list[0].Fingerprint != testFP {
		t.Fatalf("unexpected environment list: %+v", list)
	}
	if strings.Contains(string(body), "token") {
		t.Fatalf("environment list leaks extra fields: %s", body)
	}
	if status, _ := call(t, http.MethodGet, srv.URL+"/v1/environments", environmentInvite.Code, nil); status != http.StatusUnauthorized {
		t.Fatalf("list environments with invite code as token: status %d", status)
	}
	// A client invite cannot enroll an environment, and vice versa.
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{"kind": "environment", "name": "dev2", "code": clientInvite.Code, "fingerprint": testFP}); status != http.StatusUnauthorized {
		t.Fatalf("client invite used for an environment: status %d", status)
	}
}

func TestInviteExpires(t *testing.T) {
	h, clk, _ := openTestHub(t, testAdmin)
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()

	first := createInvite(t, srv.URL, testAdmin, "environment", "dev")
	clk.Add(10 * time.Minute)
	body := map[string]string{"kind": "environment", "name": "dev", "code": first.Code, "fingerprint": testFP}
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", body); status != http.StatusUnauthorized {
		t.Fatalf("expired invite was accepted: status %d", status)
	}

	second := createInvite(t, srv.URL, testAdmin, "environment", "dev")
	clk.Add(9*time.Minute + 59*time.Second)
	body["code"] = second.Code
	if status, resp := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", body); status != http.StatusOK {
		t.Fatalf("valid invite was rejected: status %d body %s", status, resp)
	}
	// Moving the clock backwards cannot make an expired or used code work again.
	clk.Add(-time.Hour)
	for name, code := range map[string]string{"expired": first.Code, "used": second.Code} {
		body["code"] = code
		if status, _ := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", body); status != http.StatusUnauthorized {
			t.Fatalf("%s invite accepted after clock moved backwards: status %d", name, status)
		}
	}
}

func TestEnvironmentListIsSortedAndKeepsEachFingerprint(t *testing.T) {
	h, _, _ := openTestHub(t, testAdmin)
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()
	want := []environmentListEntry{
		{Name: "alpha", Fingerprint: strings.Repeat("0b", 32)},
		{Name: "mike", Fingerprint: strings.Repeat("0c", 32)},
		{Name: "zulu", Fingerprint: strings.Repeat("0d", 32)},
	}
	for _, i := range []int{2, 0, 1} {
		e := want[i]
		inv := createInvite(t, srv.URL, testAdmin, "environment", e.Name)
		status, body := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{"kind": "environment", "name": e.Name, "code": inv.Code, "fingerprint": e.Fingerprint})
		if status != http.StatusOK {
			t.Fatalf("enroll %s: status %d body %s", e.Name, status, body)
		}
	}
	clientInvite := createInvite(t, srv.URL, testAdmin, "client", "reader")
	status, body := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{"kind": "client", "name": "reader", "code": clientInvite.Code})
	if status != http.StatusOK {
		t.Fatalf("enroll client: status %d body %s", status, body)
	}
	var enrolled enrollResponse
	if err := json.Unmarshal(body, &enrolled); err != nil {
		t.Fatal(err)
	}
	status, body = call(t, http.MethodGet, srv.URL+"/v1/environments", enrolled.Token, nil)
	if status != http.StatusOK {
		t.Fatalf("list environments: status %d body %s", status, body)
	}
	var got []environmentListEntry
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("listed %d environments, want %d: %s", len(got), len(want), body)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("entry %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}
