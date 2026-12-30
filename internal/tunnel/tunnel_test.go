package tunnel

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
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
