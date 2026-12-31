package invite

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"
)

const (
	// KindEnvironment and KindClient are the two invite kinds.
	KindEnvironment = "environment"
	KindClient      = "client"

	// SecretBytes is the entropy in an invite code.
	SecretBytes = 32
	version     = 1
)

// Invite is a one-time enrollment link. The code travels only in the URL fragment.
type Invite struct {
	Hub  string
	Kind string
	Name string
	Code string
}

type payload struct {
	Version int    `json:"v"`
	Kind    string `json:"kind"`
	Name    string `json:"name"`
	Code    string `json:"code"`
}

// ValidName reports whether name is 1-32 chars of lowercase letters, digits or
// hyphens, starting with a letter or digit.
func ValidName(name string) bool {
	if len(name) < 1 || len(name) > 32 {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case c == '-' && i > 0:
		default:
			return false
		}
	}
	return true
}

// ValidCode reports whether code is a 32-byte base64url value without padding.
func ValidCode(code string) bool {
	raw, err := base64.RawURLEncoding.DecodeString(code)
	return err == nil && len(raw) == SecretBytes
}

// NewSecret returns 32 random bytes as unpadded base64url.
func NewSecret() (string, error) {
	b := make([]byte, SecretBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// ParseHubOrigin returns scheme://host for an http or https URL, dropping any
// path, query or fragment. Plain http is allowed only for a loopback host.
func ParseHubOrigin(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid hub URL: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return "", errors.New("hub URL must start with http:// or https://")
	}
	if u.Host == "" {
		return "", errors.New("hub URL has no host")
	}
	if u.User != nil {
		return "", errors.New("hub URL must not contain a user name or password")
	}
	if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
		return "", errors.New("plain http hub URL is allowed only for a loopback host (localhost, 127.0.0.0/8 or ::1); use https:// for a remote hub")
	}
	return u.Scheme + "://" + u.Host, nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// New builds a validated invite for hubOrigin.
func New(hubOrigin, kind, name, code string) (Invite, error) {
	origin, err := ParseHubOrigin(hubOrigin)
	if err != nil {
		return Invite{}, err
	}
	inv := Invite{Hub: origin, Kind: kind, Name: name, Code: code}
	if err := inv.validate(); err != nil {
		return Invite{}, err
	}
	return inv, nil
}

func (inv Invite) validate() error {
	if inv.Kind != KindEnvironment && inv.Kind != KindClient {
		return fmt.Errorf("unknown invite kind %q", inv.Kind)
	}
	if !ValidName(inv.Name) {
		return fmt.Errorf("invalid name %q: use 1-32 lowercase letters, digits or hyphens, starting with a letter or digit", inv.Name)
	}
	if !ValidCode(inv.Code) {
		return errors.New("invite code is malformed")
	}
	return nil
}

func (inv Invite) fragment() (string, error) {
	if err := inv.validate(); err != nil {
		return "", err
	}
	data, err := json.Marshal(payload{Version: version, Kind: inv.Kind, Name: inv.Name, Code: inv.Code})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}

// URL returns the full invite link. The code sits only after the '#'.
func (inv Invite) URL() (string, error) {
	origin, err := ParseHubOrigin(inv.Hub)
	if err != nil {
		return "", err
	}
	frag, err := inv.fragment()
	if err != nil {
		return "", err
	}
	return origin + "/join#" + frag, nil
}

// Parse reads an invite URL produced by URL. The hub origin comes from the URL;
// the kind, name and code come from the fragment.
func Parse(raw string) (Invite, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return Invite{}, errors.New("invalid invite URL")
	}
	origin, err := ParseHubOrigin(raw)
	if err != nil {
		return Invite{}, err
	}
	if u.Path != "/join" {
		return Invite{}, errors.New("invalid invite URL: missing /join")
	}
	if u.RawQuery != "" {
		return Invite{}, errors.New("invalid invite URL: invite codes belong in the fragment, not the query")
	}
	if u.Fragment == "" {
		return Invite{}, errors.New("invalid invite URL: no invite code in fragment")
	}
	data, err := base64.RawURLEncoding.DecodeString(u.Fragment)
	if err != nil {
		return Invite{}, errors.New("invalid invite URL: fragment is not base64url")
	}
	var p payload
	if err := json.Unmarshal(data, &p); err != nil {
		return Invite{}, errors.New("invalid invite URL: fragment is not an invite payload")
	}
	if p.Version != version {
		return Invite{}, fmt.Errorf("unsupported invite version %d", p.Version)
	}
	inv := Invite{Hub: origin, Kind: p.Kind, Name: p.Name, Code: p.Code}
	if err := inv.validate(); err != nil {
		return Invite{}, err
	}
	return inv, nil
}
