//go:build !windows && !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly

package etcores

import "os"

// tryLock fails closed where cross-process locking is unavailable.
func tryLock(*os.File, bool) error { return ErrUnsupportedTarget }

// unlockFile closes the handle on platforms without advisory locking.
func unlockFile(f *os.File) { _ = f.Close() }
