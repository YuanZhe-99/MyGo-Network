package bridge_test

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netkey"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

type managerTestHub struct {
	mu             sync.Mutex
	nodeID         nodeid.NodeID
	dataplane      bridge.Dataplane
	callerRouted   bool
	capabilities   []string
	networks       []bridge.NetworkStatus
	peers          []bridge.PeerRecord
	services       map[string]bridge.ServiceRegistration
	leases         map[string]bridge.LeaseRequest
	watchActive    atomic.Int32
	watchStarts    atomic.Int32
	inboundWaiters atomic.Int32
	resolveQueries []bridge.ResolveQuery
	refreshCalls   atomic.Int32
	available      atomic.Bool
	watchChs       map[int]chan bridge.WatchEvent
	nextWatchID    int
	inboundCh      chan struct {
		hdr  bridge.ForwardHeader
		data string
	}
}

func newManagerTestHub(dp bridge.Dataplane) *managerTestHub {
	id, _ := nodeid.Parse("e4a9 1c08 7b3d 2f10")
	peerID, _ := nodeid.Parse("1122 3344 5566 7788")
	pubID := netkey.EasyTierKey("home-net", "secret-key").PublicID()
	h := &managerTestHub{
		nodeID:       id,
		dataplane:    dp,
		callerRouted: dp == bridge.DataplaneAndroidVPN || dp == bridge.DataplaneTUN,
		networks: []bridge.NetworkStatus{{
			ID:          "et-1",
			Kind:        "easytier",
			Name:        "home-net",
			PublicNetID: pubID,
			Connected:   true,
			SelfIPv4:    "10.126.126.2",
		}},
		peers: []bridge.PeerRecord{{
			NodeID:           peerID,
			DisplayName:      "Studio PC",
			Hostname:         "media-1122334455667788-a78b",
			Platform:         "windows",
			SameHostVerified: true,
			IPv4s:            []string{"10.126.126.9"},
			NetworkIDs:       []string{"et-1"},
			PublicNetIDs:     []string{pubID},
			RTTMs:            8,
		}},
		services: map[string]bridge.ServiceRegistration{},
		leases:   map[string]bridge.LeaseRequest{},
		watchChs: map[int]chan bridge.WatchEvent{},
		inboundCh: make(chan struct {
			hdr  bridge.ForwardHeader
			data string
		}, 4),
	}
	if dp == bridge.DataplaneAndroidVPN || dp == bridge.DataplaneAndroidUserspace {
		h.capabilities = []string{bridge.CapabilityListenTCP}
	}
	h.available.Store(true)
	return h
}

func (h *managerTestHub) statusLocked() bridge.Status {
	return bridge.Status{
		Protocol:      bridge.Protocol,
		NodeID:        h.nodeID,
		HelperEnabled: true,
		NetworkMode:   "fusion",
		Dataplane:     h.dataplane,
		CallerRouted:  h.callerRouted,
		Capabilities:  append([]string(nil), h.capabilities...),
		Networks:      append([]bridge.NetworkStatus(nil), h.networks...),
	}
}

func (h *managerTestHub) Status(_ context.Context, _ bridge.Caller) (bridge.Status, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.statusLocked(), nil
}

func (h *managerTestHub) Peers(_ context.Context, _ bridge.Caller) ([]bridge.PeerRecord, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]bridge.PeerRecord(nil), h.peers...), nil
}

func (h *managerTestHub) Resolve(_ context.Context, _ bridge.Caller, q bridge.ResolveQuery) ([]bridge.PeerRecord, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.resolveQueries = append(h.resolveQueries, q)
	if q.Refresh {
		h.refreshCalls.Add(1)
	}
	var out []bridge.PeerRecord
	for _, p := range h.peers {
		if !q.NodeID.IsZero() && p.NodeID != q.NodeID {
			continue
		}
		out = append(out, p)
	}
	return out, nil
}

func (h *managerTestHub) Watch(ctx context.Context, _ bridge.Caller, send func(bridge.WatchEvent) error) error {
	h.watchStarts.Add(1)
	h.watchActive.Add(1)
	defer h.watchActive.Add(-1)

	ch := make(chan bridge.WatchEvent, 8)
	h.mu.Lock()
	id := h.nextWatchID
	h.nextWatchID++
	h.watchChs[id] = ch
	st := h.statusLocked()
	peers := append([]bridge.PeerRecord(nil), h.peers...)
	h.mu.Unlock()

	defer func() {
		h.mu.Lock()
		delete(h.watchChs, id)
		h.mu.Unlock()
	}()

	if err := send(bridge.WatchEvent{Kind: "snapshot", Status: &st, Peers: peers}); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-ch:
			if !ok {
				return io.EOF
			}
			if err := send(ev); err != nil {
				return err
			}
		}
	}
}

func (h *managerTestHub) dropAllWatches() {
	h.mu.Lock()
	for id, ch := range h.watchChs {
		close(ch)
		delete(h.watchChs, id)
	}
	h.mu.Unlock()
}

func (h *managerTestHub) RegisterService(_ context.Context, _ bridge.Caller, connID string, reg bridge.ServiceRegistration) error {
	h.mu.Lock()
	h.services[connID] = reg
	h.mu.Unlock()
	return nil
}

func (h *managerTestHub) UnregisterService(_ context.Context, _ bridge.Caller, connID string, _ bridge.ServiceRegistration) error {
	h.mu.Lock()
	delete(h.services, connID)
	h.mu.Unlock()
	return nil
}

func (h *managerTestHub) AcquireLease(_ context.Context, _ bridge.Caller, connID string, req bridge.LeaseRequest) error {
	h.mu.Lock()
	h.leases[connID] = req
	h.mu.Unlock()
	return nil
}

func (h *managerTestHub) ReleaseLease(_ context.Context, _ bridge.Caller, connID string, _ string) error {
	h.mu.Lock()
	delete(h.leases, connID)
	h.mu.Unlock()
	return nil
}

func (h *managerTestHub) HandleSOCKS5(_ context.Context, _ bridge.Caller, conn net.Conn) error {
	return conn.Close()
}

func (h *managerTestHub) HandleListenAccept(ctx context.Context, _ bridge.Caller, _ string, _ bridge.ListenRequest, conn net.Conn) error {
	h.inboundWaiters.Add(1)
	defer h.inboundWaiters.Add(-1)
	select {
	case item := <-h.inboundCh:
		if err := bridge.WriteForwardAck(conn, item.hdr); err != nil {
			return err
		}
		_, err := conn.Write([]byte(item.data))
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (h *managerTestHub) HandleForward(_ context.Context, _ bridge.Caller, _ bridge.ForwardHeader, conn net.Conn) error {
	return conn.Close()
}

func (h *managerTestHub) OnDisconnect(connID string) {
	h.mu.Lock()
	delete(h.services, connID)
	delete(h.leases, connID)
	h.mu.Unlock()
}

func (h *managerTestHub) counts() (svcs, leases int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.services), len(h.leases)
}

type countedConn struct {
	net.Conn
	open *atomic.Int32
	once sync.Once
}

func (c *countedConn) Close() error {
	c.once.Do(func() {
		if c.open != nil {
			c.open.Add(-1)
		}
	})
	return c.Conn.Close()
}

func newPipeBridgeClientWithCounter(t *testing.T, h bridge.Handler, avail *atomic.Bool, openConns *atomic.Int32) (*bridge.Client, context.CancelFunc) {
	t.Helper()
	srv := bridge.NewServer(h, bridge.DefaultUserPermissions())
	srvCtx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)

	cli := bridge.NewClient(func(_ context.Context) (net.Conn, error) {
		if avail != nil && !avail.Load() {
			return nil, bridge.ErrUnavailable
		}
		cConn, sConn := net.Pipe()
		go srv.ServeConn(srvCtx, sConn, bridge.Caller{TrustedAndroid: true, AppID: "com.example.peer"})
		if openConns != nil {
			openConns.Add(1)
			return &countedConn{Conn: cConn, open: openConns}, nil
		}
		return cConn, nil
	})
	return cli, cancel
}

func newPipeBridgeClient(t *testing.T, h bridge.Handler, avail *atomic.Bool) (*bridge.Client, context.CancelFunc) {
	return newPipeBridgeClientWithCounter(t, h, avail, nil)
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for: %s", desc)
}

type refreshResolverWrapper struct {
	*managerTestHub
	customRefreshCalls atomic.Int32
}

func (w *refreshResolverWrapper) ResolveRefresh(ctx context.Context, caller bridge.Caller, q bridge.ResolveQuery) ([]bridge.PeerRecord, error) {
	w.customRefreshCalls.Add(1)
	return w.managerTestHub.Resolve(ctx, caller, q)
}

func TestProtocolHostnamePlatformAndRefreshResolve(t *testing.T) {
	// 1. Standard Handler receives ResolveQuery.Refresh and preserves PeerRecord.Hostname/Platform.
	h := newManagerTestHub(bridge.DataplaneTUN)
	cli, _ := newPipeBridgeClient(t, h, &h.available)
	ctx := context.Background()

	peers, err := cli.Resolve(ctx, bridge.ResolveQuery{Refresh: true})
	if err != nil {
		t.Fatalf("Resolve(Refresh: true) failed: %v", err)
	}
	if len(peers) != 1 {
		t.Fatalf("expected 1 peer, got %+v", peers)
	}
	if peers[0].Hostname != "media-1122334455667788-a78b" || peers[0].Platform != "windows" {
		t.Fatalf("PeerRecord Hostname/Platform lost over wire: %+v", peers[0])
	}
	if h.refreshCalls.Load() != 1 {
		t.Fatalf("expected Handler.Resolve to receive Refresh=true, got %d calls", h.refreshCalls.Load())
	}

	// 2. Optional RefreshResolver interface takes precedence when Refresh=true.
	wrapped := &refreshResolverWrapper{managerTestHub: newManagerTestHub(bridge.DataplaneTUN)}
	wCli, _ := newPipeBridgeClient(t, wrapped, &wrapped.available)
	if _, err := wCli.Resolve(ctx, bridge.ResolveQuery{Refresh: false}); err != nil {
		t.Fatalf("Resolve(Refresh: false) failed: %v", err)
	}
	if wrapped.customRefreshCalls.Load() != 0 {
		t.Fatalf("ResolveRefresh must not run when Refresh=false")
	}
	if _, err := wCli.Resolve(ctx, bridge.ResolveQuery{Refresh: true}); err != nil {
		t.Fatalf("Resolve(Refresh: true) with RefreshResolver failed: %v", err)
	}
	if wrapped.customRefreshCalls.Load() != 1 {
		t.Fatalf("expected ResolveRefresh to run once when Refresh=true, got %d", wrapped.customRefreshCalls.Load())
	}
}

func TestManagerBackgroundSuspendAndActivityLeases(t *testing.T) {
	h := newManagerTestHub(bridge.DataplaneAndroidUserspace)
	var openClientConns atomic.Int32
	cli, _ := newPipeBridgeClientWithCounter(t, h, &h.available, &openClientConns)

	var idleSuspendCalls atomic.Int32
	var suspendSawZeroSockets atomic.Bool
	svc := bridge.ServiceRegistration{
		AppID:   "com.example.client",
		AppName: "Media Client",
		Service: "media-peer",
		Port:    42891,
		Protos:  []string{"tcp"},
	}

	mgr := bridge.NewManager(bridge.ManagerConfig{
		Client:           cli,
		Service:          &svc,
		BackgroundPolicy: bridge.BackgroundSuspend,
		IdleGrace:        60 * time.Millisecond,
		ReconnectInitial: 20 * time.Millisecond,
		ReconnectMax:     100 * time.Millisecond,
		OnInbound: func(c net.Conn) {
			_ = c.Close()
		},
		OnIdleSuspend: func() {
			if openClientConns.Load() == 0 {
				suspendSawZeroSockets.Store(true)
			}
			idleSuspendCalls.Add(1)
		},
	})
	defer mgr.Close()

	// Starts suspended with zero hub connections when InitialForeground == false.
	if !mgr.IsSuspended() || h.watchStarts.Load() != 0 {
		t.Fatalf("expected initial suspended state with zero watches, snap=%+v watches=%d", mgr.Snapshot(), h.watchStarts.Load())
	}

	// Entering foreground starts 1 OpWatch + ServiceRegistration + ListenInbound, but ZERO hub AcquireLease!
	mgr.SetForeground(true)
	waitUntil(t, 2*time.Second, "foreground connected with service and inbound", func() bool {
		snap := mgr.Snapshot()
		return snap.Connected && snap.WatchActive && snap.ServiceRegistered && snap.InboundListening
	})
	if svcs, leases := h.counts(); svcs != 1 || leases != 0 {
		t.Fatalf("foreground idle must hold 1 service and 0 hub leases, got (%d, %d)", svcs, leases)
	}

	// Acquire two nested activity leases: acquires 1 hub lease; releasing first keeps lease;
	// releasing second releases hub lease IMMEDIATELY even while still in foreground!
	rel1 := mgr.AcquireActivity("media-sync")
	rel2 := mgr.AcquireActivity("stream-play")
	waitUntil(t, 2*time.Second, "hub lease acquired while activeRefs > 0", func() bool {
		_, leases := h.counts()
		return leases == 1 && mgr.Snapshot().LeaseHeldOnHub
	})
	rel1()
	rel1() // idempotent double-release must not underflow
	time.Sleep(30 * time.Millisecond)
	if _, leases := h.counts(); leases != 1 || mgr.Snapshot().ActiveLeases != 1 {
		t.Fatalf("releasing 1 of 2 leases should keep hub lease active: leases=%d snap=%+v", leases, mgr.Snapshot())
	}
	rel2()
	waitUntil(t, 2*time.Second, "hub lease released immediately when activeRefs drops to 0", func() bool {
		_, leases := h.counts()
		return leases == 0 && !mgr.Snapshot().LeaseHeldOnHub
	})

	// Leave foreground -> after IdleGrace (60ms), tears down Watch, Service, Inbound, and calls OnIdleSuspend AFTER client sockets close.
	mgr.SetForeground(false)
	waitUntil(t, 2*time.Second, "idle suspend completed", func() bool {
		return idleSuspendCalls.Load() == 1 && mgr.IsSuspended()
	})
	if !suspendSawZeroSockets.Load() {
		t.Fatal("OnIdleSuspend fired before all client bridge sockets closed")
	}
	waitUntil(t, 2*time.Second, "hub observed zero active watches, services, leases, and inbound waiters", func() bool {
		svcs, leases := h.counts()
		return h.watchActive.Load() == 0 && svcs == 0 && leases == 0 && h.inboundWaiters.Load() == 0
	})

	// EnsureAwake immediately wakes Manager from suspended state.
	st, err := mgr.EnsureAwake(context.Background())
	if err != nil || st == nil || st.Dataplane != bridge.DataplaneAndroidUserspace {
		t.Fatalf("EnsureAwake failed: st=%+v err=%v", st, err)
	}
	// Because still backgrounded with 0 active leases, IdleGrace returns it to suspended automatically.
	waitUntil(t, 2*time.Second, "auto-return to suspended after EnsureAwake", func() bool {
		return idleSuspendCalls.Load() == 2 && mgr.IsSuspended()
	})
}

func TestManagerBackgroundPassiveInboundRoleAware(t *testing.T) {
	// Case A: Android VPN mode (TUN) -> PassiveInbound keeps ServiceRegistration open,
	// closes OpWatch, holds ZERO hub lease, and NEVER opens ListenInbound!
	hVPN := newManagerTestHub(bridge.DataplaneAndroidVPN)
	cliVPN, _ := newPipeBridgeClient(t, hVPN, &hVPN.available)
	var suspendCalled atomic.Int32
	svc := bridge.ServiceRegistration{
		AppID:   "com.example.companion",
		AppName: "Phone Companion",
		Service: "phone-companion",
		Port:    51234,
		Protos:  []string{"tcp"},
	}
	mgrVPN := bridge.NewManager(bridge.ManagerConfig{
		Client:            cliVPN,
		Service:           &svc,
		InitialForeground: true,
		BackgroundPolicy:  bridge.BackgroundPassiveInbound,
		IdleGrace:         50 * time.Millisecond,
		OnInbound:         func(c net.Conn) { _ = c.Close() },
		OnIdleSuspend:     func() { suspendCalled.Add(1) },
	})
	defer mgrVPN.Close()

	waitUntil(t, 2*time.Second, "VPN foreground connected", func() bool {
		snap := mgrVPN.Snapshot()
		return snap.Connected && snap.WatchActive && snap.ServiceRegistered
	})
	if mgrVPN.Snapshot().InboundListening || hVPN.inboundWaiters.Load() != 0 {
		t.Fatal("Android VPN mode must NOT open ListenInbound")
	}

	// Background -> after IdleGrace, closes OpWatch while keeping ServiceRegistration open, 0 lease, 0 OnIdleSuspend!
	mgrVPN.SetForeground(false)
	waitUntil(t, 2*time.Second, "PassiveInbound entered with Watch closed", func() bool {
		snap := mgrVPN.Snapshot()
		return snap.State == bridge.ManagerStatePassiveInbound && !snap.WatchActive && hVPN.watchActive.Load() == 0
	})
	svcs, leases := hVPN.counts()
	if svcs != 1 || leases != 0 || suspendCalled.Load() != 0 || hVPN.inboundWaiters.Load() != 0 {
		t.Fatalf("PassiveInbound VPN invariants violated: svcs=%d leases=%d suspend=%d inbound=%d",
			svcs, leases, suspendCalled.Load(), hVPN.inboundWaiters.Load())
	}

	// Activity lease wakes OpWatch + AcquireLease; releasing drops lease immediately and returns to PassiveInbound!
	rel := mgrVPN.AcquireActivity("pc-connected")
	waitUntil(t, 2*time.Second, "Activity woke OpWatch and hub lease", func() bool {
		_, l := hVPN.counts()
		snap := mgrVPN.Snapshot()
		return snap.WatchActive && l == 1 && snap.LeaseHeldOnHub
	})
	rel()
	waitUntil(t, 2*time.Second, "Activity release dropped lease and returned to PassiveInbound", func() bool {
		s, l := hVPN.counts()
		snap := mgrVPN.Snapshot()
		return snap.State == bridge.ManagerStatePassiveInbound && !snap.WatchActive && s == 1 && l == 0
	})

	// Case B: Android Userspace (Clash coexistence) mode -> PassiveInbound keeps BOTH
	// ServiceRegistration AND ListenInbound open while closing OpWatch and holding 0 hub lease!
	hUser := newManagerTestHub(bridge.DataplaneAndroidUserspace)
	cliUser, _ := newPipeBridgeClient(t, hUser, &hUser.available)
	mgrUser := bridge.NewManager(bridge.ManagerConfig{
		Client:            cliUser,
		Service:           &svc,
		InitialForeground: false, // starts directly in background PassiveInbound!
		BackgroundPolicy:  bridge.BackgroundPassiveInbound,
		IdleGrace:         50 * time.Millisecond,
		OnInbound:         func(c net.Conn) { _ = c.Close() },
	})
	defer mgrUser.Close()

	waitUntil(t, 2*time.Second, "Userspace PassiveInbound ready without starting Watch", func() bool {
		snap := mgrUser.Snapshot()
		return snap.State == bridge.ManagerStatePassiveInbound && snap.ServiceRegistered && snap.InboundListening
	})
	if hUser.watchStarts.Load() != 0 {
		t.Fatalf("Background start in PassiveInbound must not start OpWatch, got %d watch starts", hUser.watchStarts.Load())
	}
	if s, l := hUser.counts(); s != 1 || l != 0 {
		t.Fatalf("Userspace PassiveInbound must hold 1 service & 0 leases, got (%d, %d)", s, l)
	}
}

func TestDataplaneNeedsInboundForwardAndSplitTunnelExclusion(t *testing.T) {
	cases := []struct {
		name string
		st   bridge.Status
		want bool
	}{
		{name: "android_userspace", st: bridge.Status{Dataplane: bridge.DataplaneAndroidUserspace}, want: true},
		{name: "android_vpn_routed", st: bridge.Status{Dataplane: bridge.DataplaneAndroidVPN, CallerRouted: true}, want: false},
		{name: "android_vpn_excluded_split_tunnel", st: bridge.Status{Dataplane: bridge.DataplaneAndroidVPN, CallerRouted: false}, want: true},
		{name: "desktop_userspace_no_cap", st: bridge.Status{Dataplane: bridge.DataplaneUserspaceSOCKS5}, want: false},
		{name: "desktop_userspace_listen_accept_cap", st: bridge.Status{Dataplane: bridge.DataplaneUserspaceSOCKS5, Capabilities: []string{"listen.accept"}}, want: true},
		{name: "desktop_userspace_inbound_forward_cap", st: bridge.Status{Dataplane: bridge.DataplaneUserspaceSOCKS5, Capabilities: []string{"inbound_forward"}}, want: true},
		{name: "desktop_tun", st: bridge.Status{Dataplane: bridge.DataplaneTUN, CallerRouted: true}, want: false},
		{name: "standby", st: bridge.Status{Dataplane: bridge.DataplaneStandby}, want: false},
	}
	for _, tc := range cases {
		if got := bridge.DataplaneNeedsInboundForward(tc.st); got != tc.want {
			t.Errorf("DataplaneNeedsInboundForward(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Verify Manager defaults to DataplaneNeedsInboundForward: Android VPN with CallerRouted=false
	// (per-app split-tunnel exclusion) MUST open and retain ListenInbound in BackgroundPassiveInbound.
	hExcl := newManagerTestHub(bridge.DataplaneAndroidVPN)
	hExcl.callerRouted = false
	cliExcl, _ := newPipeBridgeClient(t, hExcl, &hExcl.available)
	svc := bridge.ServiceRegistration{
		AppID:   "com.example.companion",
		AppName: "Phone Companion",
		Service: "phone-companion",
		Port:    51234,
		Protos:  []string{"tcp"},
	}
	mgr := bridge.NewManager(bridge.ManagerConfig{
		Client:            cliExcl,
		Service:           &svc,
		InitialForeground: false,
		BackgroundPolicy:  bridge.BackgroundPassiveInbound,
		IdleGrace:         50 * time.Millisecond,
		OnInbound:         func(c net.Conn) { _ = c.Close() },
	})
	defer mgr.Close()

	waitUntil(t, 2*time.Second, "split-tunnel excluded Android VPN opens ListenInbound", func() bool {
		snap := mgr.Snapshot()
		return snap.State == bridge.ManagerStatePassiveInbound && snap.ServiceRegistered && snap.InboundListening && hExcl.inboundWaiters.Load() == 1
	})
}

func TestManagerArbitratorIntegrationWithDisconnectDebounce(t *testing.T) {
	h := newManagerTestHub(bridge.DataplaneTUN)
	cli, _ := newPipeBridgeClient(t, h, &h.available)

	arb := arbitrator.New(arbitrator.Options{Debounce: 80 * time.Millisecond})
	cfgs := []arbitrator.NetworkConfig{{
		ID:     "app-net-1",
		Name:   "home-net",
		Secret: "secret-key",
	}}
	var (
		mu       sync.Mutex
		lastEval arbitrator.Evaluation
		gotEval  bool
	)

	mgr := bridge.NewManager(bridge.ManagerConfig{
		Client:            cli,
		InitialForeground: true,
		ReconnectInitial:  5 * time.Second, // keep disconnected past debounce
		ReconnectMax:      5 * time.Second,
		ArbitrateDebounce: 80 * time.Millisecond,
		Arbitrate: arb.ManagerHook(
			func() []arbitrator.NetworkConfig { return cfgs },
			func(evals []arbitrator.Evaluation) {
				mu.Lock()
				if len(evals) > 0 {
					lastEval = evals[0]
					gotEval = true
				}
				mu.Unlock()
			},
		),
	})
	defer mgr.Close()

	// Connected hub matches PublicNetID -> DelegatedToHub.
	waitUntil(t, 2*time.Second, "arbitrator delegated to hub", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return gotEval && lastEval.Decision == arbitrator.DelegatedToHub && !lastEval.DebouncePending
	})

	// Hub drops -> immediately enters DebouncePending, then one-shot timer promotes to RunStandalone without polling!
	h.available.Store(false)
	h.dropAllWatches()

	waitUntil(t, 2*time.Second, "arbitrator promoted to RunStandalone after debounce", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return lastEval.Decision == arbitrator.RunStandalone && !lastEval.DebouncePending
	})

	// EnsureAwake returns ErrUnavailable promptly when hub is offline.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	_, err := mgr.EnsureAwake(ctx)
	if !errors.Is(err, bridge.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable from EnsureAwake while hub offline, got %v", err)
	}
}
