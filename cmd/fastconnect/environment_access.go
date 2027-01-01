package main

import (
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/itsFuzzyDev/fastconnect/internal/fsutil"
	"github.com/itsFuzzyDev/fastconnect/internal/identity"
	"github.com/itsFuzzyDev/fastconnect/internal/tunnel"
)

const (
	allowedClientsFileName = "allowed-clients.json"
	pendingClientsFileName = "pending-clients.json"
	// Pending refusals expire quickly and the list stays bounded so refused
	// connection floods cannot fill the disk or hide a real approval.
	pendingClientTTL  = 10 * time.Minute
	maxPendingClients = 64
)

// First byte on the inner TLS stream. The environment sends it before any
// target bytes, so the device can report a refusal before relaying data.
const (
	innerReady byte = iota
	innerDenyFingerprint
	innerDenyPort
)

type allowedClientsFile struct {
	Clients []string `json:"clients"`
}

func readAllowedClients(dir string) (map[string]bool, error) {
	path := filepath.Join(dir, allowedClientsFileName)
	data, ok, err := fsutil.ReadFile(path)
	if err != nil {
		return nil, err
	}
	clients := map[string]bool{}
	if !ok {
		return clients, nil
	}
	var f allowedClientsFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("allowlist %s is unreadable; refusing all clients: %w", path, err)
	}
	for _, fp := range f.Clients {
		if !identity.ValidFingerprint(fp) {
			return nil, fmt.Errorf("allowlist %s has an invalid fingerprint %q; refusing all clients", path, fp)
		}
		clients[fp] = true
	}
	return clients, nil
}

func lockExclusive(path string) (*os.File, error) {
	lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		lock.Close()
		return nil, err
	}
	return lock, nil
}

func unlockExclusive(lock *os.File) {
	_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	_ = lock.Close()
}

func changeAllowedClients(dir string, change func(map[string]bool) bool) (bool, error) {
	if err := fsutil.EnsureDir(dir); err != nil {
		return false, err
	}
	lock, err := lockExclusive(filepath.Join(dir, allowedClientsFileName+".lock"))
	if err != nil {
		return false, fmt.Errorf("lock allowlist: %w", err)
	}
	defer unlockExclusive(lock)

	clients, err := readAllowedClients(dir)
	if err != nil {
		return false, err
	}
	if !change(clients) {
		return false, nil
	}
	list := make([]string, 0, len(clients))
	for fp := range clients {
		list = append(list, fp)
	}
	sort.Strings(list)
	data, err := json.MarshalIndent(allowedClientsFile{Clients: list}, "", "  ")
	if err != nil {
		return false, err
	}
	path := filepath.Join(dir, allowedClientsFileName)
	if err := fsutil.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return false, fmt.Errorf("save allowlist: %w", err)
	}
	return true, nil
}

func addAllowedClient(dir, fingerprint string) (bool, error) {
	if !identity.ValidFingerprint(fingerprint) {
		return false, errors.New("fingerprint must be 64 lowercase hex characters")
	}
	return changeAllowedClients(dir, func(clients map[string]bool) bool {
		if clients[fingerprint] {
			return false
		}
		clients[fingerprint] = true
		return true
	})
}

func removeAllowedClient(dir, fingerprint string) (bool, error) {
	if !identity.ValidFingerprint(fingerprint) {
		return false, errors.New("fingerprint must be 64 lowercase hex characters")
	}
	return changeAllowedClients(dir, func(clients map[string]bool) bool {
		if !clients[fingerprint] {
			return false
		}
		delete(clients, fingerprint)
		return true
	})
}

type pendingClient struct {
	Fingerprint string    `json:"fingerprint"`
	RefusedAt   time.Time `json:"refused_at"`
}

type pendingClientsFile struct {
	Pending []pendingClient `json:"pending"`
}

// readPendingClients validates the whole file. Callers must hold the pending
// lock. Corrupt contents return an error so code approval fails closed.
func readPendingClients(dir string) ([]pendingClient, error) {
	path := filepath.Join(dir, pendingClientsFileName)
	data, ok, err := fsutil.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, nil
	}
	var f pendingClientsFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("pending client file %s is unreadable; refusing code approval: %w", path, err)
	}
	if len(f.Pending) > maxPendingClients {
		return nil, fmt.Errorf("pending client file %s has more than %d entries; refusing code approval", path, maxPendingClients)
	}
	seen := make(map[string]bool, len(f.Pending))
	for _, c := range f.Pending {
		if !identity.ValidFingerprint(c.Fingerprint) || c.RefusedAt.IsZero() || seen[c.Fingerprint] {
			return nil, fmt.Errorf("pending client file %s has an invalid or duplicate entry; refusing code approval", path)
		}
		seen[c.Fingerprint] = true
	}
	return f.Pending, nil
}

func writePendingClients(dir string, list []pendingClient) error {
	if list == nil {
		list = []pendingClient{}
	}
	data, err := json.MarshalIndent(pendingClientsFile{Pending: list}, "", "  ")
	if err != nil {
		return err
	}
	path := filepath.Join(dir, pendingClientsFileName)
	if err := fsutil.WriteFile(path, append(data, '\n'), 0o600); err != nil {
		return fmt.Errorf("save pending clients: %w", err)
	}
	return nil
}

func pendingEntryUnexpired(c pendingClient, now time.Time) bool {
	age := now.Sub(c.RefusedAt)
	return age >= 0 && age < pendingClientTTL
}

// recordPendingClient stores one refused device fingerprint and its refusal
// time. Reconnecting the same device refreshes its entry without duplicates.
// A corrupt existing file is left untouched and reported.
func recordPendingClient(dir, fingerprint string, now time.Time) error {
	if !identity.ValidFingerprint(fingerprint) {
		return errors.New("fingerprint must be 64 lowercase hex characters")
	}
	if err := fsutil.EnsureDir(dir); err != nil {
		return err
	}
	lock, err := lockExclusive(filepath.Join(dir, pendingClientsFileName+".lock"))
	if err != nil {
		return fmt.Errorf("lock pending clients: %w", err)
	}
	defer unlockExclusive(lock)

	list, err := readPendingClients(dir)
	if err != nil {
		return err
	}
	next := make([]pendingClient, 0, len(list)+1)
	for _, c := range list {
		if pendingEntryUnexpired(c, now) && c.Fingerprint != fingerprint {
			next = append(next, c)
		}
	}
	next = append(next, pendingClient{Fingerprint: fingerprint, RefusedAt: now.UTC().Truncate(time.Second)})
	if len(next) > maxPendingClients {
		next = next[len(next)-maxPendingClients:]
	}
	return writePendingClients(dir, next)
}

// removePendingClient drops pending records for fingerprint under the pending
// lock. It rewrites the file only when a record was removed. Call it without
// holding the allowlist lock.
func removePendingClient(dir, fingerprint string) (bool, error) {
	if err := fsutil.EnsureDir(dir); err != nil {
		return false, err
	}
	lock, err := lockExclusive(filepath.Join(dir, pendingClientsFileName+".lock"))
	if err != nil {
		return false, fmt.Errorf("lock pending clients: %w", err)
	}
	defer unlockExclusive(lock)

	list, err := readPendingClients(dir)
	if err != nil {
		return false, err
	}
	next := make([]pendingClient, 0, len(list))
	removed := false
	for _, c := range list {
		if c.Fingerprint == fingerprint {
			removed = true
			continue
		}
		next = append(next, c)
	}
	if !removed {
		return false, nil
	}
	return true, writePendingClients(dir, next)
}

func validPairingCode(code string) bool {
	if len(code) != 6 {
		return false
	}
	for i := 0; i < len(code); i++ {
		if code[i] < '0' || code[i] > '9' {
			return false
		}
	}
	return true
}

// allowPendingCode approves the single unexpired pending device that matches
// code for this environment identity. It holds the pending lock across both
// the allowlist update and the pending record removal. It never allows more
// than one fingerprint for a code.
func allowPendingCode(dir, code string, now time.Time) (string, bool, error) {
	if !validPairingCode(code) {
		return "", false, errors.New("pairing code must be exactly six digits (0-9)")
	}
	envID, err := identity.Load(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, fmt.Errorf("no environment identity in %s; run code approval on an enrolled environment state directory", dir)
	}
	if err != nil {
		return "", false, err
	}
	if err := fsutil.EnsureDir(dir); err != nil {
		return "", false, err
	}
	lock, err := lockExclusive(filepath.Join(dir, pendingClientsFileName+".lock"))
	if err != nil {
		return "", false, fmt.Errorf("lock pending clients: %w", err)
	}
	defer unlockExclusive(lock)

	list, err := readPendingClients(dir)
	if err != nil {
		return "", false, err
	}
	matches := map[string]bool{}
	for _, c := range list {
		if !pendingEntryUnexpired(c, now) {
			continue
		}
		cCode, err := identity.PairingCode(envID.Fingerprint, c.Fingerprint)
		if err != nil {
			return "", false, err
		}
		if cCode == code {
			matches[c.Fingerprint] = true
		}
	}
	if len(matches) == 0 {
		return "", false, fmt.Errorf("no unexpired pending device matches code %s (codes expire after 10 minutes; ask the device to connect again or use its full fingerprint)", code)
	}
	if len(matches) > 1 {
		fps := make([]string, 0, len(matches))
		for fp := range matches {
			fps = append(fps, fp)
		}
		sort.Strings(fps)
		return "", false, fmt.Errorf("pairing code %s is ambiguous: it matches %d pending devices (%s); allow one device with fastconnect environment allow FINGERPRINT instead", code, len(matches), strings.Join(fps, ", "))
	}
	var fp string
	for matched := range matches {
		fp = matched
	}
	added, err := addAllowedClient(dir, fp)
	if err != nil {
		return "", false, err
	}
	remaining := make([]pendingClient, 0, len(list))
	for _, c := range list {
		if pendingEntryUnexpired(c, now) && c.Fingerprint != fp {
			remaining = append(remaining, c)
		}
	}
	if err := writePendingClients(dir, remaining); err != nil {
		return fp, added, fmt.Errorf("device %s is allowed, but its pending record could not be removed: %w", fp, err)
	}
	return fp, added, nil
}

// checkEnvironmentAccessUser refuses local allowlist edits and reads as root.
// Root would use /root paths or leave root-owned 0600 files in a user state dir.
func checkEnvironmentAccessUser(euid int) error {
	if euid == 0 {
		return errors.New("refusing to run environment allow, remove or clients as root: run it as the normal user that runs the environment service, without sudo")
	}
	return nil
}

func parseAllowPorts(raw string) (map[int]bool, error) {
	if raw == "" {
		return nil, nil
	}
	ports := map[int]bool{}
	for _, part := range strings.Split(raw, ",") {
		part = strings.TrimSpace(part)
		port, err := strconv.Atoi(part)
		if err != nil || port < 1 || port > 65535 || strconv.Itoa(port) != part {
			return nil, fmt.Errorf("invalid --allow-ports value %q: use comma-separated ports from 1 to 65535", raw)
		}
		ports[port] = true
	}
	return ports, nil
}

func sendInnerStatus(conn *tls.Conn, status byte) error {
	if err := conn.SetWriteDeadline(time.Now().Add(tunnel.HandshakeTimeout)); err != nil {
		return err
	}
	_, err := conn.Write([]byte{status})
	_ = conn.SetWriteDeadline(time.Time{})
	return err
}

func readInnerStatus(conn *tls.Conn) (byte, error) {
	var buf [1]byte
	if err := conn.SetReadDeadline(time.Now().Add(tunnel.HandshakeTimeout)); err != nil {
		return 0, err
	}
	_, err := io.ReadFull(conn, buf[:])
	_ = conn.SetReadDeadline(time.Time{})
	return buf[0], err
}
