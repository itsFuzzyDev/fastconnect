package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/itsFuzzyDev/fastconnect/internal/identity"
)

func testFingerprint(n int) string {
	return strings.Repeat(fmt.Sprintf("%02x", n), 32)
}

// storedPins reads the on-disk JSON directly, without the code under test.
func storedPins(t *testing.T, dir string) map[string]string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, pinsFileName))
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Environments map[string]string `json:"environments"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatalf("pins file is not the documented JSON shape: %v", err)
	}
	return raw.Environments
}

func TestPinStoresMergeAcrossInstances(t *testing.T) {
	dir := t.TempDir()
	first, err := loadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, err := loadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	devFP := testFingerprint(0xab)
	otherFP := testFingerprint(0xcd)

	if err := first.remember("dev", devFP); err != nil {
		t.Fatalf("first remember: %v", err)
	}
	// The second store loaded before dev was pinned. Its check must still see
	// the pin on disk and refuse a different listing.
	if _, pinned, err := second.check("dev", devFP); err != nil || !pinned {
		t.Fatalf("second check of the saved pin: pinned=%v err=%v", pinned, err)
	}
	if _, _, err := second.check("dev", otherFP); !isPinMismatch(err) {
		t.Fatalf("second check with another fingerprint: got %v, want pin mismatch", err)
	}
	// A writer with an older view must merge, not replace the file.
	if err := second.remember("other", otherFP); err != nil {
		t.Fatalf("second remember: %v", err)
	}
	environments := storedPins(t, dir)
	if len(environments) != 2 || environments["dev"] != devFP || environments["other"] != otherFP {
		t.Fatalf("pins after two writers: %v", environments)
	}
	third, err := loadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := third.remember("dev", otherFP); !isPinMismatch(err) {
		t.Fatalf("conflicting remember: got %v, want pin mismatch", err)
	}
	environments = storedPins(t, dir)
	if environments["dev"] != devFP {
		t.Fatalf("a refused remember changed the saved pin: %v", environments)
	}
}

func TestPinRememberSerializesWriters(t *testing.T) {
	dir := t.TempDir()
	const writers = 8
	stores := make([]*pinStore, writers)
	for i := range stores {
		p, err := loadPins(dir)
		if err != nil {
			t.Fatal(err)
		}
		stores[i] = p
	}
	var wg sync.WaitGroup
	errs := make(chan error, writers)
	for i, p := range stores {
		wg.Add(1)
		go func(i int, p *pinStore) {
			defer wg.Done()
			if err := p.remember(fmt.Sprintf("environment-%d", i), testFingerprint(i+1)); err != nil {
				errs <- err
			}
		}(i, p)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent remember: %v", err)
	}
	environments := storedPins(t, dir)
	if len(environments) != writers {
		t.Fatalf("pins saved = %d, want %d: %v", len(environments), writers, environments)
	}
	for i := 0; i < writers; i++ {
		name := fmt.Sprintf("environment-%d", i)
		if environments[name] != testFingerprint(i+1) {
			t.Errorf("pin %s = %q, want %q", name, environments[name], testFingerprint(i+1))
		}
	}
}

func TestReadPinsRefusesInvalidFile(t *testing.T) {
	validFP := testFingerprint(0xab)
	cases := map[string]string{
		"invalid JSON":          "{",
		"wrong field type":      `{"environments":[]}`,
		"invalid environment":   `{"environments":{"Bad_Name":"` + validFP + `"}}`,
		"invalid fingerprint":   `{"environments":{"dev":"not-a-fingerprint"}}`,
		"uppercase fingerprint": `{"environments":{"dev":"` + strings.ToUpper(validFP) + `"}}`,
	}
	for name, data := range cases {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, pinsFileName), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadPins(dir); err == nil {
			t.Errorf("%s: loadPins accepted %s", name, data)
		}
	}
}

func TestPinCheckRefusesInvalidListedFingerprint(t *testing.T) {
	p, err := loadPins(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, fp := range []string{"", "abc", strings.Repeat("A", 64), strings.Repeat("g", 64)} {
		if _, _, err := p.check("dev", fp); err == nil {
			t.Errorf("check accepted listed fingerprint %q", fp)
		}
	}
}

func TestPinForgetRemovesOnlyChosenEnvironment(t *testing.T) {
	dir := t.TempDir()
	p, err := loadPins(dir)
	if err != nil {
		t.Fatal(err)
	}
	devFP := testFingerprint(0x11)
	otherFP := testFingerprint(0x22)
	if err := p.remember("dev", devFP); err != nil {
		t.Fatal(err)
	}
	if err := p.remember("other", otherFP); err != nil {
		t.Fatal(err)
	}
	removed, err := p.forget("dev")
	if err != nil || !removed {
		t.Fatalf("forget dev: removed=%v err=%v", removed, err)
	}
	environments := storedPins(t, dir)
	if len(environments) != 1 || environments["other"] != otherFP {
		t.Fatalf("pins after forget = %v, want only other", environments)
	}
	info, err := os.Stat(filepath.Join(dir, pinsFileName))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("pins mode after forget = %o, want 600", info.Mode().Perm())
	}
	if removed, err := p.forget("dev"); err != nil || removed {
		t.Fatalf("repeat forget: removed=%v err=%v, want no change", removed, err)
	}
	newFP := testFingerprint(0x33)
	if _, pinned, err := p.check("dev", newFP); err != nil || pinned {
		t.Fatalf("check after forget: pinned=%v err=%v, want unpinned", pinned, err)
	}
	if err := p.remember("dev", newFP); err != nil {
		t.Fatalf("remember after forget: %v", err)
	}
	environments = storedPins(t, dir)
	if environments["dev"] != newFP || environments["other"] != otherFP {
		t.Fatalf("pins after new remember = %v", environments)
	}
}

func isPinMismatch(err error) bool {
	var mismatch *identity.PinMismatchError
	return errors.As(err, &mismatch)
}
