package main

import (
	"context"
	"net"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestDialTargetPrefersIPv4Loopback(t *testing.T) {
	ln4, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln4.Close()
	port := ln4.Addr().(*net.TCPAddr).Port
	ln6, err := net.Listen("tcp6", net.JoinHostPort("::1", strconv.Itoa(port)))
	if err != nil {
		t.Skipf("IPv6 loopback is not available for a same-port listener: %v", err)
	}
	defer ln6.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := dialTarget(ctx, port)
	if err != nil {
		t.Fatalf("dialTarget: %v", err)
	}
	defer conn.Close()
	if addr, ok := conn.RemoteAddr().(*net.TCPAddr); !ok || !addr.IP.Equal(net.IPv4(127, 0, 0, 1)) {
		t.Fatalf("first dial went to %v, want 127.0.0.1", conn.RemoteAddr())
	}
	_ = ln4.(*net.TCPListener).SetDeadline(time.Now().Add(2 * time.Second))
	accepted, err := ln4.Accept()
	if err != nil {
		t.Fatalf("IPv4 loopback listener got no connection: %v", err)
	}
	accepted.Close()
	_ = ln6.(*net.TCPListener).SetDeadline(time.Now().Add(75 * time.Millisecond))
	if extra, err := ln6.Accept(); err == nil {
		extra.Close()
		t.Fatal("dialTarget also connected to IPv6 loopback while IPv4 loopback worked")
	}
}

func TestDialTargetFallsBackToIPv6Loopback(t *testing.T) {
	var ln6 net.Listener
	var port int
	for attempt := 0; attempt < 10; attempt++ {
		ln, err := net.Listen("tcp6", "[::1]:0")
		if err != nil {
			t.Skipf("IPv6 loopback is not available: %v", err)
		}
		p := ln.Addr().(*net.TCPAddr).Port
		probe, err := net.Listen("tcp4", net.JoinHostPort("127.0.0.1", strconv.Itoa(p)))
		if err == nil {
			probe.Close()
			ln6, port = ln, p
			break
		}
		ln.Close()
	}
	if ln6 == nil {
		t.Fatal("could not find a port with IPv4 loopback refused and IPv6 loopback available")
	}
	defer ln6.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := dialTarget(ctx, port)
	if err != nil {
		t.Fatalf("dialTarget fell back failed: %v", err)
	}
	defer conn.Close()
	addr, ok := conn.RemoteAddr().(*net.TCPAddr)
	if !ok || !addr.IP.Equal(net.IPv6loopback) {
		t.Fatalf("fallback dial went to %v, want ::1", conn.RemoteAddr())
	}
	_ = ln6.(*net.TCPListener).SetDeadline(time.Now().Add(2 * time.Second))
	accepted, err := ln6.Accept()
	if err != nil {
		t.Fatalf("IPv6 loopback listener got no connection: %v", err)
	}
	accepted.Close()
}

func TestDialTargetReportsBothLoopbackFailures(t *testing.T) {
	ln, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	ln.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	conn, err := dialTarget(ctx, port)
	if err == nil {
		conn.Close()
		t.Fatalf("dialTarget found a service on closed port %d", port)
	}
	for _, want := range []string{"127.0.0.1", "::1"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("dialTarget error %q does not mention %s", err, want)
		}
	}
}
