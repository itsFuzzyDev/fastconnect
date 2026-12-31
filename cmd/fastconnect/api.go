package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/itsFuzzyDev/fastconnect/internal/fsutil"
	"github.com/itsFuzzyDev/fastconnect/internal/invite"
)

const configFileName = "config.json"

// savedConfig is stored as config.json (0600) in an environment or client state dir.
type savedConfig struct {
	Hub   string `json:"hub"`
	Name  string `json:"name"`
	Token string `json:"token"`
}

type enrollRequest struct {
	Kind        string `json:"kind"`
	Name        string `json:"name"`
	Code        string `json:"code"`
	Fingerprint string `json:"fingerprint"`
}

type enrollEnvironment struct {
	Name        string `json:"name"`
	Fingerprint string `json:"fingerprint"`
}

type enrollResponse struct {
	Token       string             `json:"token"`
	Environment *enrollEnvironment `json:"environment,omitempty"`
}

type inviteResponse struct {
	Name      string    `json:"name"`
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

type environmentListing struct {
	Name        string `json:"name"`
	Online      bool   `json:"online"`
	Fingerprint string `json:"fingerprint"`
}

type hubError struct {
	status string
	msg    string
}

func (e *hubError) Error() string {
	return fmt.Sprintf("hub returned %s: %s", e.status, e.msg)
}

// apiJSON calls the hub's JSON API. bearer may be an admin or device token.
func apiJSON(ctx context.Context, method, rawURL, bearer string, in, out any) error {
	var body io.Reader
	if in != nil {
		data, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(data)
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, rawURL, body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		msg := resp.Status
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return &hubError{status: resp.Status, msg: msg}
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("hub sent an unexpected response: %w", err)
		}
	}
	return nil
}

func enroll(ctx context.Context, hubOrigin, kind, name, code, fingerprint string) (string, error) {
	var resp enrollResponse
	body := enrollRequest{Kind: kind, Name: name, Code: code, Fingerprint: fingerprint}
	if err := apiJSON(ctx, http.MethodPost, hubOrigin+"/v1/enroll", "", body, &resp); err != nil {
		return "", err
	}
	if resp.Token == "" {
		return "", errors.New("hub enrollment response did not include a token")
	}
	return resp.Token, nil
}

func listEnvironments(ctx context.Context, cfg savedConfig) ([]environmentListing, error) {
	var list []environmentListing
	if err := apiJSON(ctx, http.MethodGet, cfg.Hub+"/v1/environments", cfg.Token, nil, &list); err != nil {
		return nil, err
	}
	return list, nil
}

func saveConfig(path string, cfg savedConfig) error {
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	return fsutil.WriteFile(path, append(data, '\n'), 0o600)
}

func loadConfig(path string) (savedConfig, error) {
	data, ok, err := fsutil.ReadFile(path)
	if err != nil {
		return savedConfig{}, err
	}
	if !ok {
		return savedConfig{}, os.ErrNotExist
	}
	var cfg savedConfig
	if err := json.Unmarshal(data, &cfg); err != nil {
		return savedConfig{}, fmt.Errorf("%s is unreadable: %w", path, err)
	}
	if cfg.Hub == "" || cfg.Name == "" || cfg.Token == "" {
		return savedConfig{}, fmt.Errorf("%s is missing hub, name or token", path)
	}
	if _, err := invite.ParseHubOrigin(cfg.Hub); err != nil {
		return savedConfig{}, fmt.Errorf("%s has an invalid hub URL: %w", path, err)
	}
	return cfg, nil
}
