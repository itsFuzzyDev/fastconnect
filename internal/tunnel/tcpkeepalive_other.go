//go:build !linux && !darwin

package tunnel

import "syscall"

func setTCPUnackedTimeout(c syscall.RawConn) error {
	return nil
}
