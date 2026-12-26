package bridge

import (
	"context"
	"io"
	"net"
	"testing"
)

// TestManagerRevokedHandoff exercises the gap between Accept and callback admission.
func TestManagerRevokedHandoff(t *testing.T) {
	m := &Manager{sessionRunning: true, connected: true, serviceHeldOnHub: true,
		status: &Status{Dataplane: DataplaneAndroidUserspace, Capabilities: []string{CapabilityListenTCP}},
	}
	m.cfg.OnInbound = func(c net.Conn) {
		c.Close()
		t.Error("revoked stream delivered")
	}
	ctx, cancel := context.WithCancel(t.Context())
	m.mu.Lock()
	m.resources[inboundResource].cancel = cancel
	m.inboundDesired = true
	m.stopInboundLocked()
	// A replacement listener is already desired when the old delivery runs.
	m.inboundDesired = true
	m.mu.Unlock()
	local, remote := net.Pipe()
	defer remote.Close()
	ready := make(chan struct{})
	m.handoffInbound(ctx, local, ready)
	<-ready
	if m.inboundConfirmed {
		t.Fatal("old stream confirmed a replacement listener")
	}
	if _, err := remote.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal("revoked stream was not closed")
	}
}
