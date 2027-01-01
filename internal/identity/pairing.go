package identity

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
)

// pairingCodeLabel domain-separates pairing codes from other SHA-256 uses. The
// trailing NUL byte separates the ASCII label from the binary fingerprints.
const pairingCodeLabel = "fastconnect-pairing-code-v1\x00"

// PairingCode derives a six-digit code from the environment certificate
// fingerprint and the device certificate fingerprint, in that order. Both
// sides compute it locally after the pinned TLS 1.3 handshake, so it never
// travels on the wire. A code only names a recent refused connection attempt
// stored on the environment; it never grants access by itself.
func PairingCode(environmentFingerprint, deviceFingerprint string) (string, error) {
	if !ValidFingerprint(environmentFingerprint) {
		return "", errors.New("identity: invalid environment fingerprint for pairing code")
	}
	if !ValidFingerprint(deviceFingerprint) {
		return "", errors.New("identity: invalid device fingerprint for pairing code")
	}
	envRaw, err := hex.DecodeString(environmentFingerprint)
	if err != nil {
		return "", fmt.Errorf("identity: decode environment fingerprint: %w", err)
	}
	devRaw, err := hex.DecodeString(deviceFingerprint)
	if err != nil {
		return "", fmt.Errorf("identity: decode device fingerprint: %w", err)
	}
	h := sha256.New()
	_, _ = h.Write([]byte(pairingCodeLabel))
	_, _ = h.Write(envRaw)
	_, _ = h.Write(devRaw)
	sum := h.Sum(nil)
	n := binary.BigEndian.Uint64(sum[:8]) % 1_000_000
	return fmt.Sprintf("%06d", n), nil
}
