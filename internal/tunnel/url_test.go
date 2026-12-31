package tunnel

import "testing"

func TestWSURLRefusesPlainHTTPRemoteHub(t *testing.T) {
	if got, err := wsURL("http://127.0.0.1:8787", "/v1/test?session=x"); err != nil || got != "ws://127.0.0.1:8787/v1/test?session=x" {
		t.Fatalf("loopback http URL = %q, %v", got, err)
	}
	if got, err := wsURL("http://[::1]:8787", "/v1/test"); err != nil || got != "ws://[::1]:8787/v1/test" {
		t.Fatalf("IPv6 loopback http URL = %q, %v", got, err)
	}
	if got, err := wsURL("https://hub.example", "/v1/test"); err != nil || got != "wss://hub.example/v1/test" {
		t.Fatalf("remote https URL = %q, %v", got, err)
	}
	for _, raw := range []string{"http://hub.example", "http://10.0.0.5:8787", "http://127.0.0.1.hub.example", "http://localhost.hub.example"} {
		if got, err := wsURL(raw, "/v1/test"); err == nil {
			t.Errorf("wsURL(%q) = %q, want refusal of plain http to a remote host", raw, got)
		}
	}
}
