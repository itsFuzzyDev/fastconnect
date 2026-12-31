package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type relayRig struct {
	t              *testing.T
	h              *Hub
	wsBase         string
	environmentTok string
	deviceTok      string
	ctrl           *websocket.Conn
}

func bearerHeader(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

func newRelayRig(t *testing.T) *relayRig {
	t.Helper()
	h, _, _ := openTestHub(t, testAdmin)
	srv := httptest.NewServer(h.Handler())
	t.Cleanup(srv.Close)
	enroll := func(kind, name string) string {
		inv := createInvite(t, srv.URL, testAdmin, kind, name)
		status, body := call(t, http.MethodPost, srv.URL+"/v1/enroll", "", map[string]string{
			"kind": kind, "name": name, "code": inv.Code, "fingerprint": testFP,
		})
		if status != http.StatusOK {
			t.Fatalf("enroll %s: status %d body %s", kind, status, body)
		}
		var out enrollResponse
		if err := json.Unmarshal(body, &out); err != nil {
			t.Fatal(err)
		}
		return out.Token
	}
	rig := &relayRig{t: t, h: h, environmentTok: enroll("environment", "dev"), deviceTok: enroll("client", "me")}
	rig.wsBase = "ws" + strings.TrimPrefix(srv.URL, "http")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ctrl, _, err := websocket.Dial(ctx, rig.wsBase+"/v1/environment/control", &websocket.DialOptions{HTTPHeader: bearerHeader(rig.environmentTok)})
	if err != nil {
		t.Fatalf("dial environment control: %v", err)
	}
	t.Cleanup(func() { ctrl.CloseNow() })
	rig.ctrl = ctrl
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.mu.Lock()
		online := h.controls["dev"] != nil
		h.mu.Unlock()
		if online {
			return rig
		}
		if time.Now().After(deadline) {
			t.Fatal("environment control never registered")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// openSession pairs one device socket and one environment socket through the real hub
// handlers. Both returned sockets are raw binary WebSocket peers.
func (r *relayRig) openSession(port int) (device, environment *websocket.Conn) {
	r.t.Helper()
	type dialed struct {
		conn *websocket.Conn
		err  error
	}
	got := make(chan dialed, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		target := fmt.Sprintf("%s/v1/client/data?environment=dev&port=%d", r.wsBase, port)
		conn, _, err := websocket.Dial(ctx, target, &websocket.DialOptions{HTTPHeader: bearerHeader(r.deviceTok)})
		got <- dialed{conn, err}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	typ, data, err := r.ctrl.Read(ctx)
	if err != nil {
		r.t.Fatalf("read dial command: %v", err)
	}
	if typ != websocket.MessageText {
		r.t.Fatalf("dial command type = %v, want text", typ)
	}
	var msg controlMessage
	if err := json.Unmarshal(data, &msg); err != nil {
		r.t.Fatal(err)
	}
	if msg.Type != "dial" || msg.Port != port || !validSessionID(msg.Session) {
		r.t.Fatalf("unexpected dial command: %s", data)
	}
	environment, _, err = websocket.Dial(ctx, r.wsBase+"/v1/environment/data?session="+msg.Session, &websocket.DialOptions{HTTPHeader: bearerHeader(r.environmentTok)})
	if err != nil {
		r.t.Fatalf("dial environment data: %v", err)
	}
	select {
	case out := <-got:
		if out.err != nil {
			r.t.Fatalf("dial device data: %v", out.err)
		}
		return out.conn, environment
	case <-ctx.Done():
		r.t.Fatal("device data socket was not accepted")
		return nil, nil
	}
}

func (r *relayRig) waitIdle() {
	r.t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		r.h.mu.Lock()
		environmentCount := 0
		for _, n := range r.h.environmentSessions {
			environmentCount += n
		}
		deviceCount := 0
		for _, n := range r.h.deviceSessions {
			deviceCount += n
		}
		r.h.mu.Unlock()
		if environmentCount == 0 && deviceCount == 0 {
			return
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("session counters not released: environment=%d device=%d", environmentCount, deviceCount)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func relayPayload(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*31 + 7)
	}
	return b
}

// relayOne sends one binary message and returns the writer result and the
// result of the peer's first read.
func relayOne(t *testing.T, from, to *websocket.Conn, payload []byte) (writeErr, readErr error, got []byte) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	to.SetReadLimit(8 << 20)
	type result struct {
		data []byte
		err  error
	}
	reads := make(chan result, 1)
	go func() {
		_, data, err := to.Read(ctx)
		reads <- result{data, err}
	}()
	writeErr = from.Write(ctx, websocket.MessageBinary, payload)
	select {
	case res := <-reads:
		return writeErr, res.err, res.data
	case <-ctx.Done():
		t.Fatal("peer read did not finish")
		return nil, nil, nil
	}
}

func TestPairRelaysMessagesAcrossSizes(t *testing.T) {
	directions := []struct {
		name             string
		environmentSends bool
	}{
		{"device to environment", false},
		{"environment to device", true},
	}
	for i, dir := range directions {
		t.Run(dir.name, func(t *testing.T) {
			rig := newRelayRig(t)
			device, environment := rig.openSession(7000 + i)
			defer device.CloseNow()
			defer environment.CloseNow()
			from, to := device, environment
			if dir.environmentSends {
				from, to = environment, device
			}
			payloads := []struct {
				name string
				data []byte
			}{
				{"one byte", []byte{0x00}},
				{"four kilobytes", relayPayload(4 << 10)},
				{"one byte below limit", relayPayload(maxDataMessageBytes - 1)},
				{"at limit", relayPayload(maxDataMessageBytes)},
			}
			for _, tc := range payloads {
				writeErr, readErr, got := relayOne(t, from, to, tc.data)
				if writeErr != nil || readErr != nil || !bytes.Equal(got, tc.data) {
					t.Fatalf("%s message %d bytes: write=%v read=%v bytes=%d", tc.name, len(tc.data), writeErr, readErr, len(got))
				}
			}
			// A follow-up message still goes through after one at the limit.
			small := []byte("next message")
			writeErr, readErr, got := relayOne(t, from, to, small)
			if writeErr != nil || readErr != nil || !bytes.Equal(got, small) {
				t.Fatalf("follow-up message: write=%v read=%v got=%q", writeErr, readErr, got)
			}
		})
	}
}

func TestPairRejectsOversizedMessage(t *testing.T) {
	directions := []struct {
		name             string
		environmentSends bool
	}{
		{"device to environment", false},
		{"environment to device", true},
	}
	for i, dir := range directions {
		t.Run(dir.name, func(t *testing.T) {
			rig := newRelayRig(t)
			device, environment := rig.openSession(7100 + i)
			defer device.CloseNow()
			defer environment.CloseNow()
			from, to := device, environment
			if dir.environmentSends {
				from, to = environment, device
			}
			payload := relayPayload(maxDataMessageBytes + 1)
			_, readErr, got := relayOne(t, from, to, payload)
			if readErr == nil {
				t.Fatalf("peer received a complete message of %d bytes from a %d byte send", len(got), len(payload))
			}
			if status := websocket.CloseStatus(readErr); status != websocket.StatusMessageTooBig {
				t.Fatalf("oversized message closed peer with status %v, want %v", status, websocket.StatusMessageTooBig)
			}
			if len(got) != 0 {
				t.Fatalf("peer received %d bytes from an oversized message, want none", len(got))
			}
			rig.waitIdle()
		})
	}
}

func assertWebSocketClosed(t *testing.T, label string, conn *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if _, _, err := conn.Read(ctx); err == nil {
		t.Fatalf("%s is still open after removal", label)
	} else if ctx.Err() != nil {
		t.Fatalf("%s did not close promptly after removal: %v", label, err)
	}
}

func TestRemoveClientClosesLiveDataSessionImmediately(t *testing.T) {
	rig := newRelayRig(t)
	device, environment := rig.openSession(7200)
	defer device.CloseNow()
	defer environment.CloseNow()
	base := "http" + strings.TrimPrefix(rig.wsBase, "ws")
	status, body := call(t, http.MethodDelete, base+"/v1/clients/me", testAdmin, nil)
	if status != http.StatusOK {
		t.Fatalf("remove client: status %d body %s", status, body)
	}
	assertWebSocketClosed(t, "device data socket", device)
	assertWebSocketClosed(t, "environment data socket", environment)
	rig.waitIdle()
	if status, _ := call(t, http.MethodGet, base+"/v1/environments", rig.deviceTok, nil); status != http.StatusUnauthorized {
		t.Fatalf("removed device token still authorized: status %d", status)
	}
}

func TestRemoveEnvironmentClosesControlAndLiveDataSession(t *testing.T) {
	rig := newRelayRig(t)
	device, environment := rig.openSession(7201)
	defer device.CloseNow()
	defer environment.CloseNow()
	base := "http" + strings.TrimPrefix(rig.wsBase, "ws")
	status, body := call(t, http.MethodDelete, base+"/v1/environments/dev", testAdmin, nil)
	if status != http.StatusOK {
		t.Fatalf("remove environment: status %d body %s", status, body)
	}
	assertWebSocketClosed(t, "environment control socket", rig.ctrl)
	assertWebSocketClosed(t, "device data socket", device)
	assertWebSocketClosed(t, "environment data socket", environment)
	rig.waitIdle()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, resp, err := websocket.Dial(ctx, rig.wsBase+"/v1/environment/control", &websocket.DialOptions{HTTPHeader: bearerHeader(rig.environmentTok)})
	if err == nil {
		conn.CloseNow()
		t.Fatal("removed environment token still accepted on control socket")
	}
	if resp == nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("removed environment control status = %v, err=%v, want 401", resp, err)
	}
	resp.Body.Close()
	if status, body := call(t, http.MethodGet, base+"/v1/environments", rig.deviceTok, nil); status != http.StatusOK || strings.TrimSpace(string(body)) != "[]" {
		t.Fatalf("device list after environment removal: status %d body %s, want empty array", status, body)
	}
}
