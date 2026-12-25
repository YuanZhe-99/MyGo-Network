//go:build windows

package nodeid

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// computeLocalNodeID derives the deterministic Windows NodeID from MachineGuid
// combined with the system boot volume serial number so cloned OS images differ
// while unprivileged user processes and LocalSystem helpers produce the exact same ID.
func computeLocalNodeID(_ func() (NodeID, error)) (NodeID, error) {
	guid, err := readWindowsMachineGUID()
	if err != nil || strings.TrimSpace(guid) == "" {
		return NodeID{}, fmt.Errorf("%w: windows MachineGuid unavailable", ErrUnavailable)
	}
	serialHex, _ := readWindowsSystemBootVolumeSerial()
	if serialHex != "" {
		return Derive("windows", guid, serialHex), nil
	}
	return Derive("windows", guid), nil
}

// readWindowsMachineGUID reads HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid
// from the 64-bit registry view so 32-bit and 64-bit callers agree.
func readWindowsMachineGUID() (string, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, `SOFTWARE\Microsoft\Cryptography`, registry.QUERY_VALUE|registry.WOW64_64KEY)
	if err != nil {
		return "", err
	}
	defer k.Close()
	s, _, err := k.GetStringValue("MachineGuid")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(s), nil
}

// readWindowsSystemBootVolumeSerial queries GetVolumeInformationW on the Windows
// system drive root (resolved via GetSystemDirectory with SystemDrive fallback).
func readWindowsSystemBootVolumeSerial() (string, error) {
	root := windowsSystemDriveRoot()
	if root == "" {
		return "", ErrUnavailable
	}
	rootPtr, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return "", err
	}
	var serial uint32
	if err := windows.GetVolumeInformation(rootPtr, nil, 0, &serial, nil, nil, nil, 0); err != nil {
		return "", err
	}
	return fmt.Sprintf("%08x", serial), nil
}

// windowsSystemDriveRoot returns the trailing-backslash volume root (e.g. "C:\")
// holding the active Windows installation.
func windowsSystemDriveRoot() string {
	if sysDir, err := windows.GetSystemDirectory(); err == nil && sysDir != "" {
		if vol := filepath.VolumeName(sysDir); vol != "" {
			return vol + `\`
		}
	}
	if drv := strings.TrimSpace(os.Getenv("SystemDrive")); drv != "" {
		drv = strings.TrimRight(drv, `\/`)
		if !strings.HasSuffix(drv, ":") {
			drv += ":"
		}
		return drv + `\`
	}
	return ""
}
