//go:build android

package nodeid

import "fmt"

// computeLocalNodeID invokes the registered Android cross-APK consensus provider.
func computeLocalNodeID(provider func() (NodeID, error)) (NodeID, error) {
	if provider == nil {
		return NodeID{}, fmt.Errorf("%w: android provider not registered", ErrUnavailable)
	}
	return provider()
}
