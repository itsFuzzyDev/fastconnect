package invite

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
)

func TestValidName(t *testing.T) {
	good := []string{"a", "dev", "dev-1", "0", "abc-", "a" + strings.Repeat("b", 31)}
	for _, name := range good {
		if !ValidName(name) {
			t.Errorf("ValidName(%q) = false, want true", name)
		}
	}
	bad := []string{"", "Dev", "dev_environment", "-dev", "dev.environment", "dev environment", "dév", strings.Repeat("a", 33), "dev\n"}
	for _, name := range bad {
		if ValidName(name) {
			t.Errorf("ValidName(%q) = true, want false", name)
		}
	}
}

func TestNewSecretShapeAndUniqueness(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 64; i++ {
		code, err := NewSecret()
		if err != nil {
			t.Fatal(err)
		}
		if len(code) != 43 {
			t.Fatalf("secret length = %d, want 43", len(code))
		}
		if strings.ContainsAny(code, "=+/ ") {
			t.Fatalf("secret %q is not unpadded base64url", code)
		}
		raw, err := base64.RawURLEncoding.DecodeString(code)
		if err != nil {
			t.Fatalf("secret %q does not decode as base64url: %v", code, err)
		}
		if len(raw) != SecretBytes {
			t.Fatalf("secret decodes to %d bytes, want %d", len(raw), SecretBytes)
		}
		if seen[code] {
			t.Fatalf("NewSecret repeated %q", code)
		}
		seen[code] = true
	}
}

func TestValidCode(t *testing.T) {
	raw := make([]byte, SecretBytes)
	for i := range raw {
		raw[i] = byte(i*11 + 5)
	}
	good := base64.RawURLEncoding.EncodeToString(raw)
	if !ValidCode(good) {
		t.Fatalf("ValidCode(%q) = false, want true", good)
	}
	bad := map[string]string{
		"empty":          "",
		"too short":      good[:42],
		"too long":       good + "A",
		"padded":         base64.URLEncoding.EncodeToString(raw),
		"invalid letter": "!" + good[1:],
		"space inside":   good[:10] + " " + good[11:],
		"leading space":  " " + good,
		"non-ASCII text": "dév",
	}
	for name, code := range bad {
		if ValidCode(code) {
			t.Errorf("%s: ValidCode(%q) = true, want false", name, code)
		}
	}
}

func roundTrip(t *testing.T, kind string) {
	t.Helper()
	code, err := NewSecret()
	if err != nil {
		t.Fatal(err)
	}
	inv, err := New("https://hub.example/ignored/path?x=1", kind, "dev-1", code)
	if err != nil {
		t.Fatal(err)
	}
	link, err := inv.URL()
	if err != nil {
		t.Fatal(err)
	}
	prefix := "https://hub.example/join#"
	if !strings.HasPrefix(link, prefix) {
		t.Fatalf("invite link %q does not start with %q", link, prefix)
	}
	if strings.Contains(strings.SplitN(link, "#", 2)[0], code) {
		t.Fatal("invite code leaked outside the fragment")
	}
	got, err := Parse(link)
	if err != nil {
		t.Fatal(err)
	}
	if got.Hub != "https://hub.example" || got.Kind != kind || got.Name != "dev-1" || got.Code != code {
		t.Fatalf("round trip mismatch: %+v", got)
	}
}

func TestInviteRoundTrip(t *testing.T) {
	roundTrip(t, KindEnvironment)
	roundTrip(t, KindClient)
}

func malformed(fragment string) string {
	return "http://127.0.0.1:8787/join#" + fragment
}

func TestParseRejectsBadInvites(t *testing.T) {
	code, _ := NewSecret()
	enc := func(v any) string {
		data, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(data)
	}
	cases := map[string]string{
		"empty":             "",
		"not a URL":         "nonsense",
		"wrong scheme":      "ftp://hub.example/join#" + enc(payload{1, KindEnvironment, "dev", code}),
		"plain http remote": "http://hub.example/join#" + enc(payload{1, KindEnvironment, "dev", code}),
		"wrong path":        "https://hub.example/other#" + enc(payload{1, KindEnvironment, "dev", code}),
		"code in query":     "https://hub.example/join?code=" + code,
		"no fragment":       "https://hub.example/join",
		"bad base64":        malformed("!!!notbase64!!!"),
		"bad JSON":          malformed(base64.RawURLEncoding.EncodeToString([]byte("nope"))),
		"bad version":       malformed(enc(payload{2, KindEnvironment, "dev", code})),
		"bad kind":          malformed(enc(payload{1, "admin", "dev", code})),
		"bad name":          malformed(enc(payload{1, KindEnvironment, "Dev", code})),
		"short code":        malformed(enc(payload{1, KindEnvironment, "dev", "abcd"})),
		"padded code":       malformed(enc(payload{1, KindEnvironment, "dev", base64.URLEncoding.EncodeToString(make([]byte, 32))})),
		"user in origin":    "https://user@hub.example/join#" + enc(payload{1, KindEnvironment, "dev", code}),
	}
	for name, raw := range cases {
		if _, err := Parse(raw); err == nil {
			t.Errorf("%s: Parse accepted %q", name, raw)
		}
	}
}

func TestParseHubOriginPlainHTTPOnlyForLoopback(t *testing.T) {
	allowed := map[string]string{
		"https remote":         "https://hub.example:8443/path?x=1#frag",
		"https private ip":     "https://10.0.0.5:8443",
		"http ipv4 loopback":   "http://127.0.0.1:8787/join?x=1",
		"http loopback class":  "http://127.20.30.40",
		"http localhost":       "http://localhost:8787",
		"http localhost case":  "http://LocalHost:8787",
		"http ipv6 loopback":   "http://[::1]:8787",
		"http mapped loopback": "http://[::ffff:127.0.0.1]:8787",
	}
	for name, raw := range allowed {
		got, err := ParseHubOrigin(raw)
		if err != nil {
			t.Errorf("%s: ParseHubOrigin(%q) error: %v", name, raw, err)
			continue
		}
		if strings.Contains(got, "/join") || strings.Contains(got, "?") || strings.Contains(got, "#") {
			t.Errorf("%s: ParseHubOrigin(%q) kept extra URL parts: %q", name, raw, got)
		}
	}
	refused := map[string]string{
		"remote name":           "http://hub.example",
		"remote name with port": "http://hub.example:8787",
		"private ipv4":          "http://10.0.0.5:8787",
		"public ipv4":           "http://203.0.113.9",
		"unspecified ipv4":      "http://0.0.0.0:8787",
		"unspecified ipv6":      "http://[::]:8787",
		"remote ipv6":           "http://[2001:db8::1]:8787",
		"loopback prefix name":  "http://127.0.0.1.hub.example",
		"localhost suffix name": "http://localhost.hub.example",
		"loopback name in user": "http://127.0.0.1@hub.example",
		"decimal loopback name": "http://2130706433",
	}
	for name, raw := range refused {
		if got, err := ParseHubOrigin(raw); err == nil {
			t.Errorf("%s: ParseHubOrigin(%q) = %q, want refusal", name, raw, got)
		}
	}
}
