package main

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/itsFuzzyDev/fastconnect/internal/identity"
)

func testFingerprint(n int) string {
	return strings.Repeat(fmt.Sprintf("%02x", n), 32)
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
	environments, err := readPins(filepath.Join(dir, pinsFileName))
	if err != nil {
		t.Fatal(err)
	}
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
	environments, err = readPins(filepath.Join(dir, pinsFileName))
	if err != nil {
		t.Fatal(err)
	}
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
	environments, err := readPins(filepath.Join(dir, pinsFileName))
	if err != nil {
		t.Fatal(err)
	}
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

func isPinMismatch(err error) bool {
	var mismatch *identity.PinMismatchError
	return errors.As(err, &mismatch)
}
