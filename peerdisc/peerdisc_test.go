package peerdisc_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/landisc"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

func TestFormatAndParseMeshHostname(t *testing.T) {
	idA, _ := nodeid.Parse("6dfc 47e6 b1f9 7ee5")
	idB, _ := nodeid.Parse("cd2c b80f eef9 013e")
	idC, _ := nodeid.Parse("6f30 a761 d575 5ec2")

	// Canonical dynamic-port formatting (<= 30 bytes <= 32-byte EasyTier limit).
	gotAF := peerdisc.FormatMeshHostname("af", idA.Format(), 0xb8d8)
	if gotAF != "af-6dfc47e6b1f97ee5-b8d8" || len(gotAF) > peerdisc.MaxEasyTierHostnameBytes {
		t.Fatalf("unexpected af hostname: %q (len=%d)", gotAF, len(gotAF))
	}
	gotKyokai := peerdisc.FormatMeshHostname("kyokai", idB.Hex(), 47310)
	if gotKyokai != "kyokai-cd2cb80feef9013e-b8ce" {
		t.Fatalf("unexpected kyokai hostname: %q", gotKyokai)
	}
	gotMedia := peerdisc.FormatMeshHostname("media", idC.Hex(), 42891)
	if gotMedia != "media-6f30a761d5755ec2-a78b" {
		t.Fatalf("unexpected media hostname: %q", gotMedia)
	}
	// Long service prefix is truncated to <= 8 bytes so total stays <= 30 bytes <= 32.
	gotLong := peerdisc.FormatMeshHostname("very-long-service-name", idA.Hex(), 54321)
	if len(gotLong) > peerdisc.MaxEasyTierHostnameBytes {
		t.Fatalf("formatted hostname exceeded 32-byte limit: %q (len=%d)", gotLong, len(gotLong))
	}
	parsedLong, ok := peerdisc.ParseMeshHostname(gotLong)
	if !ok || parsedLong.NodeID != idA || parsedLong.Port != 54321 {
		t.Fatalf("round-trip failed for %q: %+v ok=%v", gotLong, parsedLong, ok)
	}

	// Zero port omits -<4hexport>.
	gotNoPort := peerdisc.FormatMeshHostname("media", idC.Hex(), 0)
	if gotNoPort != "media-6f30a761d5755ec2" {
		t.Fatalf("unexpected zero-port hostname: %q", gotNoPort)
	}

	cases := []struct {
		raw      string
		wantOK   bool
		wantSvc  string
		wantKind string
		wantID   nodeid.NodeID
		wantPort uint16
		wantLeg  string
		wantDisp string
	}{
		{
			raw:      "af-6dfc47e6b1f97ee5-b8d8",
			wantOK:   true,
			wantSvc:  "af",
			wantID:   idA,
			wantPort: 0xb8d8,
		},
		{
			raw:      "kyokai-cd2cb80feef9013e-b8ce.et.net",
			wantOK:   true,
			wantSvc:  "kyokai",
			wantID:   idB,
			wantPort: 47310,
		},
		{
			raw:      "AF-p-6dfc47e6b1f97ee5 Pixel 9",
			wantOK:   true,
			wantSvc:  "af",
			wantKind: "p",
			wantID:   idA,
			wantPort: 0,
			wantDisp: "Pixel 9",
		},
		{
			raw:      "AF-c-6dfc47e6b1f97ee5 Workstation",
			wantOK:   true,
			wantSvc:  "af",
			wantKind: "c",
			wantID:   idA,
			wantPort: 0,
			wantDisp: "Workstation",
		},
		{
			raw:      "media-6f30a761d5755ec2",
			wantOK:   true,
			wantSvc:  "media",
			wantID:   idC,
			wantPort: 0,
			wantDisp: "media",
		},
		{
			raw:      "StudioPC-6f30a761d5755ec2",
			wantOK:   true,
			wantSvc:  "studiopc",
			wantID:   idC,
			wantPort: 0,
			wantDisp: "StudioPC",
		},
		{
			raw:      "kyokai-482916735 Studio",
			wantOK:   true,
			wantSvc:  "kyokai",
			wantLeg:  "482916735",
			wantPort: 0,
			wantDisp: "Studio",
		},
		{
			raw:      "mg:6dfc47e6b1f97ee5 Desk",
			wantOK:   true,
			wantID:   idA,
			wantDisp: "Desk",
		},
		{
			raw:    "plain-router-hostname",
			wantOK: false,
		},
		{
			raw:    "af-0000000000000000-b8d8",
			wantOK: false,
		},
	}

	for _, tc := range cases {
		hi, ok := peerdisc.ParseMeshHostname(tc.raw)
		if ok != tc.wantOK {
			t.Errorf("ParseMeshHostname(%q) ok=%v, want %v (hi=%+v)", tc.raw, ok, tc.wantOK, hi)
			continue
		}
		if !ok {
			continue
		}
		if hi.Service != tc.wantSvc || hi.Kind != tc.wantKind || hi.NodeID != tc.wantID ||
			hi.Port != tc.wantPort || hi.LegacyID != tc.wantLeg || hi.DisplayName != tc.wantDisp {
			t.Errorf("ParseMeshHostname(%q) = %+v, want svc=%q kind=%q id=%s port=%d leg=%q disp=%q",
				tc.raw, hi, tc.wantSvc, tc.wantKind, tc.wantID, tc.wantPort, tc.wantLeg, tc.wantDisp)
		}
	}
}

func TestBuildSnapshotChannel1AndChannel2DedupAndByNetwork(t *testing.T) {
	selfID, _ := nodeid.Parse("aaaa aaaa aaaa aaaa")
	peer1ID, _ := nodeid.Parse("1111 2222 3333 4444")
	peer2ID, _ := nodeid.Parse("5555 6666 7777 8888")
	filteredID, _ := nodeid.Parse("9999 8888 7777 6666")

	eng := peerdisc.New(peerdisc.Config{
		Service:        "media-peer",
		ServiceAliases: []string{"media"},
		SelfNodeID:     func() nodeid.NodeID { return selfID },
		FilterService: func(reg bridge.ServiceRegistration) bool {
			return reg.Meta["kind"] != "hidden"
		},
	})

	input := peerdisc.Input{
		HubStatus: &bridge.Status{
			Dataplane: bridge.DataplaneTUN,
			Networks: []bridge.NetworkStatus{
				{ID: "ts-1", Kind: "tailscale", Name: "tailnet", PublicNetID: "pub-ts", Connected: true, SelfIPv4: "100.64.0.1"},
				{ID: "et-1", Kind: "easytier", Name: "home", PublicNetID: "pub-et", Connected: true, SelfIPv4: "10.126.126.1"},
			},
		},
		BridgePeers: []bridge.PeerRecord{
			// Self entry -> must be excluded.
			{
				NodeID:           selfID,
				SameHostVerified: true,
				IPv4s:            []string{"100.64.0.1"},
				NetworkIDs:       []string{"ts-1"},
				Services:         []bridge.ServiceRegistration{{AppID: "a", Service: "media-peer", Port: 50001}},
			},
			// Peer 1 verified via samehost on ts-1 (also appears on Channel 2 standalone -> must dedup into 1 peer!).
			{
				NodeID:           peer1ID,
				DisplayName:      "NAS Box",
				Platform:         "linux",
				SameHostVerified: true,
				IPv4s:            []string{"100.64.0.9", "100.100.100.2"}, // sentinel must be stripped!
				NetworkIDs:       []string{"ts-1"},
				RTTMs:            14,
				Services: []bridge.ServiceRegistration{{
					AppID:   "com.example.media",
					Service: "media-peer",
					Port:    51001,
					Meta:    map[string]string{"kind": "library"},
				}},
			},
			// Peer filtered out by FilterService during discovery Snapshot.
			{
				NodeID:           filteredID,
				DisplayName:      "Hidden Relay",
				SameHostVerified: true,
				IPv4s:            []string{"100.64.0.77"},
				NetworkIDs:       []string{"ts-1"},
				Services: []bridge.ServiceRegistration{{
					AppID:   "com.example.media",
					Service: "media-peer",
					Port:    51099,
					Meta:    map[string]string{"kind": "hidden"},
				}},
			},
			// Peer 2 on Channel 1 EasyTier WITHOUT samehost, encoding NodeID + dynamic port in Hostname!
			{
				Hostname:   peerdisc.FormatMeshHostname("media", peer2ID.Hex(), 52345),
				Platform:   "android",
				IPv4s:      []string{"10.126.126.22"},
				NetworkIDs: []string{"et-1"},
				RTTMs:      19,
			},
		},
		StandalonePeers: []peerdisc.StandalonePeer{
			// Peer 1 also reachable on built-in Channel 2 network "st-1" with dynamic port encoded in Hostname!
			{
				NetworkID:   "st-1",
				NetworkName: "built-in-mesh",
				Hostname:    peerdisc.FormatMeshHostname("media", peer1ID.Hex(), 51001),
				IPv4:        "10.144.0.9",
				Direct:      true,
				RTTMs:       6,
			},
			// Unrelated sibling service on same standalone network -> must NOT leak into media-peer snapshot!
			{
				NetworkID: "st-1",
				Hostname:  peerdisc.FormatMeshHostname("other", "1234567890abcdef", 60123),
				IPv4:      "10.144.0.50",
			},
		},
	}

	snap := eng.BuildSnapshot(input)
	if len(snap.Peers) != 2 {
		t.Fatalf("expected 2 deduplicated peers (peer1 + peer2), got %d: %+v", len(snap.Peers), snap.Peers)
	}
	// Peer 1 must merge both ChannelBridge ("ts-1") and ChannelStandalone ("st-1") with sentinel IP stripped.
	var gotP1, gotP2 *peerdisc.DiscoveredPeer
	for i := range snap.Peers {
		switch snap.Peers[i].NodeID {
		case peer1ID:
			gotP1 = &snap.Peers[i]
		case peer2ID:
			gotP2 = &snap.Peers[i]
		}
	}
	if gotP1 == nil || gotP2 == nil {
		t.Fatalf("missing expected peers: p1=%v p2=%v", gotP1, gotP2)
	}
	if len(gotP1.Channels) != 2 || len(gotP1.Endpoints) != 2 {
		t.Fatalf("peer1 should merge both channels and strip sentinel: %+v", gotP1)
	}
	if gotP2.Endpoints[0].Port != 52345 || gotP2.Endpoints[0].Addr != "10.126.126.22:52345" {
		t.Fatalf("peer2 dynamic port from FormatMeshHostname not decoded: %+v", gotP2.Endpoints)
	}
	// Verify ByNetwork groups peers under each network ID ("ts-1", "et-1", "st-1").
	if len(snap.ByNetwork["ts-1"]) != 1 || snap.ByNetwork["ts-1"][0].NodeID != peer1ID {
		t.Fatalf("unexpected ByNetwork[ts-1]: %+v", snap.ByNetwork["ts-1"])
	}
	if len(snap.ByNetwork["et-1"]) != 1 || snap.ByNetwork["et-1"][0].NodeID != peer2ID {
		t.Fatalf("unexpected ByNetwork[et-1]: %+v", snap.ByNetwork["et-1"])
	}
	if len(snap.ByNetwork["st-1"]) != 1 || snap.ByNetwork["st-1"][0].NodeID != peer1ID {
		t.Fatalf("unexpected ByNetwork[st-1]: %+v", snap.ByNetwork["st-1"])
	}

	// Explicitly targeted ResolveNodeID MUST NOT discard filteredID despite FilterService!
	resolved, err := eng.ResolveNodeID(context.Background(), filteredID, nil, input)
	if err != nil || len(resolved) == 0 || resolved[0].Addr != "100.64.0.77:51099" {
		t.Fatalf("FilterService must never discard explicit ResolveNodeID target: res=%+v err=%v", resolved, err)
	}
}

func TestRefreshProbingCacheTTLConcurrencyAndSuspendedGate(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	var nowMu sync.Mutex
	getNow := func() time.Time {
		nowMu.Lock()
		defer nowMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		nowMu.Lock()
		now = now.Add(d)
		nowMu.Unlock()
	}

	goodID, _ := nodeid.Parse("abcd ef01 2345 6789")
	var (
		probeCalls atomic.Int32
		inFlight   atomic.Int32
		maxSeen    atomic.Int32
	)

	eng := peerdisc.New(peerdisc.Config{
		Service:          "media-peer",
		DefaultPorts:     []uint16{42891},
		MaxConcurrency:   3,
		PositiveCacheTTL: 60 * time.Second,
		NegativeCacheTTL: 45 * time.Second,
		ProbeTimeout:     200 * time.Millisecond,
		Now:              getNow,
		ProbeEndpoint: func(ctx context.Context, _ func(context.Context, string, string) (net.Conn, error), addr string) (peerdisc.ProbedIdentity, error) {
			cur := inFlight.Add(1)
			defer inFlight.Add(-1)
			for {
				prev := maxSeen.Load()
				if cur <= prev || maxSeen.CompareAndSwap(prev, cur) {
					break
				}
			}
			probeCalls.Add(1)
			select {
			case <-time.After(15 * time.Millisecond):
			case <-ctx.Done():
				return peerdisc.ProbedIdentity{}, ctx.Err()
			}
			if addr == "100.64.0.10:42891" {
				return peerdisc.ProbedIdentity{
					NodeID:      goodID,
					DisplayName: "Living Room",
					Platform:    "android",
					Service:     "media-peer",
					Port:        42891,
				}, nil
			}
			return peerdisc.ProbedIdentity{}, errors.New("connection refused")
		},
	})

	input := peerdisc.Input{
		HubStatus: &bridge.Status{
			Dataplane: bridge.DataplaneTUN,
			Networks:  []bridge.NetworkStatus{{ID: "ts-1", Kind: "tailscale", Name: "tailnet", Connected: true}},
		},
		BridgePeers: []bridge.PeerRecord{
			{DisplayName: "p1", IPv4s: []string{"100.64.0.10"}, NetworkIDs: []string{"ts-1"}},
			{DisplayName: "p2", IPv4s: []string{"100.64.0.11"}, NetworkIDs: []string{"ts-1"}},
			{DisplayName: "p3", IPv4s: []string{"100.64.0.12"}, NetworkIDs: []string{"ts-1"}},
			{DisplayName: "p4", IPv4s: []string{"100.64.0.13"}, NetworkIDs: []string{"ts-1"}},
			{DisplayName: "p5", IPv4s: []string{"100.64.0.14"}, NetworkIDs: []string{"ts-1"}},
		},
	}

	// 1. Suspended mode skips ALL active probes (zero network traffic!).
	eng.SetSuspended(true)
	snapSusp := eng.Refresh(context.Background(), input)
	if probeCalls.Load() != 0 || len(snapSusp.Peers) != 0 {
		t.Fatalf("Suspended Refresh must make 0 probes, got calls=%d peers=%d", probeCalls.Load(), len(snapSusp.Peers))
	}

	// 2. Active Refresh probes all 5 unverified peers with maxConcurrency <= 3.
	eng.SetSuspended(false)
	snap1 := eng.Refresh(context.Background(), input)
	if probeCalls.Load() != 5 {
		t.Fatalf("expected 5 initial probes, got %d", probeCalls.Load())
	}
	if maxSeen.Load() > 3 {
		t.Fatalf("max concurrency exceeded limit 3: saw %d", maxSeen.Load())
	}
	if len(snap1.Peers) != 1 || snap1.Peers[0].NodeID != goodID || !snap1.Peers[0].ProbedVerified {
		t.Fatalf("expected 1 positively probed peer, got %+v", snap1.Peers)
	}

	// 3. Immediate second Refresh hits positive (60s) & negative (45s) caches -> 0 new probes!
	_ = eng.Refresh(context.Background(), input)
	if probeCalls.Load() != 5 {
		t.Fatalf("cached Refresh should issue 0 new probes, got total %d", probeCalls.Load())
	}

	// 4. Advance 46s: negative cache (45s) expires -> 4 failed peers re-probed; positive cache (60s) still warm!
	advance(46 * time.Second)
	_ = eng.Refresh(context.Background(), input)
	if probeCalls.Load() != 9 {
		t.Fatalf("expected 4 re-probes after negative TTL expiry (total 9), got %d", probeCalls.Load())
	}

	// 5. Advance 15s (total 61s): positive cache expires too.
	advance(15 * time.Second)
	_ = eng.Refresh(context.Background(), input)
	if probeCalls.Load() != 10 {
		t.Fatalf("expected 1 positive re-probe after 60s expiry (total 10), got %d", probeCalls.Load())
	}
}

type mockResolveHandler struct {
	mu            sync.Mutex
	queries       []bridge.ResolveQuery
	servicePeers  []bridge.PeerRecord
	fallbackPeers []bridge.PeerRecord
	allPeers      []bridge.PeerRecord
	socks5Dials   atomic.Int32
}

func (m *mockResolveHandler) Status(_ context.Context, _ bridge.Caller) (bridge.Status, error) {
	return bridge.Status{Dataplane: bridge.DataplaneAndroidUserspace}, nil
}
func (m *mockResolveHandler) Peers(_ context.Context, _ bridge.Caller) ([]bridge.PeerRecord, error) {
	return m.allPeers, nil
}
func (m *mockResolveHandler) Resolve(_ context.Context, _ bridge.Caller, q bridge.ResolveQuery) ([]bridge.PeerRecord, error) {
	m.mu.Lock()
	m.queries = append(m.queries, q)
	m.mu.Unlock()
	if q.Service != "" {
		return m.servicePeers, nil
	}
	return m.fallbackPeers, nil
}
func (m *mockResolveHandler) Watch(ctx context.Context, _ bridge.Caller, _ func(bridge.WatchEvent) error) error {
	<-ctx.Done()
	return ctx.Err()
}
func (m *mockResolveHandler) RegisterService(context.Context, bridge.Caller, string, bridge.ServiceRegistration) error {
	return nil
}
func (m *mockResolveHandler) UnregisterService(context.Context, bridge.Caller, string, bridge.ServiceRegistration) error {
	return nil
}
func (m *mockResolveHandler) AcquireLease(context.Context, bridge.Caller, string, bridge.LeaseRequest) error {
	return nil
}
func (m *mockResolveHandler) ReleaseLease(context.Context, bridge.Caller, string, string) error {
	return nil
}
func (m *mockResolveHandler) HandleSOCKS5(_ context.Context, _ bridge.Caller, conn net.Conn) error {
	m.socks5Dials.Add(1)
	return conn.Close()
}
func (m *mockResolveHandler) HandleListenAccept(ctx context.Context, _ bridge.Caller, _ string, _ bridge.ListenRequest, _ net.Conn) error {
	<-ctx.Done()
	return ctx.Err()
}
func (m *mockResolveHandler) HandleForward(_ context.Context, _ bridge.Caller, _ bridge.ForwardHeader, conn net.Conn) error {
	return conn.Close()
}
func (m *mockResolveHandler) OnDisconnect(string) {}

func TestResolveNodeIDPipelineAndSOCKS5Routing(t *testing.T) {
	targetID, _ := nodeid.Parse("fedc ba98 7654 3210")

	// 1. Bridge Resolve fallback (Service+Refresh -> any-service+Refresh) with dynamic port in Hostname.
	h := &mockResolveHandler{
		fallbackPeers: []bridge.PeerRecord{{
			NodeID:           targetID,
			Hostname:         peerdisc.FormatMeshHostname("media", targetID.Hex(), 53210),
			SameHostVerified: true,
			IPv4s:            []string{"10.126.126.88"},
			NetworkIDs:       []string{"et-1"},
		}},
	}
	srv := bridge.NewServer(h, bridge.DefaultUserPermissions())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cli := bridge.NewClient(func(_ context.Context) (net.Conn, error) {
		cConn, sConn := net.Pipe()
		go srv.ServeConn(ctx, sConn, bridge.Caller{TrustedAndroid: true})
		return cConn, nil
	})

	eng := peerdisc.New(peerdisc.Config{
		Service:        "media-peer",
		ServiceAliases: []string{"media"},
	})
	eps, err := eng.ResolveNodeID(ctx, targetID, cli, peerdisc.Input{})
	if err != nil || len(eps) != 1 || eps[0].Addr != "10.126.126.88:53210" || eps[0].Source != "bridge_resolve_any_service" {
		t.Fatalf("unexpected fallback ResolveNodeID result: eps=%+v err=%v", eps, err)
	}
	if len(h.queries) != 2 || !h.queries[0].Refresh || h.queries[0].Service != "media-peer" ||
		!h.queries[1].Refresh || h.queries[1].Service != "" {
		t.Fatalf("expected Resolve{Service, Refresh:true} then Resolve{Refresh:true}, got %+v", h.queries)
	}

	// 2. Bounded on-demand ProbeEndpoint sweep routed via SOCKS5 when DataplaneAndroidUserspace is active.
	h2 := &mockResolveHandler{}
	srv2 := bridge.NewServer(h2, bridge.DefaultUserPermissions())
	cli2 := bridge.NewClient(func(_ context.Context) (net.Conn, error) {
		cConn, sConn := net.Pipe()
		go srv2.ServeConn(ctx, sConn, bridge.Caller{TrustedAndroid: true})
		return cConn, nil
	})
	eng2 := peerdisc.New(peerdisc.Config{
		Service:      "media-peer",
		DefaultPorts: []uint16{42891},
		ProbeEndpoint: func(pCtx context.Context, dial func(context.Context, string, string) (net.Conn, error), addr string) (peerdisc.ProbedIdentity, error) {
			// Invoking dial must hit the hub's SOCKS5 handler because DataplaneAndroidUserspace needs proxy!
			_, _ = dial(pCtx, "tcp", addr)
			if addr == "100.64.0.55:42891" {
				return peerdisc.ProbedIdentity{
					NodeID:      targetID,
					DisplayName: "Remote Phone",
					Port:        42891,
				}, nil
			}
			return peerdisc.ProbedIdentity{}, errors.New("not target")
		},
	})
	res, err := eng2.ResolveNodeID(ctx, targetID, cli2, peerdisc.Input{
		AllowProbeSweep: true,
		HubStatus:       &bridge.Status{Dataplane: bridge.DataplaneAndroidUserspace},
		BridgePeers: []bridge.PeerRecord{
			{DisplayName: "unverified-peer", IPv4s: []string{"100.64.0.55"}, NetworkIDs: []string{"ts-1"}},
		},
	})
	if err != nil || len(res) != 1 || res[0].Addr != "100.64.0.55:42891" || res[0].Source != "probe" {
		t.Fatalf("unexpected probe sweep ResolveNodeID result: res=%+v err=%v", res, err)
	}
	if h2.socks5Dials.Load() == 0 {
		t.Fatal("expected probe dial in DataplaneAndroidUserspace to route through bridge SOCKS5")
	}
}

func TestChannelLANResolveSnapshotFilterAndSuspend(t *testing.T) {
	probeConn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("allocate ephemeral UDP port: %v", err)
	}
	testPort := probeConn.LocalAddr().(*net.UDPAddr).Port
	_ = probeConn.Close()

	mcastAddr := fmt.Sprintf("224.0.0.251:%d", testPort)
	loopbackSnaps := func() ([]netaddr.InterfaceSnapshot, error) {
		return []netaddr.InterfaceSnapshot{{
			Name:  "lo",
			Flags: net.FlagUp | net.FlagLoopback | net.FlagMulticast,
			Addrs: []net.IPNet{{
				IP:   net.IPv4(127, 0, 0, 1).To4(),
				Mask: net.CIDRMask(8, 32),
			}},
		}}, nil
	}

	phoneID, _ := nodeid.Parse("6dfc 47e6 b1f9 7ee5")
	hiddenID, _ := nodeid.Parse("8888 7777 6666 5555")
	desktopID, _ := nodeid.Parse("1234 5678 9abc def0")

	// Phone peer advertising dynamic port via Channel 3 LAN mDNS (ZERO bridge, ZERO standalone EasyTier!).
	phoneEng := peerdisc.New(peerdisc.Config{
		Service:    "androfuse",
		AppID:      "com.example.androfuse",
		SelfNodeID: func() nodeid.NodeID { return phoneID },
		EnableLAN:  true,
		LANConfig: &landisc.Config{
			MulticastAddr:      mcastAddr,
			AllowLoopback:      true,
			InterfaceSnapshots: loopbackSnaps,
			QueryWindow:        300 * time.Millisecond,
		},
	})
	defer phoneEng.Close()

	if err := phoneEng.SetLocalAdvertisement(54321, "Pixel 9", "android", map[string]string{"kind": "phone"}); err != nil {
		t.Fatalf("phoneEng.SetLocalAdvertisement: %v", err)
	}
	if !phoneEng.LANService().IsAdvertising() {
		t.Fatal("expected phoneEng LAN responder to be active")
	}

	// Second peer whose meta["kind"] == "hidden" is filtered from passive Snapshot,
	// yet MUST remain resolvable via explicit ResolveNodeID!
	hiddenEng := peerdisc.New(peerdisc.Config{
		Service:    "androfuse",
		SelfNodeID: func() nodeid.NodeID { return hiddenID },
		EnableLAN:  true,
		LANConfig: &landisc.Config{
			MulticastAddr:      mcastAddr,
			AllowLoopback:      true,
			InterfaceSnapshots: loopbackSnaps,
			QueryWindow:        300 * time.Millisecond,
		},
	})
	defer hiddenEng.Close()
	if err := hiddenEng.SetLocalAdvertisement(54322, "Hidden Tablet", "android", map[string]string{"kind": "hidden"}); err != nil {
		t.Fatalf("hiddenEng.SetLocalAdvertisement: %v", err)
	}

	// Desktop peer with ZERO BridgeClient, ZERO StandalonePeers, ZERO responder (pure on-demand Channel 3!).
	desktopEng := peerdisc.New(peerdisc.Config{
		Service:    "androfuse",
		SelfNodeID: func() nodeid.NodeID { return desktopID },
		EnableLAN:  true,
		LANConfig: &landisc.Config{
			MulticastAddr:      mcastAddr,
			AllowLoopback:      true,
			InterfaceSnapshots: loopbackSnaps,
			QueryWindow:        350 * time.Millisecond,
		},
		FilterLANPeer: func(p landisc.Peer) bool {
			return p.Meta["kind"] != "hidden"
		},
	})
	defer desktopEng.Close()

	// 1. ResolveNodeID over pure ChannelLAN resolves <lan_ip>:<dynamic_port> in <450ms!
	t0 := time.Now()
	resolved, err := desktopEng.ResolveNodeID(context.Background(), phoneID, nil, peerdisc.Input{})
	elapsed := time.Since(t0)
	if err != nil {
		t.Fatalf("ResolveNodeID over pure ChannelLAN failed: %v", err)
	}
	if len(resolved) != 1 || resolved[0].Channel != peerdisc.ChannelLAN ||
		resolved[0].NetworkID != peerdisc.LANNetworkID || resolved[0].NetworkName != peerdisc.LANNetworkName ||
		resolved[0].Addr != "127.0.0.1:54321" || resolved[0].Port != 54321 ||
		resolved[0].DisplayName != "Pixel 9" || resolved[0].Platform != "android" ||
		resolved[0].Meta["kind"] != "phone" || resolved[0].Verified || resolved[0].Evidence != peerdisc.EvidenceHint {
		t.Fatalf("unexpected ChannelLAN ResolveNodeID result: %+v", resolved)
	}
	if elapsed >= 450*time.Millisecond {
		t.Fatalf("expected ChannelLAN ResolveNodeID in <450ms, took %v", elapsed)
	}
	desktopEng.InvalidateOverlay()
	if cached, err := desktopEng.ResolveNodeID(nil, phoneID, nil, peerdisc.Input{PassiveOnly: true}); err != nil || len(cached) != 1 || cached[0].Addr != resolved[0].Addr {
		t.Fatal("overlay update discarded independent LAN evidence", err)
	}

	// 2. Refresh merges ChannelLAN ("lan") with ChannelBridge into deduplicated Peers + ByNetwork["lan"].
	snap := desktopEng.Refresh(context.Background(), peerdisc.Input{
		HubStatus: &bridge.Status{
			Networks: []bridge.NetworkStatus{{ID: "ts-1", Kind: "tailscale", Name: "tailnet", Connected: true}},
		},
		BridgePeers: []bridge.PeerRecord{{
			NodeID:           phoneID,
			DisplayName:      "Pixel 9",
			SameHostVerified: true,
			IPv4s:            []string{"100.64.0.22"},
			NetworkIDs:       []string{"ts-1"},
			Services:         []bridge.ServiceRegistration{{Service: "androfuse", Port: 54321}},
		}},
	})
	// hiddenID must be filtered out by FilterLANPeer in passive Snapshot, leaving only phoneID.
	if len(snap.Peers) != 1 || snap.Peers[0].NodeID != phoneID {
		t.Fatalf("expected 1 filtered deduplicated peer (phoneID), got %+v", snap.Peers)
	}
	if len(snap.Peers[0].Channels) != 2 || len(snap.Peers[0].Endpoints) != 2 {
		t.Fatalf("expected phoneID to merge ChannelBridge + ChannelLAN endpoints, got %+v", snap.Peers[0])
	}
	if snap.Peers[0].Endpoints[0].Channel != peerdisc.ChannelLAN {
		t.Fatalf("expected direct ChannelLAN endpoint ranked first, got %+v", snap.Peers[0].Endpoints)
	}
	if len(snap.ByNetwork[peerdisc.LANNetworkID]) != 1 || snap.ByNetwork[peerdisc.LANNetworkID][0].NodeID != phoneID {
		t.Fatalf("expected phoneID in ByNetwork[lan], got %+v", snap.ByNetwork)
	}

	// 3. Explicit ResolveNodeID MUST NOT discard hiddenID despite FilterLANPeer!
	hiddenRes, err := desktopEng.ResolveNodeID(context.Background(), hiddenID, nil, peerdisc.Input{})
	if err != nil || len(hiddenRes) != 1 || hiddenRes[0].Addr != "127.0.0.1:54322" {
		t.Fatalf("FilterLANPeer must never discard explicit ResolveNodeID target: res=%+v err=%v", hiddenRes, err)
	}

	// 4. SetSuspended(true) on phoneEng tears down its LAN mDNS responder socket immediately.
	phoneEng.SetSuspended(true)
	if phoneEng.LANService().IsAdvertising() {
		t.Fatal("expected phoneEng.SetSuspended(true) to tear down landisc responder socket")
	}
	phoneEng.SetSuspended(false)
	if !phoneEng.LANService().IsAdvertising() {
		t.Fatal("expected phoneEng.SetSuspended(false) to resume landisc responder socket")
	}
}
