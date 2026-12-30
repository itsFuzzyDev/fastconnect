package tunnel

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/itsFuzzyDev/fastconnect/internal/identity"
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
				conn.CloseNow()
				return err
			}
		}
	}
}

func wsURL(hubOrigin, pathAndQuery string) (string, error) {
	u, err := url.Parse(hubOrigin)
	if err != nil {
		return "", fmt.Errorf("invalid hub URL: %w", err)
	}
	switch u.Scheme {
	case "http":
		u.Scheme = "ws"
	case "https":
		u.Scheme = "wss"
	default:
		return "", fmt.Errorf("hub URL must start with http:// or https://")
	}
	if u.Host == "" {
		return "", fmt.Errorf("hub URL has no host")
	}
	return u.Scheme + "://" + u.Host + pathAndQuery, nil
}

// wsHTTPClient is shared by all hub WebSocket dials. It requires TLS 1.3 and
// offers the hybrid post-quantum key exchanges on the outer hop.
var wsHTTPClient = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
	MinVersion:       tls.VersionTLS13,
	CurvePreferences: identity.PQCurvePreferences(),
}}}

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

// Relay copies bytes both ways until both directions finish. A clean EOF is
// passed on as a write-side close so the peer can still send its remaining
// data. Any error tears down both connections.
func Relay(a, b net.Conn) (aToB, bToA int64) {
	var once sync.Once
	abort := func() {
		once.Do(func() {
			a.Close()
			b.Close()
		})
	}
	var wg sync.WaitGroup
	copyDir := func(dst, src net.Conn, n *int64) {
		defer wg.Done()
		var err error
		*n, err = io.Copy(dst, src)
		if err != nil {
			abort()
			return
		}
		cw, ok := dst.(closeWriter)
		if !ok {
			abort()
			return
		}
		if err := cw.CloseWrite(); err != nil {
			abort()
		}
	}
	wg.Add(2)
	go copyDir(b, a, &aToB)
	go copyDir(a, b, &bToA)
	wg.Wait()
	abort()
	return aToB, bToA
}
