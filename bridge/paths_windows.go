//go:build windows

package bridge

import (
	"os"
	"path/filepath"

	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Helper/localipc"
)

// builtinUsersSID is the well-known Windows SID for BUILTIN\Users.
const builtinUsersSID = "S-1-5-32-545"

// SystemSocketPath returns the privileged HostHelper bridge AF_UNIX socket path
// resolved via Win32 FOLDERID_ProgramData (never trusting caller environment variables).
func SystemSocketPath() string {
	return filepath.Join(fsutil.ProgramDataDir(), "EasyTier MyGo", "bridge.sock")
}

// UserSocketPath returns the per-user App Network Assistant AF_UNIX socket path.
func UserSocketPath() string {
	return filepath.Join(userRuntimeDir(), "EasyTier MyGo", "bridge.sock")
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

// DefaultUserPermissions returns localipc.Permissions allowing only the current
// Windows user's non-restricted medium-or-higher integrity processes.
func DefaultUserPermissions() localipc.Permissions {
	return localipc.Permissions{
		OwnerSID: localipc.CurrentSID(),
		Private:  true,
	}
}

// DefaultHelperPermissions returns localipc.Permissions for a HostHelper-owned
// bridge socket that grants access to SYSTEM, elevated Administrators, explicit
// operatorSIDs (if provided), or local medium+ integrity desktop users when
// operatorSIDs is empty.
func DefaultHelperPermissions(operatorSIDs ...string) localipc.Permissions {
	perms := localipc.Permissions{
		OwnerSID:    localipc.CurrentSID(),
		WriteSIDs:   append([]string(nil), operatorSIDs...),
		AdminsWrite: true,
	}
	if len(operatorSIDs) == 0 {
		perms.AllowOthersRead = true
		perms.GroupSIDs = []string{builtinUsersSID}
	}
	return perms
}

// userRuntimeDir resolves the per-user runtime directory for Windows sockets.
func userRuntimeDir() string {
	if base := os.Getenv("LOCALAPPDATA"); base != "" {
		return base
	}
	return os.TempDir()
}

// secureSocket applies a Protected Explicit Windows DACL via MyGo-Helper/fsutil
// for shared helper sockets (mode&0o006 != 0), while preserving inherited
// per-user private directory ACLs for 0600 user sockets.
func secureSocket(path string, mode os.FileMode, _ int, perms localipc.Permissions) error {
	if mode&0o006 == 0 {
		return nil
	}
	allowUsers := perms.AllowOthersRead || len(perms.WriteSIDs) == 0
	return fsutil.LockDownSocketFile(path, perms.WriteSIDs, allowUsers)
}
