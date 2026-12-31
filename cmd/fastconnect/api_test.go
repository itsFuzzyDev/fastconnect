package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadConfigRefusesPlainHTTPRemoteHub(t *testing.T) {
	cases := []struct {
		name    string
		hub     string
		wantErr bool
	}{
		{"https remote", "https://hub.example:8443", false},
		{"https private address", "https://10.0.0.5:8443", false},
		{"http ipv4 loopback", "http://127.0.0.1:8787", false},
		{"http localhost", "http://localhost:8787", false},
		{"http ipv6 loopback", "http://[::1]:8787", false},
		{"http remote name", "http://hub.example", true},
		{"http private address", "http://10.0.0.5:8787", true},
		{"http public address", "http://203.0.113.9:8787", true},
		{"http loopback lookalike", "http://127.0.0.1.hub.example", true},
		{"http all interfaces", "http://0.0.0.0:8787", true},
		{"wrong scheme", "ftp://hub.example", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), configFileName)
			want := savedConfig{Hub: tc.hub, Name: "dev", Token: "test-token"}
			if err := saveConfig(path, want); err != nil {
				t.Fatal(err)
			}
			got, err := loadConfig(path)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("loadConfig accepted saved hub %q, got %+v", tc.hub, got)
				}
				if !strings.Contains(err.Error(), "invalid hub URL") {
					t.Fatalf("loadConfig error for %q = %v, want invalid hub URL context", tc.hub, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("loadConfig refused saved hub %q: %v", tc.hub, err)
			}
			if got != want {
				t.Fatalf("loadConfig = %+v, want %+v", got, want)
			}
		})
	}
}
