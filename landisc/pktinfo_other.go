//go:build !linux && !darwin && !windows

package landisc

import "errors"

// enablePacketInfo selects zone and prefix matching on other platforms.
func enablePacketInfo(uintptr, bool) error { return errors.ErrUnsupported }

// packetIndex returns unknown without ancillary packet data.
func packetIndex([]byte) int { return 0 }
