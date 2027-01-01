package main

import (
	"io"
	"os"
	"strings"
	"testing"
)

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	runErr := fn()
	os.Stdout = old
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	return string(out), runErr
}

func TestEveryCommandHasHelp(t *testing.T) {
	commands := []string{
		"hub", "add-environment", "add-client", "remove-environment", "remove-client",
		"environment", "login", "fingerprint", "environments", "forward", "forget-pin",
	}
	for _, cmd := range commands {
		t.Run(cmd, func(t *testing.T) {
			for _, flag := range []string{"--help", "-h"} {
				out, err := captureStdout(t, func() error { return run(cmd, []string{flag}) })
				if err != nil {
					t.Fatalf("%s %s: %v", cmd, flag, err)
				}
				if want := commandHelp[cmd]; out != want {
					t.Fatalf("%s %s printed the wrong help:\n%s", cmd, flag, out)
				}
				if !strings.Contains(out, "Usage:\n  fastconnect "+cmd) {
					t.Fatalf("%s help has no usage line:\n%s", cmd, out)
				}
			}
			// A help request must win over other arguments and must not run the command.
			out, err := captureStdout(t, func() error { return run(cmd, []string{"not-a-real-invite", "--state", "/must-not-be-used", "--help"}) })
			if err != nil {
				t.Fatalf("%s with extra args: %v", cmd, err)
			}
			if out != commandHelp[cmd] {
				t.Fatalf("%s with extra args printed the wrong help:\n%s", cmd, out)
			}
		})
	}
}

func TestEnvironmentAccessHelp(t *testing.T) {
	for _, sub := range []string{"allow", "remove", "clients"} {
		t.Run(sub, func(t *testing.T) {
			want := commandHelp["environment "+sub]
			for _, args := range [][]string{{sub, "--help"}, {sub, "-h"}, {"--help", sub}} {
				out, err := captureStdout(t, func() error { return run("environment", args) })
				if err != nil {
					t.Fatalf("environment %v: %v", args, err)
				}
				if out != want {
					t.Fatalf("environment %v printed the wrong help:\n%s", args, out)
				}
			}
		})
	}
	// Flag values that happen to match access command names are not help topics.
	for _, args := range [][]string{
		{"--state", "clients", "--help"},
		{"--state=allow", "--help"},
		{"--allow-ports", "remove", "--help"},
		{"--allow-ports=clients", "--help"},
		{"--code", "allow", "--help"},
		{"--code=clients", "--help"},
	} {
		out, err := captureStdout(t, func() error { return run("environment", args) })
		if err != nil {
			t.Fatalf("environment %v: %v", args, err)
		}
		if out != environmentHelp {
			t.Fatalf("environment %v printed the wrong help:\n%s", args, out)
		}
	}
}

func TestHelpCommandSelectsTopic(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{nil, usageText},
		{[]string{"forward"}, commandHelp["forward"]},
		{[]string{"environment", "allow"}, commandHelp["environment allow"]},
		{[]string{"environment", "remove"}, commandHelp["environment remove"]},
		{[]string{"environment", "clients"}, commandHelp["environment clients"]},
	}
	for _, tc := range cases {
		out, err := captureStdout(t, func() error { return run("help", tc.args) })
		if err != nil {
			t.Fatalf("help %v: %v", tc.args, err)
		}
		if out != tc.want {
			t.Fatalf("help %v printed the wrong text:\n%s", tc.args, out)
		}
	}
	out, err := captureStdout(t, func() error { return run("--help", []string{"environment", "remove"}) })
	if err != nil {
		t.Fatalf("--help environment remove: %v", err)
	}
	if out != commandHelp["environment remove"] {
		t.Fatalf("--help environment remove printed:\n%s", out)
	}
}

func TestHelpRejectsUnknownTopic(t *testing.T) {
	for _, args := range [][]string{{"not-a-command"}, {"environment", "not-a-command"}, {"forward", "extra"}} {
		out, err := captureStdout(t, func() error { return run("help", args) })
		if err == nil || !strings.Contains(err.Error(), "unknown help topic") {
			t.Fatalf("help %v error = %v, want unknown help topic", args, err)
		}
		if out != "" {
			t.Fatalf("help %v printed text with its error: %q", args, out)
		}
	}
	out, err := captureStdout(t, func() error { return run("not-a-command", []string{"--help"}) })
	if err == nil || !strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("unknown command help error = %v, want unknown command", err)
	}
	if out != "" {
		t.Fatalf("unknown command help printed text with its error: %q", out)
	}
	out, err = captureStdout(t, func() error { return run("help", []string{"--bogus"}) })
	if err == nil || !strings.Contains(err.Error(), "usage: fastconnect help") {
		t.Fatalf("bad help flag error = %v, want usage", err)
	}
	if out != "" {
		t.Fatalf("bad help flag printed text with its error: %q", out)
	}
}
