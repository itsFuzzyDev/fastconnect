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
		"empty":          "",
		"not a URL":      "nonsense",
		"wrong scheme":   "ftp://hub.example/join#" + enc(payload{1, KindEnvironment, "dev", code}),
		"wrong path":     "https://hub.example/other#" + enc(payload{1, KindEnvironment, "dev", code}),
		"code in query":  "https://hub.example/join?code=" + code,
		"no fragment":    "https://hub.example/join",
		"bad base64":     malformed("!!!notbase64!!!"),
		"bad JSON":       malformed(base64.RawURLEncoding.EncodeToString([]byte("nope"))),
		"bad version":    malformed(enc(payload{2, KindEnvironment, "dev", code})),
		"bad kind":       malformed(enc(payload{1, "admin", "dev", code})),
		"bad name":       malformed(enc(payload{1, KindEnvironment, "Dev", code})),
		"short code":     malformed(enc(payload{1, KindEnvironment, "dev", "abcd"})),
		"padded code":    malformed(enc(payload{1, KindEnvironment, "dev", base64.URLEncoding.EncodeToString(make([]byte, 32))})),
		"user in origin": "https://user@hub.example/join#" + enc(payload{1, KindEnvironment, "dev", code}),
	}
	for name, raw := range cases {
		if _, err := Parse(raw); err == nil {
			t.Errorf("%s: Parse accepted %q", name, raw)
		}
	}
}
