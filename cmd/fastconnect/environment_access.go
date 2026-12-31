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

const allowedClientsFileName = "allowed-clients.json"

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

func changeAllowedClients(dir string, change func(map[string]bool) bool) (bool, error) {
	if err := fsutil.EnsureDir(dir); err != nil {
		return false, err
	}
	lockPath := filepath.Join(dir, allowedClientsFileName+".lock")
	lock, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return false, fmt.Errorf("lock allowlist: %w", err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return false, fmt.Errorf("lock allowlist: %w", err)
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)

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
