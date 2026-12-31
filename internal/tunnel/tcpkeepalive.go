package tunnel

import (
	"net"
	"syscall"
	"time"
)

// TCP keepalive settings for persistent hub connections. Data sockets use pings
// as traffic only, so a missing pong does not close them. The TCP stack removes a
// dead peer instead.
const (
	TCPKeepAliveIdle     = 30 * time.Second
	TCPKeepAliveInterval = 10 * time.Second
	TCPKeepAliveCount    = 3
	TCPUserTimeout       = 60 * time.Second
)

// TCPKeepAliveConfig enables keepalive probes on dialed and accepted sockets.
func TCPKeepAliveConfig() net.KeepAliveConfig {
	return net.KeepAliveConfig{
		Enable:   true,
		Idle:     TCPKeepAliveIdle,
		Interval: TCPKeepAliveInterval,
		Count:    TCPKeepAliveCount,
	}
}

// TCPControl bounds unacknowledged TCP retransmissions. Linux sets
// TCP_USER_TIMEOUT. macOS sets TCP_RXT_CONNDROPTIME. Other systems do nothing.
func TCPControl(network, address string, c syscall.RawConn) error {
	return setTCPUnackedTimeout(c)
}
