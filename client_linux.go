//go:build linux

package quic

import (
	"golang.org/x/sys/unix"
)

// setBindToDevice binds the socket to the given interface name via SO_BINDTODEVICE.
func setBindToDevice(fd int, ifn string) error {
	return unix.SetsockoptString(fd, unix.SOL_SOCKET, unix.SO_BINDTODEVICE, ifn)
}

// setSocketMark sets SO_MARK on the socket if a positive mark is provided.
func setSocketMark(fd int, mark int) error {
	if mark <= 0 {
		return nil
	}
	return unix.SetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_MARK, mark)
}
