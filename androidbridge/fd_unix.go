//go:build !windows

package androidbridge

import (
	"fmt"
	"net"
	"os"
)

// ConnFromFD wraps a detached Unix socketpair file descriptor (such as one
// received via Android Binder ParcelFileDescriptor.detachFd()) into a net.Conn.
// Inputs: fd must be a valid non-negative AF_UNIX SOCK_STREAM descriptor; name labels the handle.
// Returns: a net.Conn owning a duplicated descriptor; the original fd is closed before return.
// Side effects: closes fd via os.File.Close after net.FileConn duplicates it, preventing FD leaks.
func ConnFromFD(fd int, name string) (net.Conn, error) {
	if fd < 0 {
		return nil, fmt.Errorf("%w: %d", ErrInvalidFD, fd)
	}
	if name == "" {
		name = "mygo-socketpair"
	}
	f := os.NewFile(uintptr(fd), name)
	if f == nil {
		return nil, fmt.Errorf("%w: %d", ErrInvalidFD, fd)
	}
	defer f.Close()
	return net.FileConn(f)
}
