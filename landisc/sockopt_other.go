//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly

package landisc

import (
	"errors"
	"net"
	"syscall"
)

var errUnsupportedPlatform = errors.New("landisc: multicast socket options unsupported on this platform")

// setupIPv6 rejects unsupported multicast operations.
func setupIPv6(uintptr, [16]byte, int, bool) error { return errUnsupportedPlatform }

func reuseControl(_, _ string, _ syscall.RawConn) error {
	return nil
}

func disableUDPConnReset(_ *net.UDPConn) {}

func configureMulticastSocket(_ *net.UDPConn, _ int, _ bool) error {
	return errUnsupportedPlatform
}

func joinMulticastGroup(_ *net.UDPConn, _, _ [4]byte) error {
	return errUnsupportedPlatform
}

func setMulticastInterface(_ *net.UDPConn, _ [4]byte) error {
	return errUnsupportedPlatform
}
