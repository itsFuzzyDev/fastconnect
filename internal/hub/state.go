package hub

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"path/filepath"
	"sync"
	"time"

	"github.com/itsFuzzyDev/fastconnect/internal/fsutil"
	"github.com/itsFuzzyDev/fastconnect/internal/identity"
	"github.com/itsFuzzyDev/fastconnect/internal/invite"
)

const (
	stateFileName = "hub.json"
	stateVersion  = 1

	inviteTTL                 = 10 * time.Minute
	maxSessionsPerEnvironment = 32
	maxSessionsPerDevice      = 32
	maxDataMessageBytes       = 1 << 20
	maxControlMessageSize     = 4096
	maxRequestBodyBytes       = 4096
	dialWait                  = 10 * time.Second
)

var (
	errInvalidInvite       = errors.New("invite code is invalid, expired, or was already used")
	errInviteExpired       = errors.New("invite code has expired")
	errEnvironmentExists   = errors.New("an environment with that name is already enrolled")
	errClientExists        = errors.New("a client with that name is already enrolled")
	errBadFingerprint      = errors.New("fingerprint must be 64 lowercase hex characters")
	errControlClosed       = errors.New("environment control connection is closed")
	errEnvironmentNotFound = errors.New("unknown environment")
	errClientNotFound      = errors.New("unknown client")
	errTooManySessions     = errors.New("too many concurrent sessions")
	errSessionUnavailable  = errors.New("session is no longer available")
)

type environmentRecord struct {
	Name        string    `json:"name"`
	TokenSHA256 string    `json:"token_sha256"`
	Fingerprint string    `json:"fingerprint"`
	CreatedAt   time.Time `json:"created_at"`
}

type clientRecord struct {
	Name        string    `json:"name"`
	TokenSHA256 string    `json:"token_sha256"`
	Fingerprint string    `json:"fingerprint,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type inviteRecord struct {
	Kind       string    `json:"kind"`
	Name       string    `json:"name"`
	CodeSHA256 string    `json:"code_sha256"`
	ExpiresAt  time.Time `json:"expires_at"`
}

type state struct {
	Version          int                          `json:"version"`
	AdminTokenSHA256 string                       `json:"admin_token_sha256"`
	Environments     map[string]environmentRecord `json:"environments,omitempty"`
	Clients          map[string]clientRecord      `json:"clients,omitempty"`
	Invites          map[string]inviteRecord      `json:"invites,omitempty"`
}

// Options configures Open.
type Options struct {
	StateDir string
	// AdminToken is the plaintext admin token for this start. When empty and no
	// state exists, Open generates one and returns it.
	AdminToken string
	Logger     *log.Logger
	// Now defaults to time.Now. Tests use it to move the clock.
	Now func() time.Time
}

// Hub holds the persistent state and the live control connections.
type Hub struct {
	dir    string
	logger *log.Logger
	now    func() time.Time

	mu                  sync.Mutex
	st                  state
	controls            map[string]*control
	environmentSessions map[string]int
	deviceSessions      map[string]int
	liveSessions        map[*liveSession]struct{}

	ctx    context.Context
	cancel context.CancelFunc
}

func randomSecret() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func hashSecret(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

// Open loads the hub state from opts.StateDir, creating it when missing. The
// second return value is a generated admin token, non-empty only on first
// start without an explicit token.
func Open(opts Options) (*Hub, string, error) {
	if opts.StateDir == "" {
		return nil, "", errors.New("hub state dir is required")
	}
	h := &Hub{
		dir:                 opts.StateDir,
		logger:              opts.Logger,
		now:                 opts.Now,
		controls:            map[string]*control{},
		environmentSessions: map[string]int{},
		deviceSessions:      map[string]int{},
		liveSessions:        map[*liveSession]struct{}{},
	}
	if h.logger == nil {
		h.logger = log.New(io.Discard, "", 0)
	}
	if h.now == nil {
		h.now = time.Now
	}
	h.ctx, h.cancel = context.WithCancel(context.Background())
	if err := fsutil.EnsureDir(h.dir); err != nil {
		h.cancel()
		return nil, "", err
	}
	path := filepath.Join(h.dir, stateFileName)
	data, exists, err := fsutil.ReadFile(path)
	if err != nil {
		h.cancel()
		return nil, "", err
	}
	generated := ""
	if exists {
		if err := json.Unmarshal(data, &h.st); err != nil {
			h.cancel()
			return nil, "", fmt.Errorf("hub state %s is unreadable: %w", path, err)
		}
		if h.st.Version != stateVersion || h.st.AdminTokenSHA256 == "" {
			h.cancel()
			return nil, "", fmt.Errorf("hub state %s is not a valid fastconnect state file", path)
		}
		if opts.AdminToken != "" {
			h.st.AdminTokenSHA256 = hashSecret(opts.AdminToken)
		}
	} else {
		h.st = state{Version: stateVersion}
		admin := opts.AdminToken
		if admin == "" {
			admin, err = randomSecret()
			if err != nil {
				h.cancel()
				return nil, "", err
			}
			generated = admin
		}
		h.st.AdminTokenSHA256 = hashSecret(admin)
	}
	if h.st.Environments == nil {
		h.st.Environments = map[string]environmentRecord{}
	}
	if h.st.Clients == nil {
		h.st.Clients = map[string]clientRecord{}
	}
	if h.st.Invites == nil {
		h.st.Invites = map[string]inviteRecord{}
	}
	purged := h.purgeExpiredLocked()
	if !exists || opts.AdminToken != "" || purged {
		if err := h.saveLocked(); err != nil {
			h.cancel()
			return nil, "", err
		}
	}
	return h, generated, nil
}

func (h *Hub) saveLocked() error {
	data, err := json.MarshalIndent(h.st, "", "  ")
	if err != nil {
		return err
	}
	data = append(data, '\n')
	if err := fsutil.WriteFile(filepath.Join(h.dir, stateFileName), data, 0o600); err != nil {
		return fmt.Errorf("save hub state: %w", err)
	}
	return nil
}

func (h *Hub) purgeExpiredLocked() bool {
	now := h.now()
	removed := false
	for key, inv := range h.st.Invites {
		if !now.Before(inv.ExpiresAt) {
			delete(h.st.Invites, key)
			removed = true
		}
	}
	return removed
}

func (h *Hub) logf(format string, args ...any) {
	h.logger.Printf(format, args...)
}

// Close stops live control connections and cancels in-flight sessions.
func (h *Hub) Close() {
	h.cancel()
	h.mu.Lock()
	ctrls := make([]*control, 0, len(h.controls))
	for _, c := range h.controls {
		ctrls = append(ctrls, c)
	}
	h.mu.Unlock()
	for _, c := range ctrls {
		c.close()
	}
}

func (h *Hub) createInvite(kind, name string) (string, time.Time, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if kind == invite.KindEnvironment {
		if _, ok := h.st.Environments[name]; ok {
			return "", time.Time{}, errEnvironmentExists
		}
	} else if _, ok := h.st.Clients[name]; ok {
		return "", time.Time{}, errClientExists
	}
	code, err := randomSecret()
	if err != nil {
		return "", time.Time{}, err
	}
	now := h.now()
	h.purgeExpiredLocked()
	key := hashSecret(code)
	rec := inviteRecord{Kind: kind, Name: name, CodeSHA256: key, ExpiresAt: now.Add(inviteTTL)}
	h.st.Invites[key] = rec
	if err := h.saveLocked(); err != nil {
		delete(h.st.Invites, key)
		return "", time.Time{}, err
	}
	return code, rec.ExpiresAt, nil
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

func (h *Hub) enroll(req enrollRequest) (enrollResponse, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	now := h.now()
	key := hashSecret(req.Code)
	rec, ok := h.st.Invites[key]
	if !ok || subtle.ConstantTimeCompare([]byte(rec.CodeSHA256), []byte(key)) != 1 {
		return enrollResponse{}, errInvalidInvite
	}
	if rec.Kind != req.Kind || rec.Name != req.Name {
		return enrollResponse{}, errInvalidInvite
	}
	if !now.Before(rec.ExpiresAt) {
		delete(h.st.Invites, key)
		_ = h.saveLocked()
		return enrollResponse{}, errInviteExpired
	}
	switch req.Kind {
	case invite.KindEnvironment:
		if !identity.ValidFingerprint(req.Fingerprint) {
			return enrollResponse{}, errBadFingerprint
		}
		if _, exists := h.st.Environments[req.Name]; exists {
			return enrollResponse{}, errEnvironmentExists
		}
	case invite.KindClient:
		if req.Fingerprint != "" && !identity.ValidFingerprint(req.Fingerprint) {
			return enrollResponse{}, errBadFingerprint
		}
	default:
		return enrollResponse{}, errInvalidInvite
	}
	token, err := randomSecret()
	if err != nil {
		return enrollResponse{}, err
	}
	tokenHash := hashSecret(token)
	environment := environmentRecord{Name: req.Name, TokenSHA256: tokenHash, Fingerprint: req.Fingerprint, CreatedAt: now}
	client := clientRecord{Name: req.Name, TokenSHA256: tokenHash, Fingerprint: req.Fingerprint, CreatedAt: now}

	delete(h.st.Invites, key)
	h.purgeExpiredLocked()
	if req.Kind == invite.KindEnvironment {
		h.st.Environments[req.Name] = environment
	} else {
		h.st.Clients[req.Name] = client
	}
	if err := h.saveLocked(); err != nil {
		if req.Kind == invite.KindEnvironment {
			delete(h.st.Environments, req.Name)
		} else {
			delete(h.st.Clients, req.Name)
		}
		h.st.Invites[key] = rec
		return enrollResponse{}, err
	}
	resp := enrollResponse{Token: token}
	if req.Kind == invite.KindEnvironment {
		resp.Environment = &enrollEnvironment{Name: req.Name, Fingerprint: req.Fingerprint}
	}
	return resp, nil
}

func (h *Hub) remove(kind, name string) error {
	h.mu.Lock()
	var ctrl *control
	var droppedEnv environmentRecord
	var droppedClient clientRecord
	switch kind {
	case invite.KindEnvironment:
		rec, ok := h.st.Environments[name]
		if !ok {
			h.mu.Unlock()
			return errEnvironmentNotFound
		}
		droppedEnv = rec
		delete(h.st.Environments, name)
		ctrl = h.controls[name]
	case invite.KindClient:
		rec, ok := h.st.Clients[name]
		if !ok {
			h.mu.Unlock()
			return errClientNotFound
		}
		droppedClient = rec
		delete(h.st.Clients, name)
	default:
		h.mu.Unlock()
		return errors.New("unknown record kind")
	}
	removedInvites := map[string]inviteRecord{}
	for key, inv := range h.st.Invites {
		if inv.Kind == kind && inv.Name == name {
			removedInvites[key] = inv
			delete(h.st.Invites, key)
		}
	}
	if err := h.saveLocked(); err != nil {
		if kind == invite.KindEnvironment {
			h.st.Environments[name] = droppedEnv
		} else {
			h.st.Clients[name] = droppedClient
		}
		for key, inv := range removedInvites {
			h.st.Invites[key] = inv
		}
		h.mu.Unlock()
		return err
	}
	if kind == invite.KindEnvironment && ctrl != nil {
		delete(h.controls, name)
	}
	var sessions []*liveSession
	for s := range h.liveSessions {
		if (kind == invite.KindEnvironment && s.environment == name) || (kind == invite.KindClient && s.device == name) {
			sessions = append(sessions, s)
		}
	}
	h.mu.Unlock()

	if ctrl != nil {
		ctrl.close()
	}
	for _, s := range sessions {
		s.close()
	}
	h.logf("%s removed name=%s", kind, name)
	return nil
}

func (h *Hub) validAdmin(token string) bool {
	want := hashSecret(token)
	h.mu.Lock()
	stored := h.st.AdminTokenSHA256
	h.mu.Unlock()
	return subtle.ConstantTimeCompare([]byte(want), []byte(stored)) == 1
}

func (h *Hub) environmentByToken(token string) (string, bool) {
	got := hashSecret(token)
	h.mu.Lock()
	defer h.mu.Unlock()
	for name, rec := range h.st.Environments {
		if subtle.ConstantTimeCompare([]byte(got), []byte(rec.TokenSHA256)) == 1 {
			return name, true
		}
	}
	return "", false
}

func (h *Hub) deviceByTokenLocked(token string) (string, bool) {
	got := hashSecret(token)
	for name, rec := range h.st.Clients {
		if subtle.ConstantTimeCompare([]byte(got), []byte(rec.TokenSHA256)) == 1 {
			return name, true
		}
	}
	return "", false
}
