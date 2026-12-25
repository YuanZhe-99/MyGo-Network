//go:build !windows

package netaddr

import "os/exec"

// hideCmdWindow is a no-op on non-Windows platforms.
func hideCmdWindow(_ *exec.Cmd) {}
