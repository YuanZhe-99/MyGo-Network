//go:build darwin

package nodeid

import (
	"context"
	"fmt"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

var (
	darwinPlatformUUIDRe = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([^"]+)"`)
	darwinPlistVolUUIDRe = regexp.MustCompile(`<key>VolumeUUID</key>\s*<string>([^<]+)</string>`)
	darwinPlainVolUUIDRe = regexp.MustCompile(`(?m)^\s*Volume UUID:\s*(\S+)\s*$`)
)

// computeLocalNodeID derives the deterministic macOS NodeID from IOPlatformUUID
// combined with the /System/Volumes/Data APFS volume UUID.
func computeLocalNodeID(_ func() (NodeID, error)) (NodeID, error) {
	platUUID := readDarwinPlatformUUID()
	if platUUID == "" {
		return NodeID{}, fmt.Errorf("%w: macOS IOPlatformUUID unavailable", ErrUnavailable)
	}
	return volumeIdentity("darwin", platUUID, readDarwinDataVolumeUUID())
}

// readDarwinPlatformUUID extracts IOPlatformUUID from IORegistry.
func readDarwinPlatformUUID() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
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
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "/usr/sbin/diskutil", "info", "-plist", "/System/Volumes/Data").Output(); err == nil {
		if m := darwinPlistVolUUIDRe.FindSubmatch(out); m != nil {
			return strings.TrimSpace(string(m[1]))
		}
	}
	if out, err := exec.CommandContext(ctx, "/usr/sbin/diskutil", "info", "/System/Volumes/Data").Output(); err == nil {
		if m := darwinPlainVolUUIDRe.FindSubmatch(out); m != nil {
			return strings.TrimSpace(string(m[1]))
		}
	}
	return ""
}
