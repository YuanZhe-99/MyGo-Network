//go:build linux && !android

package nodeid

import (
	"fmt"
	"os"
	"strings"
)

// computeLocalNodeID derives the deterministic Linux NodeID from /etc/machine-id
// (falling back to /var/lib/dbus/machine-id).
func computeLocalNodeID(_ func() (NodeID, error)) (NodeID, error) {
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		data, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		if id := strings.TrimSpace(string(data)); validMachineID(id) {
			return Derive("linux", id), nil
		}
	}
	return NodeID{}, fmt.Errorf("%w: linux machine-id not found", ErrUnavailable)
}
