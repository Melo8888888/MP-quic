//go:build !linux

package quic

// setBindToDevice is a no-op on non-Linux platforms.
func setBindToDevice(fd int, ifn string) error { return nil }

// setSocketMark is a no-op on non-Linux platforms.
func setSocketMark(fd int, mark int) error { return nil }
