//go:build windows

package netaddr

import (
	"os/exec"
	"syscall"
)

// hideCmdWindow suppresses transient console windows when running CLI probes on Windows.
func hideCmdWindow(cmd *exec.Cmd) {
	if cmd == nil {
		return
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000}
}
