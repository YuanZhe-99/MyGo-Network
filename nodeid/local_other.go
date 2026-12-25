//go:build !windows && !(linux && !android) && !darwin && !android

package nodeid

import "fmt"

// computeLocalNodeID reports ErrUnavailable on unsupported platforms unless an
// explicit provider is registered.
func computeLocalNodeID(provider func() (NodeID, error)) (NodeID, error) {
	if provider != nil {
		return provider()
	}
	return NodeID{}, fmt.Errorf("%w: unsupported operating system", ErrUnavailable)
}
