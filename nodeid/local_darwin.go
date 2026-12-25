//go:build darwin

package nodeid

import (
	"fmt"
	"os/exec"
	"regexp"
	"strings"
)

var (
	darwinPlatformUUIDRe = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([^"]+)"`)
	darwinPlistVolUUIDRe = regexp.MustCompile(`<key>VolumeUUID</key>\s*<string>([^<]+)</string>`)
	darwinPlainVolUUIDRe = regexp.MustCompile(`(?m)^\s*Volume UUID:\s*(\S+)\s*$`)
)

// computeLocalNodeID derives the deterministic macOS NodeID from IOPlatformUUID
// combined with the /System/Volumes/Data APFS volume UUID (falling back to
// IOPlatformUUID alone when the volume query fails).
func computeLocalNodeID(_ func() (NodeID, error)) (NodeID, error) {
	platUUID := readDarwinPlatformUUID()
	if platUUID == "" {
		return NodeID{}, fmt.Errorf("%w: macOS IOPlatformUUID unavailable", ErrUnavailable)
	}
	if volUUID := readDarwinDataVolumeUUID(); volUUID != "" {
		return Derive("darwin", platUUID, volUUID), nil
	}
	return Derive("darwin", platUUID), nil
}

// readDarwinPlatformUUID extracts IOPlatformUUID from IORegistry.
func readDarwinPlatformUUID() string {
	out, err := exec.Command("/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
	if err != nil {
		return ""
	}
	if m := darwinPlatformUUIDRe.FindSubmatch(out); m != nil {
		return strings.TrimSpace(string(m[1]))
	}
	return ""
}

// readDarwinDataVolumeUUID queries diskutil for /System/Volumes/Data's VolumeUUID.
func readDarwinDataVolumeUUID() string {
	if out, err := exec.Command("/usr/sbin/diskutil", "info", "-plist", "/System/Volumes/Data").Output(); err == nil {
		if m := darwinPlistVolUUIDRe.FindSubmatch(out); m != nil {
			return strings.TrimSpace(string(m[1]))
		}
	}
	if out, err := exec.Command("/usr/sbin/diskutil", "info", "/System/Volumes/Data").Output(); err == nil {
		if m := darwinPlainVolUUIDRe.FindSubmatch(out); m != nil {
			return strings.TrimSpace(string(m[1]))
		}
	}
	return ""
}
