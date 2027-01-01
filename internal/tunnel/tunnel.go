package tunnel

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/itsFuzzyDev/fastconnect/internal/identity"
	"github.com/itsFuzzyDev/fastconnect/internal/invite"
)

// HandshakeTimeout bounds the outer WebSocket dial and each inner TLS handshake.
const HandshakeTimeout = 15 * time.Second

// HeartbeatInterval and HeartbeatTimeout detect a peer or route that went
// silent without closing the TCP connection.
const (
	HeartbeatInterval = 15 * time.Second
	HeartbeatTimeout  = 10 * time.Second
)

// KeepAlive sends WebSocket pings until ctx ends or a pong does not arrive in
// time. The caller must keep a reader active on conn, because pongs are read
// there. On failure KeepAlive closes conn so blocked readers and writers wake up.
// Ending ctx is a normal stop, even while a ping waits for its pong, and returns
// nil. The WebSocket library may still close conn when cancellation interrupts a
// write, so callers own final close and must not reuse conn after KeepAlive stops.
func KeepAlive(ctx context.Context, conn *websocket.Conn, interval, wait time.Duration) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			pctx, cancel := context.WithTimeout(ctx, wait)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				conn.CloseNow()
				return err
			}
		}
	}
}

// Backpressure records when a relay direction is blocked in a socket write.
type Backpressure struct {
	mu     sync.Mutex
	active int
}

func (b *Backpressure) beginWrite() {
	b.mu.Lock()
	b.active++
	b.mu.Unlock()
}

func (b *Backpressure) endWrite() {
	b.mu.Lock()
	b.active--
	b.mu.Unlock()
}

// Active reports whether any relay write is in progress now.
func (b *Backpressure) Active() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.active > 0
}

// KeepAliveData sends pings on a data socket so idle paths carry traffic. It
// does not use a missing pong or a ping timeout as proof of death. A paused local
// reader can stop all reads from this socket, and a write lock held by a blocked
// relay write can outlast both the library's 5 second control write timeout and
// wait. A data socket therefore skips a ping while stalled (when non-nil) reports
// true, and continues after any DeadlineExceeded error from Ping, whether from
// the outer wait or the library's inner 5 second write lock timeout. Other ping
// errors, such as a closed socket or a broken TCP connection, close the socket and
// return the error. Dead data peers are cleaned up by TCP keepalive and a TCP
// retransmission timeout (TCP_USER_TIMEOUT on Linux, TCP_RXT_CONNDROPTIME on
// macOS); see PROTOCOL.md for the bounds.
func KeepAliveData(ctx context.Context, conn *websocket.Conn, interval, wait time.Duration, stalled func() bool) error {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			if stalled != nil && stalled() {
				continue
			}
			pctx, cancel := context.WithTimeout(ctx, wait)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				if ctx.Err() != nil {
					return nil
				}
				if errors.Is(err, context.DeadlineExceeded) {
					continue
				}
				conn.CloseNow()
				return err
			}
		}
	}
}

func wsURL(hubOrigin, pathAndQuery string) (string, error) {
	origin, err := invite.ParseHubOrigin(hubOrigin)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(origin)
	if err != nil {
		return "", fmt.Errorf("invalid hub URL: %w", err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	}
	return u.Scheme + "://" + u.Host + pathAndQuery, nil
}

// wsHTTPClient is shared by all hub WebSocket dials. It requires TLS 1.3,
// offers the hybrid post-quantum key exchanges on the outer hop, and enables
// TCP dead-peer cleanup.
var wsHTTPClient = &http.Client{Transport: &http.Transport{
	DialContext: (&net.Dialer{
		Timeout:         30 * time.Second,
		KeepAliveConfig: TCPKeepAliveConfig(),
		Control:         TCPControl,
	}).DialContext,
	TLSClientConfig: &tls.Config{
		MinVersion:       tls.VersionTLS13,
		CurvePreferences: identity.PQCurvePreferences(),
	},
}}

// DialWS opens a hub WebSocket authenticated with a bearer token. The deadline
// covers the HTTP upgrade only; the returned connection lives until closed.
func DialWS(ctx context.Context, hubOrigin, pathAndQuery, token string) (*websocket.Conn, error) {
	target, err := wsURL(hubOrigin, pathAndQuery)
	if err != nil {
		return nil, err
	}
	dctx, cancel := context.WithTimeout(ctx, HandshakeTimeout)
	defer cancel()
	hdr := http.Header{"Authorization": {"Bearer " + token}}
	conn, resp, err := websocket.Dial(dctx, target, &websocket.DialOptions{HTTPHeader: hdr, HTTPClient: wsHTTPClient})
	if err != nil {
		if resp != nil {
			msg := err.Error()
			body, _ := io.ReadAll(io.LimitReader(resp.Body, 2048))
			resp.Body.Close()
			var e struct {
				Error string `json:"error"`
			}
			if json.Unmarshal(body, &e) == nil && e.Error != "" {
				msg = e.Error
			}
			return nil, fmt.Errorf("hub returned %s: %s", resp.Status, msg)
		}
		return nil, err
	}
	return conn, nil
}

type closeWriter interface {
	CloseWrite() error
}

// Reset closes conn and sends a TCP reset instead of a clean end-of-stream
// when conn is a TCP connection.
func Reset(conn net.Conn) {
	if tcp, ok := conn.(*net.TCPConn); ok {
		_ = tcp.SetLinger(0)
	}
	_ = conn.Close()
}

// Relay copies bytes both ways until both directions finish. A clean EOF is
// passed on as a write-side close so the peer can still send its remaining
// data. Any error tears down both connections and resets a TCP peer so the
// aborted session cannot look like a complete transfer.
func Relay(a, b net.Conn) (aToB, bToA int64) {
	return RelayWithBackpressure(a, b, nil)
}

// RelayWithBackpressure is Relay with write blocking reported to bp.
func RelayWithBackpressure(a, b net.Conn, bp *Backpressure) (aToB, bToA int64) {
	var once sync.Once
	closeBoth := func(reset bool) {
		once.Do(func() {
			if reset {
				Reset(a)
				Reset(b)
				return
			}
			a.Close()
			b.Close()
		})
	}
	abort := func() {
		closeBoth(true)
	}
	var wg sync.WaitGroup
	copyDir := func(dst, src net.Conn, n *int64) {
		defer wg.Done()
		buf := make([]byte, 32*1024)
		for {
			nr, readErr := src.Read(buf)
			if nr > 0 {
				if bp != nil {
					bp.beginWrite()
				}
				nw, writeErr := dst.Write(buf[:nr])
				if bp != nil {
					bp.endWrite()
				}
				*n += int64(nw)
				if writeErr != nil || nw != nr {
					abort()
					return
				}
			}
			if readErr != nil {
				// Only an exact io.EOF is a clean end-of-stream. WebSocket and
				// TLS errors can wrap io.EOF, and those are aborted sessions.
				if readErr != io.EOF {
					abort()
					return
				}
				cw, ok := dst.(closeWriter)
				if !ok || cw.CloseWrite() != nil {
					abort()
				}
				return
			}
		}
	}
	wg.Add(2)
	go copyDir(b, a, &aToB)
	go copyDir(a, b, &bToA)
	wg.Wait()
	closeBoth(false)
	return aToB, bToA
}
