package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"time"

	"github.com/itsFuzzyDev/fastconnect/internal/fsutil"
	"github.com/itsFuzzyDev/fastconnect/internal/identity"
	"github.com/itsFuzzyDev/fastconnect/internal/invite"
)

// runAddInvite implements add-environment and add-client. It asks the hub for a
// one-time invite and prints the link. The invite code stays in the URL fragment.
func runAddInvite(kind string, args []string) error {
	p, err := parseFlags(args, []string{"hub", "admin", "state"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return fmt.Errorf("usage: fastconnect add-%s NAME --hub URL --admin TOKEN", kind)
	}
	name := p.pos[0]
	if !invite.ValidName(name) {
		return errors.New("invalid name: use 1-32 lowercase letters, digits or hyphens, starting with a letter or digit")
	}
	origin, err := invite.ParseHubOrigin(p.vals["hub"])
	if err != nil {
		return err
	}
	admin := p.vals["admin"]
	if admin == "" {
		admin = os.Getenv("FASTCONNECT_ADMIN_TOKEN")
	}
	if admin == "" {
		return errors.New("an admin token is required: pass --admin TOKEN or set FASTCONNECT_ADMIN_TOKEN")
	}
	path := "/v1/environments"
	if kind == invite.KindClient {
		path = "/v1/clients"
	}
	var resp inviteResponse
	body := map[string]string{"name": name}
	if err := apiJSON(context.Background(), http.MethodPost, origin+path, admin, body, &resp); err != nil {
		return err
	}
	inv, err := invite.New(origin, kind, resp.Name, resp.Code)
	if err != nil {
		return fmt.Errorf("hub returned an unusable invite: %w", err)
	}
	link, err := inv.URL()
	if err != nil {
		return err
	}
	fmt.Printf("invite: %s\n", link)
	fmt.Printf("expires: %s\n", resp.ExpiresAt.Format(time.RFC3339))
	if kind == invite.KindEnvironment {
		fmt.Printf("run on the environment:\n  fastconnect environment '%s'\n", link)
	} else {
		fmt.Printf("run on the device:\n  fastconnect login '%s'\n", link)
	}
	return nil
}

// runRemove deletes one enrolled environment or client through the hub admin API.
func runRemove(kind string, args []string) error {
	p, err := parseFlags(args, []string{"hub", "admin"}, nil)
	if err != nil {
		return err
	}
	command := "remove-" + kind
	if len(p.pos) != 1 {
		return fmt.Errorf("usage: fastconnect %s NAME --hub URL [--admin TOKEN]", command)
	}
	name := p.pos[0]
	if !invite.ValidName(name) {
		return errors.New("invalid name: use 1-32 lowercase letters, digits or hyphens, starting with a letter or digit")
	}
	origin, err := invite.ParseHubOrigin(p.vals["hub"])
	if err != nil {
		return err
	}
	admin := p.vals["admin"]
	if admin == "" {
		admin = os.Getenv("FASTCONNECT_ADMIN_TOKEN")
	}
	if admin == "" {
		return errors.New("an admin token is required: pass --admin TOKEN or set FASTCONNECT_ADMIN_TOKEN")
	}
	path := "/v1/environments/"
	if kind == invite.KindClient {
		path = "/v1/clients/"
	}
	var resp struct {
		Removed string `json:"removed"`
	}
	if err := apiJSON(context.Background(), http.MethodDelete, origin+path+url.PathEscape(name), admin, nil, &resp); err != nil {
		return err
	}
	if resp.Removed != name {
		return fmt.Errorf("hub reported removing %q instead of %q", resp.Removed, name)
	}
	fmt.Printf("removed %s %q from %s\n", kind, name, origin)
	return nil
}

// runLogin enrolls this device with a client invite and saves its config.
func runLogin(args []string) error {
	p, err := parseFlags(args, []string{"state"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return errors.New("usage: fastconnect login '<invite>' [--state DIR]")
	}
	inv, err := invite.Parse(p.pos[0])
	if err != nil {
		return err
	}
	if inv.Kind != invite.KindClient {
		return errors.New("that is an environment invite; run fastconnect environment '<invite>' on the environment instead")
	}
	dir, err := stateDir("client", p.vals["state"])
	if err != nil {
		return err
	}
	cfgPath := filepath.Join(dir, configFileName)
	if _, exists, err := fsutil.ReadFile(cfgPath); err != nil {
		return err
	} else if exists {
		return fmt.Errorf("state dir %s already has a logged-in client; refusing to enroll it again", dir)
	}
	id, err := identity.LoadOrCreate(dir, "fastconnect-client:"+inv.Name)
	if err != nil {
		return err
	}
	token, err := enroll(context.Background(), inv.Hub, invite.KindClient, inv.Name, inv.Code, id.Fingerprint)
	if err != nil {
		return fmt.Errorf("login refused: %w", err)
	}
	cfg := savedConfig{Hub: inv.Hub, Name: inv.Name, Token: token}
	if err := saveConfig(cfgPath, cfg); err != nil {
		return err
	}
	fmt.Printf("logged in as %q on %s\n", inv.Name, inv.Hub)
	fmt.Printf("device fingerprint: %s\n", id.Fingerprint)
	return nil
}

// runFingerprint prints the full certificate fingerprint of the logged-in device.
func runFingerprint(args []string) error {
	p, err := parseFlags(args, []string{"state"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) != 0 {
		return errors.New("usage: fastconnect fingerprint [--state DIR]")
	}
	dir, err := stateDir("client", p.vals["state"])
	if err != nil {
		return err
	}
	id, err := identity.Load(dir)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no device identity in %s; run fastconnect login '<invite>' first", dir)
	}
	if err != nil {
		return err
	}
	fmt.Println(id.Fingerprint)
	return nil
}

// runForgetPin removes one saved environment pin only when the user asks.
func runForgetPin(args []string) error {
	p, err := parseFlags(args, []string{"state"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) != 1 {
		return errors.New("usage: fastconnect forget-pin ENVIRONMENT [--state DIR]")
	}
	name := p.pos[0]
	if !invite.ValidName(name) {
		return fmt.Errorf("invalid environment name %q", name)
	}
	dir, err := stateDir("client", p.vals["state"])
	if err != nil {
		return err
	}
	if _, err := loadConfig(filepath.Join(dir, configFileName)); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("not logged in: no client config in %s; run fastconnect login '<invite>' first", dir)
		}
		return err
	}
	pins, err := loadPins(dir)
	if err != nil {
		return err
	}
	removed, err := pins.forget(name)
	if err != nil {
		return err
	}
	if removed {
		fmt.Printf("forgot pin for environment %q\n", name)
	} else {
		fmt.Printf("no stored pin for environment %q\n", name)
	}
	return nil
}

// runEnvironments prints the hub's environment list as seen by this logged-in device.
func runEnvironments(args []string) error {
	p, err := parseFlags(args, []string{"state"}, nil)
	if err != nil {
		return err
	}
	if len(p.pos) != 0 {
		return errors.New("environments takes no positional arguments")
	}
	dir, err := stateDir("client", p.vals["state"])
	if err != nil {
		return err
	}
	cfg, err := loadConfig(filepath.Join(dir, configFileName))
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("not logged in: no client config in %s; run fastconnect login '<invite>' first", dir)
	}
	if err != nil {
		return err
	}
	list, err := listEnvironments(context.Background(), cfg)
	if err != nil {
		return err
	}
	for _, b := range list {
		status := "offline"
		if b.Online {
			status = "online"
		}
		prefix := b.Fingerprint
		if len(prefix) > 16 {
			prefix = prefix[:16]
		}
		fmt.Printf("%s\t%s\t%s\n", b.Name, status, prefix)
	}
	return nil
}
