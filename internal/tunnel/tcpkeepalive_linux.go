//go:build linux

package tunnel

import (
	"syscall"
	"time"
)

// TCP_USER_TIMEOUT is defined in Linux netinet/tcp.h. Not every Go syscall
// table exports it, so keep its stable Linux value here.
const tcpUserTimeout = 0x12

func setTCPUnackedTimeout(c syscall.RawConn) error {
	var sockErr error
	if err := c.Control(func(fd uintptr) {
		sockErr = syscall.SetsockoptInt(int(fd), syscall.IPPROTO_TCP, tcpUserTimeout, int(TCPUserTimeout/time.Millisecond))
	}); err != nil {
		return err
	}
	return sockErr
}
