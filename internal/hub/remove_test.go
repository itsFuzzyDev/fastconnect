package hub

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRemovalInvalidatesRecordsDeletesInvitesAndFreesNames(t *testing.T) {
	h, _, dir := openTestHub(t, testAdmin)
	srv := httptest.NewServer(h.Handler())
	defer srv.Close()

	envInvite1 := createInvite(t, srv.URL, testAdmin, "environment", "dev")
	envInvite2 := createInvite(t, srv.URL, testAdmin, "environment", "dev")
	clientInvite1 := createInvite(t, srv.URL, testAdmin, "client", "me")
	clientInvite2 := createInvite(t, srv.URL, testAdmin, "client", "me")
	otherInvite := createInvite(t, srv.URL, testAdmin, "client", "other")
	envFP := strings.Repeat("1a", 32)
	deviceFP := strings.Repeat("2b", 32)

	status, body := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{
		"kind": "environment", "name": "dev", "code": envInvite1.Code, "fingerprint": envFP,
	})
	if status != http.StatusOK {
		t.Fatalf("enroll environment: %d %s", status, body)
	}
	var envEnrolled enrollResponse
	if err := json.Unmarshal(body, &envEnrolled); err != nil {
		t.Fatal(err)
	}
	status, body = call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{
		"kind": "client", "name": "me", "code": clientInvite1.Code, "fingerprint": deviceFP,
	})
	if status != http.StatusOK {
		t.Fatalf("enroll client: %d %s", status, body)
	}
	var deviceEnrolled enrollResponse
	if err := json.Unmarshal(body, &deviceEnrolled); err != nil {
		t.Fatal(err)
	}

	// Removal is admin only, validates names, and reports a missing record.
	if status, _ := call(t, http.MethodDelete, srv.URL+"/v1/environments/dev", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("delete without admin token: status %d", status)
	}
	if status, _ := call(t, http.MethodDelete, srv.URL+"/v1/clients/me", deviceEnrolled.Token, nil); status != http.StatusUnauthorized {
		t.Fatalf("delete with device token: status %d", status)
	}
	if status, _ := call(t, http.MethodDelete, srv.URL+"/v1/environments/missing", testAdmin, nil); status != http.StatusNotFound {
		t.Fatalf("delete missing environment: status %d", status)
	}
	if status, _ := call(t, http.MethodDelete, srv.URL+"/v1/clients/missing", testAdmin, nil); status != http.StatusNotFound {
		t.Fatalf("delete missing client: status %d", status)
	}
	if status, _ := call(t, http.MethodDelete, srv.URL+"/v1/environments/Bad_Name", testAdmin, nil); status != http.StatusBadRequest {
		t.Fatalf("delete invalid name: status %d", status)
	}

	status, body = call(t, http.MethodDelete, srv.URL+"/v1/environments/dev", testAdmin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"removed":"dev"`) {
		t.Fatalf("delete environment: %d %s", status, body)
	}
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{
		"kind": "environment", "name": "dev", "code": envInvite2.Code, "fingerprint": envFP,
	}); status != http.StatusUnauthorized {
		t.Fatalf("unused environment invite worked after removal: status %d", status)
	}
	st := readHubState(t, dir)
	if _, ok := st.Environments["dev"]; ok {
		t.Fatal("removed environment is still in hub.json")
	}
	if _, ok := st.Clients["me"]; !ok {
		t.Fatal("environment removal also deleted the client")
	}
	for _, inv := range st.Invites {
		if inv.Kind == "environment" && inv.Name == "dev" {
			t.Fatalf("unused environment invite for removed name remains: %+v", inv)
		}
	}
	if _, ok := st.Invites[sha256HexForTest(otherInvite.Code)]; !ok {
		t.Fatal("environment removal deleted an unrelated invite")
	}

	// The name can enroll again with a fresh invite, token, and fingerprint.
	envAgain := createInvite(t, srv.URL, testAdmin, "environment", "dev")
	newEnvFP := strings.Repeat("3c", 32)
	status, body = call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{
		"kind": "environment", "name": "dev", "code": envAgain.Code, "fingerprint": newEnvFP,
	})
	if status != http.StatusOK {
		t.Fatalf("re-enroll environment after removal: %d %s", status, body)
	}
	var newEnv enrollResponse
	if err := json.Unmarshal(body, &newEnv); err != nil {
		t.Fatal(err)
	}
	if newEnv.Token == envEnrolled.Token {
		t.Fatal("re-enrolled environment reused the invalidated token")
	}
	status, body = call(t, http.MethodGet, srv.URL+"/v1/environments", deviceEnrolled.Token, nil)
	if status != http.StatusOK {
		t.Fatalf("list environments after re-enroll: %d %s", status, body)
	}
	var list []environmentListEntry
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Name != "dev" || list[0].Fingerprint != newEnvFP {
		t.Fatalf("re-enrolled environment listing = %+v", list)
	}

	// Removing a client invalidates only that token and its pending invites.
	status, body = call(t, http.MethodDelete, srv.URL+"/v1/clients/me", testAdmin, nil)
	if status != http.StatusOK || !strings.Contains(string(body), `"removed":"me"`) {
		t.Fatalf("delete client: %d %s", status, body)
	}
	if status, _ := call(t, http.MethodGet, srv.URL+"/v1/environments", deviceEnrolled.Token, nil); status != http.StatusUnauthorized {
		t.Fatalf("removed client token still listed environments: status %d", status)
	}
	if status, _ := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{
		"kind": "client", "name": "me", "code": clientInvite2.Code,
	}); status != http.StatusUnauthorized {
		t.Fatalf("unused client invite worked after removal: status %d", status)
	}
	st = readHubState(t, dir)
	if _, ok := st.Clients["me"]; ok {
		t.Fatal("removed client is still in hub.json")
	}
	for _, inv := range st.Invites {
		if inv.Kind == "client" && inv.Name == "me" {
			t.Fatalf("unused client invite for removed name remains: %+v", inv)
		}
	}
	if _, ok := st.Environments["dev"]; !ok {
		t.Fatal("client removal also deleted the environment")
	}
	clientAgain := createInvite(t, srv.URL, testAdmin, "client", "me")
	status, body = call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{
		"kind": "client", "name": "me", "code": clientAgain.Code,
	})
	if status != http.StatusOK {
		t.Fatalf("re-enroll client after removal: %d %s", status, body)
	}
	var newDevice enrollResponse
	if err := json.Unmarshal(body, &newDevice); err != nil {
		t.Fatal(err)
	}
	if newDevice.Token == deviceEnrolled.Token {
		t.Fatal("re-enrolled client reused the invalidated token")
	}
	if status, body := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{
		"kind": "client", "name": "other", "code": otherInvite.Code,
	}); status != http.StatusOK {
		t.Fatalf("unrelated invite stopped working after removals: %d %s", status, body)
	}
}

func readHubState(t *testing.T, dir string) state {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, stateFileName))
	if err != nil {
		t.Fatal(err)
	}
	var st state
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatal(err)
	}
	return st
}
