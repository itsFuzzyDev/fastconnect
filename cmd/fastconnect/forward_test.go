package main

import (
	"errors"
	"fmt"
	"net"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/itsFuzzyDev/fastconnect/internal/identity"
)

func TestParsePortPairs(t *testing.T) {
	cases := []struct {
		name    string
		specs   []string
		want    []portPair
		wantErr string
	}{
		{name: "single pair", specs: []string{"8080:3000"}, want: []portPair{{8080, 3000}}},
		{
			name:  "multiple pairs",
			specs: []string{"2222:22", "8080:3000", "9090:9000"},
			want:  []portPair{{2222, 22}, {8080, 3000}, {9090, 9000}},
		},
		{
			name:  "repeated local zero",
			specs: []string{"0:22", "0:3000", "0:22"},
			want:  []portPair{{0, 22}, {0, 3000}, {0, 22}},
		},
		{
			name:  "same remote on different locals",
			specs: []string{"8080:3000", "8081:3000"},
			want:  []portPair{{8080, 3000}, {8081, 3000}},
		},
		{name: "no pairs", specs: nil, wantErr: "pair"},
		{name: "duplicate explicit local", specs: []string{"8080:3000", "8080:3001"}, wantErr: "duplicate local port 8080"},
		{name: "duplicate explicit local not adjacent", specs: []string{"8080:3000", "9090:9000", "8080:22"}, wantErr: "duplicate local port 8080"},
		{name: "duplicate explicit local after zero", specs: []string{"0:3000", "8080:3001", "8080:3002"}, wantErr: "duplicate local port 8080"},
		{name: "missing colon in later pair", specs: []string{"8080:3000", "9090"}, wantErr: `invalid port pair "9090"`},
		{name: "missing local port", specs: []string{":3000"}, wantErr: "local port"},
		{name: "missing remote port in later pair", specs: []string{"8080:3000", "9090:"}, wantErr: "remote port"},
		{name: "extra colon", specs: []string{"8080:3000:22"}, wantErr: "remote port"},
		{name: "remote port zero", specs: []string{"8080:0"}, wantErr: "remote port"},
		{name: "local port above range", specs: []string{"65536:3000"}, wantErr: "local port"},
		{name: "remote port above range in later pair", specs: []string{"8080:3000", "8081:70000"}, wantErr: "8081:70000"},
		{name: "non numeric local", specs: []string{"http:3000"}, wantErr: "local port"},
		{name: "empty pair", specs: []string{""}, wantErr: `invalid port pair ""`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := parsePortPairs(tc.specs)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("parsePortPairs(%v) error = %v, want substring %q", tc.specs, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("parsePortPairs(%v): %v", tc.specs, err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("parsePortPairs(%v) = %v, want %v", tc.specs, got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Fatalf("parsePortPairs(%v)[%d] = %+v, want %+v", tc.specs, i, got[i], tc.want[i])
				}
			}
		})
	}
}

// forwardTestState writes a valid local client state so runForward reaches pair
// validation and binding. Nothing dials cfg.Hub in these tests.
func forwardTestState(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if _, err := identity.LoadOrCreate(dir, "client"); err != nil {
		t.Fatal(err)
	}
	err := saveConfig(filepath.Join(dir, configFileName), savedConfig{
		Hub:   "http://127.0.0.1:1",
		Name:  "me",
		Token: "test-device-token",
	})
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func freeLoopbackPort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return port
}

func assertPortClosed(t *testing.T, port int) {
	t.Helper()
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatalf("local port %d is still bound: %v", port, err)
	}
	ln.Close()
}

// runForwardSync runs runForward with a timeout so a broken validation path that
// enters the accept loop fails instead of hanging the test.
func runForwardSync(t *testing.T, args []string) (string, error) {
	t.Helper()
	done := make(chan error, 1)
	out, err := captureStdout(t, func() error {
		go func() { done <- runForward(args) }()
		select {
		case err := <-done:
			return err
		case <-time.After(5 * time.Second):
			return errors.New("runForward did not return")
		}
	})
	return out, err
}

func TestForwardInvalidPairsOpenNoListener(t *testing.T) {
	dir := forwardTestState(t)
	cases := []struct {
		name  string
		check func(freePort int) (pairs []string, wantErr string)
	}{
		{
			name: "malformed second pair",
			check: func(p int) ([]string, string) {
				return []string{fmt.Sprintf("%d:3000", p), "bad-pair"}, "bad-pair"
			},
		},
		{
			name: "missing remote port in third pair",
			check: func(p int) ([]string, string) {
				return []string{"0:22", fmt.Sprintf("%d:3000", p), "9090:"}, "remote port"
			},
		},
		{
			name: "duplicate explicit local in later pair",
			check: func(p int) ([]string, string) {
				return []string{fmt.Sprintf("%d:3000", p), "0:3000", fmt.Sprintf("%d:3001", p)}, fmt.Sprintf("duplicate local port %d", p)
			},
		},
		{
			name: "remote port zero in later pair",
			check: func(p int) ([]string, string) {
				return []string{fmt.Sprintf("%d:3000", p), "8080:0"}, "remote port"
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			freePort := freeLoopbackPort(t)
			pairArgs, wantErr := tc.check(freePort)
			args := append([]string{"dev"}, pairArgs...)
			args = append(args, "--state", dir)
			out, err := runForwardSync(t, args)
			if err == nil || !strings.Contains(err.Error(), wantErr) {
				t.Fatalf("runForward(%v) error = %v, want substring %q", args, err, wantErr)
			}
			if out != "" {
				t.Fatalf("runForward printed %q for invalid pairs, want nothing", out)
			}
			assertPortClosed(t, freePort)
		})
	}

	out, err := runForwardSync(t, []string{"dev", "--state", dir})
	if err == nil || !strings.Contains(err.Error(), "usage: fastconnect forward ENVIRONMENT LOCAL_PORT:REMOTE_PORT [LOCAL_PORT:REMOTE_PORT ...]") {
		t.Fatalf("runForward without pairs error = %v, want usage", err)
	}
	if out != "" {
		t.Fatalf("runForward without pairs printed %q, want nothing", out)
	}
}

func TestForwardBusyLocalPortClosesEarlierListeners(t *testing.T) {
	dir := forwardTestState(t)
	blocker, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer blocker.Close()
	busyPort := blocker.Addr().(*net.TCPAddr).Port

	cases := []struct {
		name  string
		pairs func(freePort, busyPort int) []string
	}{
		{
			name: "busy second pair closes first",
			pairs: func(freePort, busyPort int) []string {
				return []string{fmt.Sprintf("%d:3000", freePort), fmt.Sprintf("%d:3001", busyPort)}
			},
		},
		{
			name: "busy third pair closes port zero and explicit pair",
			pairs: func(freePort, busyPort int) []string {
				return []string{"0:3000", fmt.Sprintf("%d:3000", freePort), fmt.Sprintf("%d:3002", busyPort)}
			},
		},
		{
			name: "busy first pair binds nothing",
			pairs: func(freePort, busyPort int) []string {
				return []string{fmt.Sprintf("%d:3000", busyPort), fmt.Sprintf("%d:3001", freePort)}
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			freePort := freeLoopbackPort(t)
			pairArgs := tc.pairs(freePort, busyPort)
			args := append([]string{"dev"}, pairArgs...)
			args = append(args, "--state", dir)
			out, err := runForwardSync(t, args)
			if err == nil || !strings.Contains(err.Error(), strconv.Itoa(busyPort)) {
				t.Fatalf("runForward(%v) error = %v, want error naming busy port %d", args, err, busyPort)
			}
			if out != "" {
				t.Fatalf("runForward printed %q when a bind failed, want nothing", out)
			}
			assertPortClosed(t, freePort)
		})
	}
}

func TestForwardHelpDescribesMultiplePairs(t *testing.T) {
	for name, text := range map[string]string{"forwardHelp": forwardHelp, "usageText": usageText} {
		if !strings.Contains(text, "LOCAL_PORT:REMOTE_PORT [LOCAL_PORT:REMOTE_PORT ...]") {
			t.Errorf("%s is missing the repeated pair syntax:\n%s", name, text)
		}
	}
	if !strings.Contains(forwardHelp, "All pairs target this environment") {
		t.Errorf("forwardHelp does not say all pairs target one environment:\n%s", forwardHelp)
	}
	if !strings.Contains(forwardHelp, "fastconnect forward my-environment 2222:22 8080:3000") {
		t.Errorf("forwardHelp has no multi-pair example:\n%s", forwardHelp)
	}
}
