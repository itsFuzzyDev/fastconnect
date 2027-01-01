package identity

import (
	"strings"
	"testing"
)

const (
	vectorEnvFP = "cc32c694f55d245e1c09a6a8e30fbc754148e7243978aa30ce90be5c49fd4077"
	vectorDevFP = "b83b36ce398f453cd6bbf94095b76b3b265ec7494613954d4291ec314ee1da1f"
)

func TestPairingCodeKnownVectorAndBothSidesAgree(t *testing.T) {
	// Computed independently with Python hashlib over
	// SHA-256("fastconnect-pairing-code-v1\x00" || env || dev)[:8] mod 1000000.
	envSide, err := PairingCode(vectorEnvFP, vectorDevFP)
	if err != nil {
		t.Fatal(err)
	}
	devSide, err := PairingCode(vectorEnvFP, vectorDevFP)
	if err != nil {
		t.Fatal(err)
	}
	if envSide != "589883" || devSide != envSide {
		t.Fatalf("PairingCode = %q and %q, want 589883 on both sides", envSide, devSide)
	}
	if len(envSide) != 6 {
		t.Fatalf("code %q length = %d, want 6", envSide, len(envSide))
	}
	swapped, err := PairingCode(vectorDevFP, vectorEnvFP)
	if err != nil || swapped != "690456" {
		t.Fatalf("swapped order code = %q (%v), want 690456 (fixed order matters)", swapped, err)
	}
}

func TestPairingCodeKeepsLeadingZeros(t *testing.T) {
	const zeroDevFP = "0a563dcd8ddc9091fe8dde93f0c3a75034b965f0df697fd1012724aba776b04f"
	got, err := PairingCode(vectorEnvFP, zeroDevFP)
	if err != nil {
		t.Fatal(err)
	}
	if got != "012507" {
		t.Fatalf("PairingCode leading zero = %q, want 012507", got)
	}
}

func TestPairingCodeChangesWhenInputsChange(t *testing.T) {
	base, err := PairingCode(vectorEnvFP, vectorDevFP)
	if err != nil {
		t.Fatal(err)
	}
	otherEnv := strings.Repeat("00", 32)
	otherDev := strings.Repeat("ff", 32)
	c1, err := PairingCode(otherEnv, vectorDevFP)
	if err != nil {
		t.Fatal(err)
	}
	c2, err := PairingCode(vectorEnvFP, otherDev)
	if err != nil {
		t.Fatal(err)
	}
	if c1 == base || c2 == base {
		t.Fatalf("changing an input did not change the code: base=%s envChange=%s devChange=%s", base, c1, c2)
	}
}

func TestPairingCodeRejectsInvalidFingerprints(t *testing.T) {
	bad := []string{
		"",
		"1234",
		strings.Repeat("a", 63),
		strings.Repeat("a", 65),
		strings.Repeat("A", 64),
		strings.Repeat("g", 64),
		" " + strings.Repeat("a", 63),
	}
	for _, fp := range bad {
		if _, err := PairingCode(fp, vectorDevFP); err == nil {
			t.Errorf("PairingCode accepted invalid environment fingerprint %q", fp)
		}
		if _, err := PairingCode(vectorEnvFP, fp); err == nil {
			t.Errorf("PairingCode accepted invalid device fingerprint %q", fp)
		}
	}
}
