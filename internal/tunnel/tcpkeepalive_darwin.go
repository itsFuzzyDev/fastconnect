//go:build darwin

package tunnel

import (
	"syscall"
	"time"
)

// TCP_RXT_CONNDROPTIME is defined in macOS netinet/tcp.h. The kernel expects
// seconds and drops a connection after this long in a retransmission episode.
const tcpRXTConnDropTime = 0x80

func setTCPUnackedTimeout(c syscall.RawConn) error {
	var sockErr error
	if err := c.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpRXTConnDropTime, int(TCPUserTimeout/time.Second))
	}); err != nil {
		return err
	}
	return sockErr
}
