//go:build windows

package androidbridge

import (
	"errors"
	"net"
)

// ConnFromFD is unsupported on Windows desktop targets; Android Binder
// Os.socketpair FDs only exist on Unix/Android kernels.
func ConnFromFD(_ int, _ string) (net.Conn, error) {
	return nil, errors.ErrUnsupported
}
