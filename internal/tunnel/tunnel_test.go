package tunnel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/itsFuzzyDev/fastconnect/internal/identity"
)

func TestKeepAliveStopsWhenPeerIsSilent(t *testing.T) {
	release := make(chan struct{})
	accepted := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		close(accepted)
		if err != nil {
			return
		}
		// Accept the socket but never read, so no pong is sent.
		<-release
		conn.CloseNow()
	}))
	defer func() {
		close(release)
		srv.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	select {
	case <-accepted:
	case <-ctx.Done():
		t.Fatal("server did not accept the socket")
	}
	start := time.Now()
	result := make(chan error, 1)
	go func() {
		result <- KeepAlive(context.Background(), conn, 20*time.Millisecond, 40*time.Millisecond)
	}()
	select {
	case err := <-result:
		if err == nil {
			t.Fatal("KeepAlive returned nil for a peer that never sent a pong")
		}
		if elapsed := time.Since(start); elapsed > time.Second {
			t.Fatalf("silent peer took %v to detect", elapsed)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("KeepAlive did not return after a silent peer")
	}
}

func TestKeepAliveCancellationDuringPingLeavesConnectionOpen(t *testing.T) {
	pingSeen := make(chan struct{})
	delivered := make(chan struct{})
	releasePeer := make(chan struct{})
	var once sync.Once
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			OnPingReceived: func(context.Context, []byte) bool {
				once.Do(func() { close(pingSeen) })
				return false
			},
		})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			typ, data, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			if typ == websocket.MessageBinary && string(data) == "still-open" {
				close(delivered)
				// Keep the socket open until the test ends so the client's write
				// cannot race with this handler closing its side.
				<-releasePeer
				return
			}
		}
	}))
	defer srv.Close()
	// Registered after srv.Close so it runs first and lets the handler return.
	defer close(releasePeer)

	dialCtx, cancelDial := context.WithTimeout(context.Background(), 2*time.Second)
	conn, _, err := websocket.Dial(dialCtx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	cancelDial()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	go conn.CloseRead(context.Background())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- KeepAlive(ctx, conn, 20*time.Millisecond, time.Second)
	}()
	select {
	case <-pingSeen:
	case <-time.After(2 * time.Second):
		t.Fatal("KeepAlive never sent a ping")
	}
	// The peer deliberately does not pong. Cancel while Ping waits for it.
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("KeepAlive reported an error for an intentional stop: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("KeepAlive did not stop when canceled during a ping")
	}

	writeCtx, cancelWrite := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancelWrite()
	if err := conn.Write(writeCtx, websocket.MessageBinary, []byte("still-open")); err != nil {
		t.Fatalf("connection was closed by an intentional KeepAlive stop: %v", err)
	}
	select {
	case <-delivered:
	case <-time.After(2 * time.Second):
		t.Fatal("peer did not receive data after KeepAlive stopped")
	}
}

func TestKeepAliveKeepsResponsiveConnectionOpen(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		<-conn.CloseRead(context.Background()).Done()
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	go conn.CloseRead(context.Background())
	result := make(chan error, 1)
	go func() {
		result <- KeepAlive(ctx, conn, 20*time.Millisecond, 60*time.Millisecond)
	}()
	time.Sleep(150 * time.Millisecond)
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("responsive peer failed the heartbeat: %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("KeepAlive did not stop when its context was canceled")
	}
	check, cancelCheck := context.WithTimeout(context.Background(), time.Second)
	defer cancelCheck()
	if err := conn.Ping(check); err != nil {
		t.Fatalf("connection was closed during a healthy heartbeat: %v", err)
	}
}

func TestKeepAliveDataSurvivesBackpressureAndMissedPongs(t *testing.T) {
	for _, tc := range []struct {
		name           string
		blockedAtStart bool
	}{
		{"stalled at tick skips pings", true},
		{"write overlaps ping wait", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const interval = 50 * time.Millisecond
			const wait = 500 * time.Millisecond
			releaseReader := make(chan struct{})
			accepted := make(chan struct{})
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				close(accepted)
				if err != nil {
					return
				}
				defer conn.CloseNow()
				<-releaseReader
				for {
					if _, _, err := conn.Read(context.Background()); err != nil {
						return
					}
				}
			}))
			var releaseOnce sync.Once
			release := func() { releaseOnce.Do(func() { close(releaseReader) }) }
			defer func() {
				release()
				srv.Close()
			}()

			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/", nil)
			if err != nil {
				t.Fatal(err)
			}
			defer ws.CloseNow()
			go ws.CloseRead(context.Background())
			select {
			case <-accepted:
			case <-time.After(2 * time.Second):
				t.Fatal("server did not accept the socket")
			}

			var bp Backpressure
			kaDone := make(chan error, 1)
			if tc.blockedAtStart {
				bp.beginWrite()
			}
			go func() {
				kaDone <- KeepAliveData(ctx, ws, interval, wait, bp.Active)
			}()
			if tc.blockedAtStart {
				// The relay is blocked across several ticks, so no pings are sent.
				time.Sleep(2*interval + wait/2)
			} else {
				// A ping starts with no blocked write. A write begins and ends during its wait,
				// and the answer arrives after the ping timeout.
				time.Sleep(3 * interval)
				bp.beginWrite()
				time.Sleep(wait/2 - interval)
			}
			bp.endWrite()
			// The server answers pings only after the first timeout. The socket must still be alive.
			time.Sleep(wait)
			release()
			time.Sleep(2 * interval)
			select {
			case err := <-kaDone:
				t.Fatalf("data keepalive closed a healthy socket after a missed pong: %v", err)
			default:
			}

			cancel()
			select {
			case err := <-kaDone:
				if err != nil {
					t.Fatalf("data keepalive returned %v after cancel", err)
				}
			case <-time.After(2 * time.Second):
				t.Fatal("data keepalive did not stop after cancel")
			}
		})
	}
}

func TestKeepAliveDataIgnoresMissedPongWithoutStall(t *testing.T) {
	release := make(chan struct{})
	accepted := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		close(accepted)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		<-release
	}))
	defer func() {
		close(release)
		srv.Close()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	select {
	case <-accepted:
	case <-ctx.Done():
		t.Fatal("server did not accept the socket")
	}
	go ws.CloseRead(context.Background())
	kaDone := make(chan error, 1)
	go func() {
		kaDone <- KeepAliveData(ctx, ws, 20*time.Millisecond, 40*time.Millisecond, func() bool { return false })
	}()
	// Stay silent through several ping timeouts. The data socket must stay open.
	time.Sleep(200 * time.Millisecond)
	select {
	case err := <-kaDone:
		t.Fatalf("data keepalive stopped on missed pongs without a stall: %v", err)
	default:
	}
	cancel()
	select {
	case err := <-kaDone:
		if err != nil {
			t.Fatalf("data keepalive returned %v after cancel", err)
		}
	case <-time.After(time.Second):
		t.Fatal("data keepalive did not stop after cancel")
	}
}

func TestKeepAliveDataSkipsPingsWhileStalled(t *testing.T) {
	var pings atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, &websocket.AcceptOptions{
			OnPingReceived: func(context.Context, []byte) bool {
				pings.Add(1)
				return true
			},
		})
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			if _, _, err := conn.Read(context.Background()); err != nil {
				return
			}
		}
	}))
	defer srv.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	go ws.CloseRead(context.Background())

	var stalled atomic.Bool
	stalled.Store(true)
	kaDone := make(chan error, 1)
	go func() {
		kaDone <- KeepAliveData(ctx, ws, 20*time.Millisecond, 40*time.Millisecond, stalled.Load)
	}()
	time.Sleep(200 * time.Millisecond)
	if got := pings.Load(); got != 0 {
		t.Fatalf("server received %d pings while the relay reported backpressure, want 0", got)
	}
	stalled.Store(false)
	deadline := time.Now().Add(2 * time.Second)
	for pings.Load() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("server received no pings after the stall cleared")
		}
		select {
		case err := <-kaDone:
			t.Fatalf("data keepalive stopped after the stall cleared: %v", err)
		default:
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case err := <-kaDone:
		if err != nil {
			t.Fatalf("data keepalive returned %v after cancel", err)
		}
	case <-time.After(time.Second):
		t.Fatal("data keepalive did not stop after cancel")
	}
}

// TestKeepAliveDataSurvivesInnerControlWriteTimeout reproduces production
// timing: wait is HeartbeatTimeout (10s), longer than coder/websocket's inner
// 5 second control write timeout. A relay write starts holding the socket write
// lock after the ping's stalled check (stalled reports false throughout). The
// ping write fails on the inner 5 second deadline while the outer wait context
// is still live. KeepAliveData must treat that as a ping timeout, keep the
// socket open, and keep pinging once the write finishes.
func TestKeepAliveDataSurvivesInnerControlWriteTimeout(t *testing.T) {
	accepted := make(chan struct{})
	releaseServer := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseServer) }) }
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		close(accepted)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		<-releaseServer
		for {
			if _, _, err := conn.Read(context.Background()); err != nil {
				return
			}
		}
	}))
	defer func() {
		release()
		srv.Close()
	}()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	go ws.CloseRead(ctx)
	select {
	case <-accepted:
	case <-ctx.Done():
		t.Fatal("server did not accept the socket")
	}

	// Fill TCP buffers with unread messages so a relay write holds ws's write
	// lock inside the library. The server reads nothing until release().
	payload := make([]byte, 16<<10)
	stopWrites := make(chan struct{})
	writeDone := make(chan error, 1)
	go func() {
		for {
			select {
			case <-stopWrites:
				writeDone <- nil
				return
			default:
			}
			wctx, wcancel := context.WithTimeout(ctx, 20*time.Second)
			err := ws.Write(wctx, websocket.MessageBinary, payload)
			wcancel()
			if err != nil {
				writeDone <- err
				return
			}
		}
	}()
	// Confirm the writer is still running (and not failing on a closed socket)
	// after buffers have filled.
	time.Sleep(50 * time.Millisecond)
	select {
	case err := <-writeDone:
		t.Fatalf("relay write finished before blocking: %v", err)
	default:
	}

	kaDone := make(chan error, 1)
	go func() {
		kaDone <- KeepAliveData(ctx, ws, 50*time.Millisecond, HeartbeatTimeout, func() bool { return false })
	}()

	// One long wait past the library's 5 second inner control write timeout.
	time.Sleep(6 * time.Second)
	select {
	case err := <-kaDone:
		t.Fatalf("KeepAliveData closed a healthy socket after inner 5s control write timeout: %v", err)
	default:
	}

	// Drain the relay write and prove pings and writes still work on the socket.
	release()
	close(stopWrites)
	if err := <-writeDone; err != nil {
		t.Fatalf("blocked relay write failed after drain: %v", err)
	}
	pingCtx, pingCancel := context.WithTimeout(ctx, 2*time.Second)
	err = ws.Ping(pingCtx)
	pingCancel()
	if err != nil {
		t.Fatalf("ping after inner control write timeout failed: %v", err)
	}

	cancel()
	select {
	case err := <-kaDone:
		if err != nil {
			t.Fatalf("data keepalive returned %v after cancel", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("data keepalive did not stop after cancel")
	}
}

func TestKeepAliveDataClosesOnNonTimeoutPingError(t *testing.T) {
	release := make(chan struct{})
	accepted := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		close(accepted)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		<-release
	}))
	defer func() {
		close(release)
		srv.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	select {
	case <-accepted:
	case <-ctx.Done():
		t.Fatal("server did not accept the socket")
	}
	ws.CloseNow()
	start := time.Now()
	err = KeepAliveData(ctx, ws, 20*time.Millisecond, 500*time.Millisecond, func() bool { return false })
	if err == nil {
		t.Fatal("data keepalive returned nil on a closed socket")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("closed data socket took %v to report", elapsed)
	}
}

func TestDialWSUsesHybridPostQuantumOuterTLS(t *testing.T) {
	curves := make(chan tls.CurveID, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS != nil {
			curves <- r.TLS.CurveID
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		<-conn.CloseRead(context.Background()).Done()
	}))
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, CurvePreferences: identity.PQCurvePreferences()}
	srv.StartTLS()
	defer srv.Close()

	transport := wsHTTPClient.Transport.(*http.Transport)
	pool := x509.NewCertPool()
	pool.AddCert(srv.Certificate())
	oldRoots := transport.TLSClientConfig.RootCAs
	transport.TLSClientConfig.RootCAs = pool
	defer func() { transport.TLSClientConfig.RootCAs = oldRoots }()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := DialWS(ctx, srv.URL, "/", "test-token")
	if err != nil {
		t.Fatalf("DialWS over TLS 1.3: %v", err)
	}
	defer conn.CloseNow()
	select {
	case id := <-curves:
		switch id {
		case tls.X25519MLKEM768, tls.SecP256r1MLKEM768, tls.SecP384r1MLKEM1024:
			t.Logf("outer TLS negotiated %v", id)
		default:
			t.Fatalf("outer TLS negotiated %v, want a hybrid ML-KEM group", id)
		}
	case <-ctx.Done():
		t.Fatal("server saw no TLS connection state")
	}
}

type halfCloseConn struct {
	net.Conn
}

func (c halfCloseConn) CloseWrite() error {
	return c.Close()
}

func TestRelaySurvivesPausedReader(t *testing.T) {
	const interval = 20 * time.Millisecond
	const wait = 35 * time.Millisecond
	const first = "before pause"
	const second = "after pause"

	sendAfter := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		go func() {
			for {
				if _, _, err := conn.Read(context.Background()); err != nil {
					return
				}
			}
		}()
		if err := conn.Write(context.Background(), websocket.MessageBinary, []byte(first)); err != nil {
			return
		}
		<-sendAfter
		_ = conn.Write(context.Background(), websocket.MessageBinary, []byte(second))
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	raw := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	localApp, relayLocal := net.Pipe()
	defer localApp.Close()

	var bp Backpressure
	kaDone := make(chan error, 1)
	go func() {
		kaDone <- KeepAliveData(ctx, ws, interval, wait, bp.Active)
	}()
	relayDone := make(chan struct{})
	go func() {
		RelayWithBackpressure(halfCloseConn{raw}, relayLocal, &bp)
		close(relayDone)
	}()

	deadline := time.Now().Add(2 * time.Second)
	for !bp.Active() {
		if time.Now().After(deadline) {
			t.Fatal("relay never blocked writing to the paused reader")
		}
		select {
		case <-relayDone:
			t.Fatal("relay ended before the reader paused")
		default:
		}
		time.Sleep(time.Millisecond)
	}

	// Stay paused through many heartbeat intervals and timeouts.
	pauseUntil := time.Now().Add(8 * (interval + wait))
	for time.Now().Before(pauseUntil) {
		select {
		case err := <-kaDone:
			t.Fatalf("data keepalive stopped during the reader pause: %v", err)
		case <-relayDone:
			t.Fatal("relay stopped during the reader pause")
		default:
			time.Sleep(5 * time.Millisecond)
		}
	}

	localApp.SetReadDeadline(time.Now().Add(2 * time.Second))
	gotFirst := make([]byte, len(first))
	if _, err := io.ReadFull(localApp, gotFirst); err != nil || string(gotFirst) != first {
		t.Fatalf("first message after pause: %q err=%v", gotFirst, err)
	}
	close(sendAfter)
	gotSecond := make([]byte, len(second))
	if _, err := io.ReadFull(localApp, gotSecond); err != nil || string(gotSecond) != second {
		t.Fatalf("second message after pause: %q err=%v", gotSecond, err)
	}
	select {
	case err := <-kaDone:
		t.Fatalf("data keepalive stopped after the pause: %v", err)
	default:
	}

	cancel()
	localApp.Close()
	ws.CloseNow()
	select {
	case <-relayDone:
	case <-time.After(time.Second):
		t.Fatal("relay did not stop after close")
	}
	select {
	case <-kaDone:
	case <-time.After(time.Second):
		t.Fatal("data keepalive did not stop after close")
	}
}

func tcpPair(t *testing.T) (relaySide, peerSide *net.TCPConn) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	accepted := make(chan *net.TCPConn, 1)
	go func() {
		conn, err := ln.Accept()
		if err == nil {
			accepted <- conn.(*net.TCPConn)
		}
	}()
	dialed, err := net.Dial("tcp", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server := <-accepted
	t.Cleanup(func() {
		dialed.Close()
		server.Close()
	})
	return server, dialed.(*net.TCPConn)
}

func TestRelayResetsTCPPeerOnAbort(t *testing.T) {
	aRelay, aPeer := net.Pipe()
	bRelay, bPeer := tcpPair(t)
	done := make(chan struct{})
	go func() {
		Relay(aRelay, bRelay)
		close(done)
	}()
	// Closing the net.Pipe end gives the relay read and write errors.
	aRelay.Close()
	defer aPeer.Close()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("relay did not stop after the peer aborted")
	}
	_ = bPeer.SetReadDeadline(time.Now().Add(time.Second))
	_, err := bPeer.Read(make([]byte, 1))
	if err == nil {
		t.Fatal("TCP peer read succeeded after an aborted session")
	}
	if errors.Is(err, io.EOF) {
		t.Fatalf("aborted session reached the TCP peer as a clean EOF: %v", err)
	}
	if !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("TCP peer read error = %v, want connection reset", err)
	}
}

func TestRelayResetsTCPPeerWhenWebSocketDrops(t *testing.T) {
	accepted := make(chan *websocket.Conn, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		accepted <- conn
		<-release
		conn.CloseNow()
	}))
	defer func() {
		close(release)
		srv.Close()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http")+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	raw := websocket.NetConn(ctx, ws, websocket.MessageBinary)
	bRelay, bPeer := tcpPair(t)
	done := make(chan struct{})
	go func() {
		Relay(raw, bRelay)
		close(done)
	}()
	serverConn := <-accepted
	serverConn.CloseNow()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		cancel()
		bPeer.Close()
		ws.CloseNow()
		t.Fatal("relay treated a dropped WebSocket as a clean half-close")
	}
	_ = bPeer.SetReadDeadline(time.Now().Add(time.Second))
	_, err = bPeer.Read(make([]byte, 1))
	if err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("TCP peer saw a clean result after WebSocket drop: %v", err)
	}
	if !errors.Is(err, syscall.ECONNRESET) {
		t.Fatalf("TCP peer read error = %v, want connection reset", err)
	}
}

func TestRelayPreservesCleanHalfClose(t *testing.T) {
	aRelay, aPeer := tcpPair(t)
	bRelay, bPeer := tcpPair(t)
	done := make(chan struct{})
	go func() {
		Relay(aRelay, bRelay)
		close(done)
	}()
	_ = aPeer.SetDeadline(time.Now().Add(2 * time.Second))
	_ = bPeer.SetDeadline(time.Now().Add(2 * time.Second))
	if _, err := aPeer.Write([]byte("request")); err != nil {
		t.Fatal(err)
	}
	if err := aPeer.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	gotRequest, err := io.ReadAll(bPeer)
	if err != nil || string(gotRequest) != "request" {
		t.Fatalf("request after clean write close: %q err=%v", gotRequest, err)
	}
	if _, err := bPeer.Write([]byte("response")); err != nil {
		t.Fatal(err)
	}
	if err := bPeer.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	gotResponse, err := io.ReadAll(aPeer)
	if err != nil || string(gotResponse) != "response" {
		t.Fatalf("response after clean write close: %q err=%v", gotResponse, err)
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("relay did not finish after both clean write closes")
	}
}
