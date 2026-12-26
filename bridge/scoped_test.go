package bridge

import (
	"bufio"
	"context"
	"io"
	"net"
	"testing"
	"time"
)

// TestLoopbackServiceScope checks per-listener projection, duplicate networks and revocation.
func TestLoopbackServiceScope(t *testing.T) {
	m := NewManager(ManagerConfig{})
	defer m.Close()
	m.mu.Lock()
	defer m.mu.Unlock()
	n := NetworkStatus{ID: "first", PublicNetID: "shared", Connected: true, CapabilitiesKnown: true, ScopedSOCKS5: true}
	second := n
	second.ID = "second"
	second.LoopbackTCPPorts = "1234,2345"
	raw := Status{Networks: []NetworkStatus{n, second}}
	m.applyStatusLocked(raw)
	view := WithLoopbackTCP(&raw, 2345)
	if view.Networks[0].InboundTCP || !view.Networks[1].InboundTCP || raw.Networks[1].InboundTCP || view.CallerRouted || SupportsInboundTCP(*view) {
		t.Fatal("invalid service projection")
	}
	for _, port := range []uint16{0, 234, 34, 123, 12345} {
		if WithLoopbackTCP(&raw, port).Networks[1].InboundTCP {
			t.Fatal("partial port match")
		}
	}
	for _, field := range []string{"offline", "unknown", "no proxy"} {
		copy := cloneStatus(raw)
		switch field {
		case "offline":
			copy.Networks[1].Connected = false
		case "unknown":
			copy.Networks[1].CapabilitiesKnown = false
		default:
			copy.Networks[1].ScopedSOCKS5 = false
		}
		if WithLoopbackTCP(&copy, 1234).Networks[1].InboundTCP {
			t.Fatal(field)
		}
	}
	second.LoopbackTCPPorts = "1234"
	if _, arb := m.applyStatusLocked(Status{Networks: []NetworkStatus{n, second}}); !arb {
		t.Fatal("duplicate network port withdrawal missed")
	}
}

// TestNetworkCapabilityTransitions separates telemetry from per-network readiness changes.
func TestNetworkCapabilityTransitions(t *testing.T) {
	m := NewManager(ManagerConfig{})
	defer m.Close()
	m.mu.Lock()
	defer m.mu.Unlock()
	network := NetworkStatus{ID: "home", PublicNetID: "public", Connected: true, CapabilitiesKnown: true}
	update := func() (bool, bool) { return m.applyStatusLocked(Status{Networks: []NetworkStatus{network}}) }
	if changed, arb := update(); !changed || !arb {
		t.Fatal("initial snapshot ignored")
	}
	for i := range 1000 {
		network.PeerCount = i
		if changed, arb := update(); changed || arb {
			t.Fatal("telemetry requested work")
		}
	}
	network.InboundTCP = true
	if changed, arb := update(); !changed || !arb {
		t.Fatal("listener readiness ignored")
	}
	network.ScopedSOCKS5 = true
	if changed, arb := update(); !changed || !arb {
		t.Fatal("proxy readiness ignored")
	}
}

// TestUnknownToEmptyRoutes requires one publication when the initial peer set becomes authoritative.
func TestUnknownToEmptyRoutes(t *testing.T) {
	if samePeerRoutes(nil, []PeerRecord{}) || !samePeerRoutes([]PeerRecord{}, []PeerRecord{}) {
		t.Fatal("unknown peer set treated as a withdrawal")
	}
}

// TestDuplicateListenerTransition tracks the first inbound-capable network independently of outbound priority.
func TestDuplicateListenerTransition(t *testing.T) {
	m := NewManager(ManagerConfig{})
	defer m.Close()
	m.mu.Lock()
	defer m.mu.Unlock()
	first := NetworkStatus{ID: "out", PublicNetID: "public", CapabilitiesKnown: true, Connected: true}
	second := first
	second.ID = "listener"
	update := func() bool {
		_, arb := m.applyStatusLocked(Status{Networks: []NetworkStatus{first, second}})
		return arb
	}
	update()
	second.InboundTCP = true
	if !update() {
		t.Error("missed newly usable inbound route")
	}
	second.PeerCount++
	if update() {
		t.Error("telemetry changed arbitration")
	}
	second.Connected = false
	if !update() {
		t.Error("missed inbound withdrawal")
	}
}

// TestProxyScopeOwnership checks withdrawal, overlapping addresses and legacy uniqueness.
func TestProxyScopeOwnership(t *testing.T) {
	st := Status{Networks: []NetworkStatus{{ID: "a", Connected: true}, {ID: "b", Connected: true}}}
	const ip = "10.1.1.4"
	peers := []PeerRecord{{Paths: []PeerPath{{NetworkID: "a", IPv4: ip}, {NetworkID: "b", IPv4: ip}}}}
	if _, err := ProxyScope(st, "a", ip, peers); err == nil {
		t.Fatal("ambiguous legacy route")
	}
	st.Networks[0].ScopedSOCKS5 = true
	if id, err := ProxyScope(st, "a", ip, peers); id != "a" || err != nil {
		t.Fatal(id, err)
	}
	if _, err := ProxyScope(st, "", ip, peers); err == nil {
		t.Fatal("ambiguous automatic route")
	}
	st.Networks[0].Connected = false
	if _, err := ProxyScope(st, "a", ip, peers); err == nil {
		t.Fatal("withdrawn scope")
	}
	if id, err := ProxyScope(st, "b", ip, peers); id != "" || err != nil {
		t.Fatal("single legacy route refused")
	}
}

// scopedFixture accepts only a single local network and has no default route.
type scopedFixture struct{ Handler }

// PrepareSOCKS5 models a backend selection before the protocol upgrade.
func (scopedFixture) PrepareSOCKS5(_ context.Context, _ Caller, id string) (func(net.Conn) error, error) {
	if id != "one" {
		return nil, ErrUnavailable
	}
	return func(c net.Conn) error { _, err := io.WriteString(c, id); return err }, nil
}

// TestScopedProxyHandshake checks both ends and rejects a legacy handler even though it handles unscoped SOCKS5.
func TestScopedProxyHandshake(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	for _, h := range []Handler{newMockHandler(), scopedFixture{newMockHandler()}} {
		s := NewServer(h, DefaultUserPermissions())
		c := NewClient(func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			go s.ServeConn(ctx, b, Caller{})
			return a, nil
		})
		for _, id := range []string{"one", "two", "", "x\ny", " one"} {
			stream, err := c.OpenSOCKS5ForNetwork(ctx, id)
			_, supported := h.(ScopedSOCKS5Handler)
			if (err == nil) != (supported && id == "one") {
				t.Fatal("network scope", id, err)
			}
			if stream != nil {
				b, err := io.ReadAll(stream)
				stream.Close()
				if err != nil || string(b) != id {
					t.Fatal("wrong network")
				}
			}
		}
	}
}

// TestScopedProxyRejectsMissingEcho verifies no target bytes reach an old or mismatched hub.
func TestScopedProxyRejectsMissingEcho(t *testing.T) {
	for _, hdr := range []*ForwardHeader{nil, {NetworkID: "other"}, {NetworkID: "one", LocalPort: 12}} {
		done := make(chan int, 1)
		c := NewClient(func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			go func() {
				defer b.Close()
				_ = b.SetDeadline(time.Now().Add(time.Second))
				_, _ = readLine(bufio.NewReader(b))
				_ = writeResponse(b, Response{OK: true, Forward: hdr})
				buf, _ := io.ReadAll(b)
				done <- len(buf)
			}()
			return a, nil
		})
		conn, err := c.OpenSOCKS5ForNetwork(t.Context(), "one")
		if err == nil || conn != nil {
			t.Fatal("missing scope confirmation")
		}
		if <-done != 0 {
			t.Fatal("leaked destination bytes")
		}
	}
}
