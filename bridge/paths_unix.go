//go:build !windows

package bridge

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"github.com/YuanZhe-99/MyGo-Helper/localipc"
)

// SystemSocketPath returns the privileged HostHelper bridge AF_UNIX socket path.
func SystemSocketPath() string {
	if runtime.GOOS == "darwin" {
		return "/var/run/easytier-mygo/bridge.sock"
	}
	return "/run/easytier-mygo/bridge.sock"
}

// UserSocketPath returns the per-user App Network Assistant AF_UNIX socket path.
func UserSocketPath() string {
	return filepath.Join(userRuntimeDir(), "easytier-mygo", "bridge.sock")
}

// DefaultSocketPaths returns candidate desktop bridge socket paths in discovery order.
func DefaultSocketPaths() []string {
	sys := SystemSocketPath()
	usr := UserSocketPath()
	if sys == usr {
		return []string{usr}
	}
	return []string{sys, usr}
}

// DefaultUserPermissions returns localipc.Permissions restricting access to the current UID.
func DefaultUserPermissions() localipc.Permissions {
	return localipc.Permissions{
		OwnerUID: uint32(os.Getuid()),
		Private:  true,
	}
}

// DefaultHelperPermissions returns localipc.Permissions for a root/helper-owned
// bridge socket allowing local desktop users to reach least-privilege App Network Assistant ops.
func DefaultHelperPermissions(_ ...string) localipc.Permissions {
	return localipc.Permissions{
		OwnerUID:        uint32(os.Getuid()),
		AllowOthersRead: true,
	}
}

// userRuntimeDir resolves the per-user runtime directory for Unix sockets.
func userRuntimeDir() string {
	if base := os.Getenv("XDG_RUNTIME_DIR"); base != "" {
		return base
	}
	return filepath.Join(os.TempDir(), fmt.Sprintf("easytier-mygo-%d", os.Getuid()))
}

// secureSocket applies the configured Unix group and socket mode via MyGo-Helper/localipc.
func secureSocket(path string, mode os.FileMode, group int, _ localipc.Permissions) error {
	return localipc.SecureSocket(path, mode, group)
}
