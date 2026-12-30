package hub

import (
	"bytes"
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

	"github.com/itsFuzzyDev/fastconnect/internal/invite"
)

const testAdmin = "test-admin-token-0123456789"

var testFP = strings.Repeat("ab", 32)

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
	if !h.validAdmin(generated) || h.validAdmin(generated+"x") || h.validAdmin("") {
		t.Fatal("generated admin token does not validate as expected")
	}
	h.Close()
	raw, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), generated) {
		t.Fatal("generated admin token appears in plaintext in hub.json")
	}
	again, generatedAgain, err := Open(Options{StateDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	defer again.Close()
	if generatedAgain != "" {
		t.Fatal("admin token was generated or printed again on a later start")
	}
	if !again.validAdmin(generated) {
		t.Fatal("stored admin hash no longer accepts the original token")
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

	// Wrong admin credentials get nowhere.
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
	if created.Name != "dev" || !invite.ValidCode(created.Code) {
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
	if info, err := os.Stat(statePath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("hub.json mode: %v, %v", info.Mode().Perm(), err)
	}

	enrollBody := map[string]string{"kind": "environment", "name": "dev", "code": created.Code, "fingerprint": testFP}
	// A mismatched kind or name must not burn the invite.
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
	if len(enrolled.Token) != 43 || enrolled.Token == created.Code {
		t.Fatalf("unexpected environment token length or reuse")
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
	if !ok || rec.TokenSHA256 != hashSecret(enrolled.Token) || rec.TokenSHA256 == enrolled.Token || len(st.Invites) != 0 {
		t.Fatalf("stored environment record or invite burn is wrong: %+v invites=%d", rec, len(st.Invites))
	}
	if info, err := os.Stat(statePath); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("hub.json mode after enroll: %v, %v", info.Mode().Perm(), err)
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
	// Even a clock that later moves backwards cannot revive a burned or expired code.
	clk.Add(-time.Hour)
	body["code"] = first.Code
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", body); status != http.StatusUnauthorized {
		t.Fatalf("expired invite accepted after clock moved backwards: status %d", status)
	}
}
