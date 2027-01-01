package hub

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/itsFuzzyDev/fastconnect/internal/invite"
	"github.com/itsFuzzyDev/fastconnect/internal/tunnel"
)

type inviteResponse struct {
	Name      string    `json:"name"`
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

type environmentListEntry struct {
	Name        string `json:"name"`
	Online      bool   `json:"online"`
	Fingerprint string `json:"fingerprint"`
}

type errorResponse struct {
	Error string `json:"error"`
}

type controlMessage struct {
	Type    string `json:"type"`
	Session string `json:"session"`
	Port    int    `json:"port"`
}

// Handler returns the hub's HTTP and WebSocket routes.
func (h *Hub) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", h.handleHealth)
	mux.HandleFunc("GET /join", h.handleJoin)
	mux.HandleFunc("POST /v1/environments", h.handleCreateInvite(invite.KindEnvironment))
	mux.HandleFunc("DELETE /v1/environments/{name}", h.handleRemove(invite.KindEnvironment))
	mux.HandleFunc("POST /v1/clients", h.handleCreateInvite(invite.KindClient))
	mux.HandleFunc("DELETE /v1/clients/{name}", h.handleRemove(invite.KindClient))
	mux.HandleFunc("POST /v1/enroll", h.handleEnroll)
	mux.HandleFunc("GET /v1/environments", h.handleListEnvironments)
	mux.HandleFunc("GET /v1/environment/control", h.handleEnvironmentControl)
	mux.HandleFunc("GET /v1/environment/data", h.handleEnvironmentData)
	mux.HandleFunc("GET /v1/client/data", h.handleClientData)
	return mux
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, errorResponse{Error: msg})
}

func bearerToken(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", false
	}
	token = strings.TrimSpace(token)
	return token, token != ""
}

func decodeBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		var tooBig *http.MaxBytesError
		if errors.As(err, &tooBig) {
			writeErr(w, http.StatusRequestEntityTooLarge, "request body too large")
		} else {
			writeErr(w, http.StatusBadRequest, "invalid JSON body")
		}
		return false
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		writeErr(w, http.StatusBadRequest, "invalid JSON body")
		return false
	}
	return true
}

func (h *Hub) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = io.WriteString(w, "ok\n")
}

const joinPage = `<!doctype html>
<meta charset="utf-8">
<title>fastconnect invite</title>
<p>This is a fastconnect invite link. Copy the whole URL from your address bar and paste it into your terminal:</p>
<pre>fastconnect environment '&lt;invite URL&gt;'   # on the environment
fastconnect login '&lt;invite URL&gt;' # on your device</pre>
<p>The invite works once and expires after 10 minutes. Keep it private.</p>
`

func (h *Hub) handleJoin(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = io.WriteString(w, joinPage)
}

func (h *Hub) handleCreateInvite(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok || !h.validAdmin(token) {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		var req struct {
			Name string `json:"name"`
		}
		if !decodeBody(w, r, &req) {
			return
		}
		if !invite.ValidName(req.Name) {
			writeErr(w, http.StatusBadRequest, "invalid name: use 1-32 lowercase letters, digits or hyphens, starting with a letter or digit")
			return
		}
		code, expires, err := h.createInvite(kind, req.Name)
		if err != nil {
			switch {
			case errors.Is(err, errEnvironmentExists), errors.Is(err, errClientExists):
				writeErr(w, http.StatusConflict, err.Error())
			default:
				h.logf("create invite failed: could not save hub state")
				writeErr(w, http.StatusInternalServerError, "could not save hub state")
			}
			return
		}
		writeJSON(w, http.StatusCreated, inviteResponse{Name: req.Name, Code: code, ExpiresAt: expires})
	}
}

func (h *Hub) handleRemove(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		token, ok := bearerToken(r)
		if !ok || !h.validAdmin(token) {
			writeErr(w, http.StatusUnauthorized, "unauthorized")
			return
		}
		name := r.PathValue("name")
		if !invite.ValidName(name) {
			writeErr(w, http.StatusBadRequest, "invalid name: use 1-32 lowercase letters, digits or hyphens, starting with a letter or digit")
			return
		}
		if err := h.remove(kind, name); err != nil {
			switch {
			case errors.Is(err, errEnvironmentNotFound), errors.Is(err, errClientNotFound):
				writeErr(w, http.StatusNotFound, err.Error())
			default:
				h.logf("remove %s failed: could not save hub state", kind)
				writeErr(w, http.StatusInternalServerError, "could not save hub state")
			}
			return
		}
		writeJSON(w, http.StatusOK, map[string]string{"removed": name})
	}
}

func (h *Hub) handleEnroll(w http.ResponseWriter, r *http.Request) {
	var req enrollRequest
	if !decodeBody(w, r, &req) {
		return
	}
	resp, err := h.enroll(req)
	if err != nil {
		switch {
		case errors.Is(err, errInvalidInvite), errors.Is(err, errInviteExpired):
			writeErr(w, http.StatusUnauthorized, errInvalidInvite.Error())
		case errors.Is(err, errEnvironmentExists), errors.Is(err, errClientExists):
			writeErr(w, http.StatusConflict, err.Error())
		case errors.Is(err, errBadFingerprint):
			writeErr(w, http.StatusBadRequest, err.Error())
		default:
			h.logf("enroll failed: could not save hub state")
			writeErr(w, http.StatusInternalServerError, "could not save hub state")
		}
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

func (h *Hub) handleListEnvironments(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	h.mu.Lock()
	if _, ok := h.deviceByTokenLocked(token); !ok {
		h.mu.Unlock()
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	out := make([]environmentListEntry, 0, len(h.st.Environments))
	for name, rec := range h.st.Environments {
		out = append(out, environmentListEntry{Name: name, Online: h.controls[name] != nil, Fingerprint: rec.Fingerprint})
	}
	h.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	writeJSON(w, http.StatusOK, out)
}

// liveSession tracks one data session so removing its environment or device can
// close it immediately, including while it waits for the other socket.
type liveSession struct {
	environment string
	device      string
	ctx         context.Context
	cancel      context.CancelFunc

	mu              sync.Mutex
	closed          bool
	client          *dataSocket
	environmentConn *dataSocket
}

func (s *liveSession) close() {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	cancel := s.cancel
	client := s.client
	environment := s.environmentConn
	s.mu.Unlock()
	cancel()
	if client != nil {
		client.conn.CloseNow()
	}
	if environment != nil {
		environment.conn.CloseNow()
	}
}

func (s *liveSession) attachEnvironment(conn *dataSocket) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.environmentConn = conn
	return true
}

func (s *liveSession) attachClient(conn *dataSocket) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return false
	}
	s.client = conn
	return true
}

func (h *Hub) beginSession(environmentName, device string) (*liveSession, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if _, ok := h.st.Environments[environmentName]; !ok {
		return nil, errSessionUnavailable
	}
	if _, ok := h.st.Clients[device]; !ok {
		return nil, errSessionUnavailable
	}
	if h.environmentSessions[environmentName] >= maxSessionsPerEnvironment || h.deviceSessions[device] >= maxSessionsPerDevice {
		return nil, errTooManySessions
	}
	h.environmentSessions[environmentName]++
	h.deviceSessions[device]++
	ctx, cancel := context.WithCancel(h.ctx)
	s := &liveSession{environment: environmentName, device: device, ctx: ctx, cancel: cancel}
	h.liveSessions[s] = struct{}{}
	return s, nil
}

func (h *Hub) finishSession(s *liveSession) {
	s.close()
	h.mu.Lock()
	defer h.mu.Unlock()
	delete(h.liveSessions, s)
	if n := h.environmentSessions[s.environment] - 1; n > 0 {
		h.environmentSessions[s.environment] = n
	} else {
		delete(h.environmentSessions, s.environment)
	}
	if n := h.deviceSessions[s.device] - 1; n > 0 {
		h.deviceSessions[s.device] = n
	} else {
		delete(h.deviceSessions, s.device)
	}
}

func validSessionID(id string) bool {
	if len(id) < 16 || len(id) > 64 {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

func isWebSocketRequest(r *http.Request) bool {
	if !strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		return false
	}
	for _, v := range r.Header.Values("Connection") {
		for _, token := range strings.Split(v, ",") {
			if strings.EqualFold(strings.TrimSpace(token), "upgrade") {
				return true
			}
		}
	}
	return false
}

// dataSocket is one hub data WebSocket. writing is true while a hub relay write
// to this socket holds or waits for its write lock. pingHook is set only by tests
// to order a ping before a write.
type dataSocket struct {
	conn     *websocket.Conn
	writing  atomic.Bool
	pings    atomic.Int64
	pingHook atomic.Pointer[func()]
}

func acceptDataSocket(w http.ResponseWriter, r *http.Request) (*dataSocket, error) {
	d := &dataSocket{}
	conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// Never pong from the read path, and never send data pings from the hub.
		// A pong write shares the library's write lock with relay writes and
		// fails after the library's 5 second control timeout if a relay write
		// blocks behind a stalled reader. Failing that write fails Read and
		// closes both sockets of a healthy session, even when the ping arrived
		// before the write started. Peers send their own pings with KeepAliveData
		// and ignore missing pongs. Sending no hub data pings also avoids making
		// older peers auto-pong behind their own stalled relay writes.
		OnPingReceived: func(context.Context, []byte) bool {
			d.pings.Add(1)
			defer func() {
				if hook := d.pingHook.Load(); hook != nil {
					(*hook)()
				}
			}()
			return false
		},
	})
	if err != nil {
		return nil, err
	}
	d.conn = conn
	return d, nil
}

// control is one live environment control connection and the sessions waiting for the
// environment to open their data socket.
type control struct {
	environment string
	conn        *websocket.Conn
	mu          sync.Mutex
	closed      bool
	pending     map[string]chan *dataSocket
}

func newControl(environment string, conn *websocket.Conn) *control {
	return &control{environment: environment, conn: conn, pending: map[string]chan *dataSocket{}}
}

func (c *control) send(msg controlMessage) error {
	data, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return errControlClosed
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return c.conn.Write(ctx, websocket.MessageText, data)
}

func (c *control) addPending(id string, ch chan *dataSocket) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	c.pending[id] = ch
	return true
}

func (c *control) hasPending(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, ok := c.pending[id]
	return ok && !c.closed
}

func (c *control) removePending(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.pending, id)
}

func (c *control) deliver(id string, conn *dataSocket) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.closed {
		return false
	}
	ch, ok := c.pending[id]
	if !ok {
		return false
	}
	delete(c.pending, id)
	ch <- conn
	return true
}

func (c *control) close() {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		for id, ch := range c.pending {
			delete(c.pending, id)
			close(ch)
		}
	}
	c.mu.Unlock()
	c.conn.CloseNow()
}

func (h *Hub) handleEnvironmentControl(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	name, ok := h.environmentByToken(token)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	conn, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	conn.SetReadLimit(maxControlMessageSize)
	ctrl := newControl(name, conn)
	h.mu.Lock()
	old := h.controls[name]
	h.controls[name] = ctrl
	h.mu.Unlock()
	if old != nil {
		old.close()
		h.logf("environment offline name=%s reason=replaced", name)
	}
	h.logf("environment online name=%s", name)
	readCtx := conn.CloseRead(h.ctx)
	go tunnel.KeepAlive(readCtx, conn, tunnel.HeartbeatInterval, tunnel.HeartbeatTimeout)
	<-readCtx.Done()
	h.mu.Lock()
	current := h.controls[name] == ctrl
	if current {
		delete(h.controls, name)
	}
	h.mu.Unlock()
	ctrl.close()
	if current {
		h.logf("environment offline name=%s", name)
	}
}

func (h *Hub) handleEnvironmentData(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	name, ok := h.environmentByToken(token)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	session := r.URL.Query().Get("session")
	if !validSessionID(session) {
		writeErr(w, http.StatusBadRequest, "invalid session")
		return
	}
	h.mu.Lock()
	ctrl := h.controls[name]
	h.mu.Unlock()
	if ctrl == nil || !ctrl.hasPending(session) {
		writeErr(w, http.StatusGone, "no pending session")
		return
	}
	conn, err := acceptDataSocket(w, r)
	if err != nil {
		return
	}
	conn.conn.SetReadLimit(maxDataMessageBytes)
	if !ctrl.deliver(session, conn) {
		conn.conn.CloseNow()
		return
	}
}

func (h *Hub) handleClientData(w http.ResponseWriter, r *http.Request) {
	token, ok := bearerToken(r)
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	h.mu.Lock()
	device, ok := h.deviceByTokenLocked(token)
	h.mu.Unlock()
	if !ok {
		writeErr(w, http.StatusUnauthorized, "unauthorized")
		return
	}
	q := r.URL.Query()
	environmentName := q.Get("environment")
	if !invite.ValidName(environmentName) {
		writeErr(w, http.StatusBadRequest, "invalid environment name")
		return
	}
	port, err := strconv.Atoi(q.Get("port"))
	if err != nil || port < 1 || port > 65535 {
		writeErr(w, http.StatusBadRequest, "invalid port")
		return
	}
	if !isWebSocketRequest(r) {
		writeErr(w, http.StatusUpgradeRequired, "expected a WebSocket upgrade request")
		return
	}
	h.mu.Lock()
	ctrl := h.controls[environmentName]
	_, environmentExists := h.st.Environments[environmentName]
	h.mu.Unlock()
	if !environmentExists {
		writeErr(w, http.StatusNotFound, "unknown environment")
		return
	}
	if ctrl == nil {
		writeErr(w, http.StatusServiceUnavailable, "environment offline")
		return
	}
	live, err := h.beginSession(environmentName, device)
	if err != nil {
		if errors.Is(err, errTooManySessions) {
			writeErr(w, http.StatusTooManyRequests, "too many concurrent sessions")
		} else {
			writeErr(w, http.StatusServiceUnavailable, "session is no longer available")
		}
		return
	}
	defer h.finishSession(live)
	sessionID, err := randomSecret()
	if err != nil {
		writeErr(w, http.StatusInternalServerError, "could not allocate session")
		return
	}
	ch := make(chan *dataSocket, 1)
	// If this handler leaves before taking the environment socket, close any late arrival.
	defer func() {
		select {
		case c := <-ch:
			if c != nil {
				c.conn.CloseNow()
			}
		default:
		}
	}()
	if !ctrl.addPending(sessionID, ch) {
		writeErr(w, http.StatusServiceUnavailable, "environment offline")
		return
	}
	defer ctrl.removePending(sessionID)
	if err := ctrl.send(controlMessage{Type: "dial", Session: sessionID, Port: port}); err != nil {
		writeErr(w, http.StatusServiceUnavailable, "environment offline")
		return
	}
	timer := time.NewTimer(dialWait)
	defer timer.Stop()
	var environmentConn *dataSocket
	select {
	case c, ok := <-ch:
		if !ok || c == nil {
			writeErr(w, http.StatusServiceUnavailable, "environment went offline")
			return
		}
		environmentConn = c
	case <-timer.C:
		writeErr(w, http.StatusGatewayTimeout, "environment did not answer in time")
		return
	case <-live.ctx.Done():
		writeErr(w, http.StatusServiceUnavailable, "session ended")
		return
	case <-r.Context().Done():
		return
	}
	if !live.attachEnvironment(environmentConn) {
		environmentConn.conn.CloseNow()
		writeErr(w, http.StatusServiceUnavailable, "session ended")
		return
	}
	clientSocket, err := acceptDataSocket(w, r)
	if err != nil {
		environmentConn.conn.CloseNow()
		return
	}
	clientSocket.conn.SetReadLimit(maxDataMessageBytes)
	if !live.attachClient(clientSocket) {
		clientSocket.conn.CloseNow()
		return
	}
	h.logf("session open environment=%s port=%d", environmentName, port)
	toEnvironment, toClient := h.pair(live.ctx, clientSocket, environmentConn)
	h.logf("session close environment=%s port=%d client_to_environment=%d environment_to_client=%d", environmentName, port, toEnvironment, toClient)
}

// pair copies binary messages between the client and environment sockets until either
// side closes. A clean WebSocket close is passed on to the other side. Any
// error closes both sockets, which unblocks both copy goroutines.
func (h *Hub) pair(ctx context.Context, client, environment *dataSocket) (toEnvironment, toClient int64) {
	var once sync.Once
	shutdown := func() {
		once.Do(func() {
			client.conn.CloseNow()
			environment.conn.CloseNow()
		})
	}
	defer shutdown()

	var up, down atomic.Int64
	var wg sync.WaitGroup
	pump := func(dst, src *dataSocket, count *atomic.Int64) {
		defer wg.Done()
		clean := false
		defer func() {
			if clean {
				go func() {
					_ = dst.conn.Close(websocket.StatusNormalClosure, "")
					shutdown()
				}()
			} else {
				shutdown()
			}
		}()
		for {
			// Read the whole message before writing any of it. A message that
			// breaks the limit is rejected, and the peer never sees a finalized
			// prefix that looks like a complete message.
			typ, data, err := src.conn.Read(ctx)
			if err != nil {
				status := websocket.CloseStatus(err)
				clean = status == websocket.StatusNormalClosure || status == websocket.StatusGoingAway
				if errors.Is(err, websocket.ErrMessageTooBig) {
					_ = dst.conn.Close(websocket.StatusMessageTooBig, "message too large")
				}
				return
			}
			if typ != websocket.MessageBinary {
				_ = dst.conn.Close(websocket.StatusUnsupportedData, "binary messages only")
				return
			}
			if len(data) > maxDataMessageBytes {
				_ = dst.conn.Close(websocket.StatusMessageTooBig, "message too large")
				return
			}
			dst.writing.Store(true)
			err = dst.conn.Write(ctx, websocket.MessageBinary, data)
			dst.writing.Store(false)
			if err != nil {
				return
			}
			count.Add(int64(len(data)))
		}
	}
	wg.Add(2)
	go pump(client, environment, &down) // environment to client
	go pump(environment, client, &up)   // client to environment
	wg.Wait()
	shutdown()
	return up.Load(), down.Load()
}
