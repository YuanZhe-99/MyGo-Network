//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package etcores

import (
	"os"

	"golang.org/x/sys/unix"
)

// tryLock acquires a nonblocking advisory lock tied to the open file description.
func tryLock(f *os.File, exclusive bool) error {
	mode := unix.LOCK_SH
	if exclusive {
		mode = unix.LOCK_EX
	}
	err := unix.Flock(int(f.Fd()), mode|unix.LOCK_NB)
	if err == unix.EWOULDBLOCK || err == unix.EINTR {
		return ErrInUse
	}
	return err
}

// unlockFile drops the advisory lock by closing its only descriptor.
func unlockFile(f *os.File) { _ = f.Close() }
