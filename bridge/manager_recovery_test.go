package bridge_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

// sessionTap records the first control connection of each kind for independent EOF injection.
type sessionTap struct {
	net.Conn
	service, lease *atomic.Pointer[sessionTap]
}

// Write observes the initial NDJSON operation before forwarding it to the test hub.
func (c *sessionTap) Write(p []byte) (int, error) {
	var req bridge.Request
	if json.Unmarshal(p, &req) == nil {
		switch req.Op {
		case bridge.OpServiceRegister:
			c.service.CompareAndSwap(nil, c)
		case bridge.OpLeaseAcquire:
			c.lease.CompareAndSwap(nil, c)
		}
	}
	return c.Conn.Write(p)
}

// TestManagerIndependentSessionDrops checks EOF recovery without any topology event.
func TestManagerIndependentSessionDrops(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &resourceHub{managerTestHub: newManagerTestHub(bridge.DataplaneTUN)}
		h.registrations.Store(1)
		h.leasesStarted.Store(1)
		srv := bridge.NewServer(h, bridge.DefaultUserPermissions())
		var service, lease atomic.Pointer[sessionTap]
		cli := bridge.NewClient(func(context.Context) (net.Conn, error) {
			a, b := net.Pipe()
			go srv.ServeConn(t.Context(), b, bridge.Caller{})
			return &sessionTap{Conn: a, service: &service, lease: &lease}, nil
		})
		svc := bridge.ServiceRegistration{AppID: "example", Service: "sync", Port: 1234}
		m := bridge.NewManager(bridge.ManagerConfig{Client: cli, Service: &svc})
		defer m.Close()
		release := m.AcquireActivity("sync")
		defer release()
		synctest.Wait()
		if service.Load() == nil || lease.Load() == nil {
			t.Fatal("missing initial sessions")
		}
		service.Load().Close()
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		if !m.Snapshot().ServiceRegistered || h.registrations.Load() != 3 || h.leasesStarted.Load() != 2 {
			t.Fatal("service loss disturbed lease")
		}
		lease.Load().Close()
		synctest.Wait()
		time.Sleep(time.Second)
		synctest.Wait()
		if !m.Snapshot().LeaseHeldOnHub || h.registrations.Load() != 3 || h.leasesStarted.Load() != 3 || h.watchStarts.Load() != 1 {
			t.Fatal("lease loss disturbed service or watch")
		}
	})
}

// pushEvent delivers a frame to the single active test subscription.
func pushEvent(t *testing.T, h *managerTestHub, ev bridge.WatchEvent) {
	t.Helper()
	h.mu.Lock()
	var ch chan bridge.WatchEvent
	for _, c := range h.watchChs {
		ch = c
	}
	h.mu.Unlock()
	select {
	case ch <- ev:
	case <-time.After(2 * time.Second):
		t.Fatal("watch unavailable")
	}
}

// TestManagerWatchReplacement verifies empty sets, telemetry and duplicate suppression over NDJSON.
func TestManagerWatchReplacement(t *testing.T) {
	h := newManagerTestHub(bridge.DataplaneTUN)
	cli, _ := newPipeBridgeClient(t, h, nil)
	var updates, arb atomic.Int32
	m := bridge.NewManager(bridge.ManagerConfig{Client: cli, InitialForeground: true, OnUpdate: func(s bridge.ManagerSnapshot) {
		if s.Connected {
			updates.Add(1)
		}
	}, Arbitrate: func(*bridge.Status) bool { arb.Add(1); return false }})
	defer m.Close()
	waitUntil(t, 2*time.Second, "first snapshot", func() bool { return updates.Load() == 1 && len(m.Peers()) == 1 })
	st, _ := h.Status(context.Background(), bridge.Caller{})
	st.ConnectedApps = []bridge.ConnectedApp{{AppID: "other", ActiveLease: true}}
	for range 1000 {
		pushEvent(t, h, bridge.WatchEvent{Kind: "status", Status: &st})
	}
	waitUntil(t, 2*time.Second, "telemetry", func() bool { return len(m.Status().ConnectedApps) == 1 })
	if len(m.Peers()) != 1 {
		t.Fatal("status cleared peers")
	}
	peers, _ := h.Peers(context.Background(), bridge.Caller{})
	peers[0].RTTMs++
	diag := st
	diag.Networks = append([]bridge.NetworkStatus(nil), st.Networks...)
	diag.Networks[0].PeerCount++
	pushEvent(t, h, bridge.WatchEvent{Kind: "snapshot", Status: &diag, Peers: peers})
	waitUntil(t, 2*time.Second, "updated diagnostics", func() bool { return m.Peers()[0].RTTMs == peers[0].RTTMs })
	pushEvent(t, h, bridge.WatchEvent{Kind: "update", Status: &st})
	waitUntil(t, 2*time.Second, "withdrawal", func() bool { return len(m.Peers()) == 0 && updates.Load() >= 2 })
	pushEvent(t, h, bridge.WatchEvent{Kind: "snapshot", Status: &st, Peers: []bridge.PeerRecord{}})
	pushEvent(t, h, bridge.WatchEvent{Kind: "update", Peers: []bridge.PeerRecord{{DisplayName: "B"}}})
	waitUntil(t, 2*time.Second, "second peer", func() bool { p := m.Peers(); return len(p) == 1 && p[0].DisplayName == "B" && updates.Load() >= 3 })
	if updates.Load() != 3 || arb.Load() != 1 {
		t.Fatalf("updates=%d arbitration=%d", updates.Load(), arb.Load())
	}
}

// TestManagerNoInboundWithoutTCP verifies idle behavior over five minutes of virtual time.
func TestManagerNoInboundWithoutTCP(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &resourceHub{managerTestHub: newManagerTestHub(bridge.DataplaneAndroidUserspace)}
		h.capabilities = []string{"listen.accept"}
		h.registrations.Store(1)
		cli, _ := newPipeBridgeClient(t, h, nil)
		svc := bridge.ServiceRegistration{AppID: "example", Service: "sync", Port: 1234}
		m := bridge.NewManager(bridge.ManagerConfig{Client: cli, Service: &svc, InitialForeground: true, OnInbound: func(c net.Conn) { c.Close() }})
		defer m.Close()
		synctest.Wait()
		time.Sleep(5 * time.Minute)
		synctest.Wait()
		if !m.Snapshot().ServiceRegistered || h.accepts.Load() != 0 {
			t.Fatal("inbound attempted without TCP capability")
		}
	})
}

// TestManagerWatchBackoff verifies short successful handshakes do not reset reconnect delays.
func TestManagerWatchBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newManagerTestHub(bridge.DataplaneTUN)
		cli, _ := newPipeBridgeClient(t, h, nil)
		m := bridge.NewManager(bridge.ManagerConfig{Client: cli, InitialForeground: true, ReconnectInitial: time.Second, ReconnectMax: 4 * time.Second})
		defer m.Close()
		synctest.Wait()
		for i, d := range []time.Duration{time.Second, 2 * time.Second, 4 * time.Second, 4 * time.Second} {
			h.dropAllWatches()
			synctest.Wait()
			time.Sleep(d - time.Millisecond)
			synctest.Wait()
			if int(h.watchStarts.Load()) != i+1 {
				t.Fatal("short session reset backoff")
			}
			time.Sleep(time.Millisecond)
			synctest.Wait()
			if !m.Snapshot().Connected {
				t.Fatal("did not reconnect")
			}
		}
	})
}

// resourceHub injects independent control and stream failures.
type resourceHub struct {
	*managerTestHub
	registrations, leasesStarted, accepts atomic.Int32
	changes                               chan bridge.Status
	transient                             atomic.Bool
}

// RegisterService fails the first registration.
func (h *resourceHub) RegisterService(ctx context.Context, c bridge.Caller, id string, r bridge.ServiceRegistration) error {
	if h.registrations.Add(1) == 1 {
		return bridge.ErrUnavailable
	}
	return h.managerTestHub.RegisterService(ctx, c, id, r)
}

// AcquireLease fails the first lease request.
func (h *resourceHub) AcquireLease(ctx context.Context, c bridge.Caller, id string, r bridge.LeaseRequest) error {
	if h.leasesStarted.Add(1) == 1 {
		return bridge.ErrUnavailable
	}
	return h.managerTestHub.AcquireLease(ctx, c, id, r)
}

// HandleListenAccept rejects the first waiter permanently and checks its protocol.
func (h *resourceHub) HandleListenAccept(ctx context.Context, c bridge.Caller, id string, r bridge.ListenRequest, conn net.Conn) error {
	if r.Proto != "tcp" {
		h.accepts.Add(100)
		return errors.ErrUnsupported
	}
	if h.transient.Load() {
		h.accepts.Add(1)
		return bridge.ErrUnavailable
	}
	if h.accepts.Add(1) == 1 {
		return errors.ErrUnsupported
	}
	return h.managerTestHub.HandleListenAccept(ctx, c, id, r, conn)
}

// TestManagerInboundBackoff checks independent retry limits and capability revocation.
func TestManagerInboundBackoff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &resourceHub{managerTestHub: newManagerTestHub(bridge.DataplaneAndroidUserspace)}
		h.registrations.Store(1)
		h.transient.Store(true)
		cli, _ := newPipeBridgeClient(t, h, nil)
		svc := bridge.ServiceRegistration{AppID: "example", Service: "sync", Port: 1234}
		m := bridge.NewManager(bridge.ManagerConfig{Client: cli, Service: &svc, InitialForeground: true, OnInbound: func(c net.Conn) { c.Close() }})
		defer m.Close()
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		if h.accepts.Load() != 2 || m.Snapshot().InboundError == nil {
			t.Fatal("unexpected inbound retry rate")
		}
		h.transient.Store(false)
		time.Sleep(time.Second)
		synctest.Wait()
		if h.inboundWaiters.Load() != 1 || h.accepts.Load() != 3 {
			t.Fatal("waiter not restored")
		}
		st, _ := h.Status(context.Background(), bridge.Caller{})
		st.Capabilities = nil
		pushEvent(t, h.managerTestHub, bridge.WatchEvent{Kind: "status", Status: &st})
		synctest.Wait()
		if h.inboundWaiters.Load() != 0 || m.Snapshot().InboundListening {
			t.Fatal("revoked waiter leaked")
		}
	})
}

// TestManagerIdleGraceRenewal ensures an earlier idle deadline cannot revoke a fresh grace period.
func TestManagerIdleGraceRenewal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newManagerTestHub(bridge.DataplaneTUN)
		cli, _ := newPipeBridgeClient(t, h, nil)
		m := bridge.NewManager(bridge.ManagerConfig{Client: cli, InitialForeground: true})
		defer m.Close()
		synctest.Wait()
		m.SetForeground(false)
		time.Sleep(bridge.DefaultIdleGrace - time.Millisecond)
		m.SetForeground(true)
		m.SetForeground(false)
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if !m.Snapshot().Connected || h.watchStarts.Load() != 1 {
			t.Fatal("stale idle transition")
		}
		time.Sleep(bridge.DefaultIdleGrace)
		synctest.Wait()
		if !m.IsSuspended() || h.watchActive.Load() != 0 {
			t.Fatal("grace never expired")
		}
	})
}

// WatchCapabilities pushes routing changes without requesting peers.
func (h *resourceHub) WatchCapabilities(ctx context.Context, c bridge.Caller, send func(bridge.Status) error) error {
	st, _ := h.Status(ctx, c)
	for {
		if err := send(st); err != nil {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case st = <-h.changes:
		}
	}
}

// TestManagerRegisteredPort checks that replacing the desired service retires the old receipt.
func TestManagerRegisteredPort(t *testing.T) {
	h := newManagerTestHub(bridge.DataplaneUserspaceSOCKS5)
	cli, _ := newPipeBridgeClient(t, h, nil)
	svc := bridge.ServiceRegistration{AppID: "example", Service: "sync", Port: 1234, Protos: []string{"tcp"}}
	m := bridge.NewManager(bridge.ManagerConfig{Client: cli, Service: &svc, InitialForeground: true})
	defer m.Close()
	m.Start(t.Context())
	waitUntil(t, 2*time.Second, "first registration", func() bool { return m.Snapshot().RegisteredServicePort == 1234 })
	svc.Port = 4321
	m.SetService(&svc)
	if m.Snapshot().RegisteredServicePort == 1234 {
		t.Fatal("obsolete port remained registered")
	}
	waitUntil(t, 2*time.Second, "replacement", func() bool { return m.Snapshot().RegisteredServicePort == 4321 })
	m.SetService(nil)
	if m.Snapshot().RegisteredServicePort != 0 {
		t.Fatal("withdrawn registration retained a port")
	}
}

// TestManagerQuietWatchRecovery exercises retries, normalization, reentry and reconnection.
func TestManagerQuietWatchRecovery(t *testing.T) {
	h := &resourceHub{managerTestHub: newManagerTestHub(bridge.DataplaneUserspaceSOCKS5)}
	h.capabilities = []string{"listen.accept", "inbound_forward"}
	cli, _ := newPipeBridgeClient(t, h, nil)
	svc := bridge.ServiceRegistration{AppID: "example", Service: "sync", Port: 1234, Protos: []string{"tcp", "udp"}}
	var m *bridge.Manager
	m = bridge.NewManager(bridge.ManagerConfig{Client: cli, Service: &svc, ReconnectInitial: 10 * time.Millisecond, ListenFilter: func(bridge.Status) bool { m.Snapshot(); return true }, OnInbound: func(c net.Conn) { c.Close() }})
	defer m.Close()
	release := m.AcquireActivity("sync")
	defer release()
	waitUntil(t, 2*time.Second, "independent retries", func() bool { s := m.Snapshot(); return s.ServiceRegistered && s.LeaseHeldOnHub })
	if h.accepts.Load() != 0 {
		t.Fatal("outbound-only dataplane accepted inbound")
	}
	st, _ := h.Status(context.Background(), bridge.Caller{})
	st.Capabilities = []string{bridge.CapabilityListenTCP}
	pushEvent(t, h.managerTestHub, bridge.WatchEvent{Kind: "status", Status: &st})
	waitUntil(t, 2*time.Second, "permanent failure", func() bool { return m.Snapshot().InboundError != nil })
	svc.Protos = []string{"UDP", " tcp ", "tcp"}
	m.SetService(&svc)
	time.Sleep(80 * time.Millisecond)
	if h.registrations.Load() != 2 || h.accepts.Load() != 1 || m.Snapshot().InboundListening {
		t.Fatal("repeated resource creation")
	}
	h.mu.Lock()
	h.capabilities = st.Capabilities
	h.mu.Unlock()
	h.dropAllWatches()
	waitUntil(t, 2*time.Second, "reconnected", func() bool {
		return h.watchStarts.Load() == 2 && h.inboundWaiters.Load() == 1 && m.Snapshot().LeaseHeldOnHub
	})
	if h.registrations.Load() != 3 || h.accepts.Load() != 2 {
		t.Fatal("duplicate resources")
	}
	if m.Snapshot().InboundConfirmed {
		t.Fatal("pending waiter confirmed without a stream")
	}
	h.inboundCh <- struct {
		hdr  bridge.ForwardHeader
		data string
	}{hdr: bridge.ForwardHeader{Service: svc.Service, Proto: "tcp", LocalPort: svc.Port}}
	waitUntil(t, 2*time.Second, "stream confirmation", func() bool { return m.Snapshot().InboundConfirmed && h.inboundWaiters.Load() == 1 })
}

// TestManagerPassiveCapabilities exercises passive mode transitions with no topology watch.
func TestManagerPassiveCapabilities(t *testing.T) {
	h := &resourceHub{managerTestHub: newManagerTestHub(bridge.DataplaneAndroidVPN), changes: make(chan bridge.Status, 4)}
	h.registrations.Store(1)
	h.accepts.Store(1)
	cli, _ := newPipeBridgeClient(t, h, nil)
	svc := bridge.ServiceRegistration{AppID: "example", Service: "sync", Port: 1234}
	m := bridge.NewManager(bridge.ManagerConfig{Client: cli, Service: &svc, BackgroundPolicy: bridge.BackgroundPassiveInbound, OnInbound: func(c net.Conn) { c.Close() }})
	defer m.Close()
	waitUntil(t, 2*time.Second, "registration", func() bool { return m.Snapshot().ServiceRegistered })
	st, _ := h.Status(context.Background(), bridge.Caller{})
	st.CallerRouted = false
	h.changes <- st
	waitUntil(t, 2*time.Second, "excluded", func() bool { return h.inboundWaiters.Load() == 1 })
	st.Dataplane = bridge.DataplaneAndroidUserspace
	h.changes <- st
	waitUntil(t, 2*time.Second, "userspace", func() bool { return m.Status().Dataplane == st.Dataplane })
	st.Dataplane = bridge.DataplaneAndroidVPN
	st.CallerRouted = true
	h.changes <- st
	waitUntil(t, 2*time.Second, "routed", func() bool { return h.inboundWaiters.Load() == 0 && !m.Snapshot().InboundListening })
	if h.accepts.Load() != 2 || h.watchStarts.Load() != 0 {
		t.Fatal("duplicate waiter or topology subscription")
	}
}

// TestManagerReentrantShutdown verifies wake ordering and callback-safe shutdown.
func TestManagerReentrantShutdown(t *testing.T) {
	h := newManagerTestHub(bridge.DataplaneTUN)
	cli, _ := newPipeBridgeClient(t, h, nil)
	entered, release := make(chan struct{}), make(chan struct{})
	var wakes atomic.Int32
	var m *bridge.Manager
	m = bridge.NewManager(bridge.ManagerConfig{Client: cli, IdleGrace: -1, OnIdleSuspend: func() { close(entered); <-release }, OnWake: func() { wakes.Add(1) }, OnUpdate: func(s bridge.ManagerSnapshot) {
		if s.Connected && wakes.Load() == 2 {
			m.RequestClose()
		}
	}})
	m.SetForeground(true)
	waitUntil(t, 2*time.Second, "connected", func() bool { return m.Snapshot().Connected && wakes.Load() == 1 })
	m.SetForeground(false)
	select {
	case <-entered:
	case <-time.After(2 * time.Second):
		t.Fatal("idle callback missing")
	}
	m.SetForeground(true)
	time.Sleep(30 * time.Millisecond)
	if wakes.Load() != 1 || h.watchStarts.Load() != 1 {
		t.Error("wake overtook teardown")
	}
	close(release)
	done := make(chan struct{})
	go func() { m.WaitClosed(); close(done) }()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown deadlocked")
	}
}
