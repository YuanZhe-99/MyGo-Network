package landisc

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

func reserveEphemeralUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("reserve ephemeral UDP port: %v", err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	_ = conn.Close()
	return port
}

func loopbackOnlySnapshots() ([]netaddr.InterfaceSnapshot, error) {
	return []netaddr.InterfaceSnapshot{{
		Name:  "lo",
		Flags: net.FlagUp | net.FlagLoopback | net.FlagMulticast,
		Addrs: []net.IPNet{{
			IP:   net.IPv4(127, 0, 0, 1).To4(),
			Mask: net.CIDRMask(8, 32),
		}},
	}}, nil
}

func TestWireEncodeDecodeAndCompression(t *testing.T) {
	id, err := nodeid.Parse("6dfc 47e6 b1f9 7ee5")
	if err != nil {
		t.Fatalf("parse nodeid: %v", err)
	}

	// 1. PTR query round-trip (QU=true and QU=false).
	for _, qu := range []bool{true, false} {
		raw, err := EncodeQuery(0x1234, ServiceDomain, TypePTR, qu)
		if err != nil {
			t.Fatalf("EncodeQuery(qu=%v): %v", qu, err)
		}
		msg, err := DecodeMessage(raw)
		if err != nil {
			t.Fatalf("DecodeMessage(qu=%v): %v", qu, err)
		}
		if !msg.IsQuery() || msg.IsResponse() || msg.ID != 0x1234 || len(msg.Questions) != 1 {
			t.Fatalf("unexpected decoded query: %+v", msg)
		}
		q := msg.Questions[0]
		if q.Name != ServiceDomain || q.Type != TypePTR || q.Unicast != qu {
			t.Fatalf("unexpected question: %+v (want qu=%v)", q, qu)
		}
	}

	// 2. Full announcement round-trip (PTR + SRV + TXT + A).
	ad := Advertisement{
		NodeID:      id,
		Service:     "media-peer",
		AppID:       "com.example.media",
		DisplayName: "Studio Box",
		Platform:    "linux",
		Port:        51234,
		Meta: map[string]string{
			"kind": "library",
			"ver":  "2",
		},
	}
	recs, err := BuildAnnouncementRecords(ad, []net.IP{net.IPv4(192, 168, 1, 42)}, DefaultTTLSeconds)
	if err != nil {
		t.Fatalf("BuildAnnouncementRecords: %v", err)
	}
	rawResp, err := EncodeResponse(0, recs[:1], recs[1:])
	if err != nil {
		t.Fatalf("EncodeResponse: %v", err)
	}
	decoded, err := DecodeMessage(rawResp)
	if err != nil {
		t.Fatalf("DecodeMessage(response): %v", err)
	}
	if !decoded.IsResponse() || len(decoded.Answers) != 1 || len(decoded.Additionals) != 3 {
		t.Fatalf("unexpected decoded response counts: ans=%d add=%d", len(decoded.Answers), len(decoded.Additionals))
	}
	wantInst := FormatInstanceName(ad.Service, id)
	wantTarget := FormatTargetHost(ad.Service, id)
	if decoded.Answers[0].Type != TypePTR || decoded.Answers[0].Target != wantInst {
		t.Fatalf("unexpected PTR answer: %+v", decoded.Answers[0])
	}
	if decoded.Additionals[0].Type != TypeSRV || decoded.Additionals[0].Port != 51234 || decoded.Additionals[0].Target != wantTarget {
		t.Fatalf("unexpected SRV record: %+v", decoded.Additionals[0])
	}
	parsedTXT, ok := parseTXTRecords(decoded.Additionals[1].TXT)
	if !ok || parsedTXT.NodeID != id || parsedTXT.Service != "media-peer" ||
		parsedTXT.AppID != "com.example.media" || parsedTXT.DisplayName != "Studio Box" ||
		parsedTXT.Platform != "linux" || parsedTXT.Meta["kind"] != "library" || parsedTXT.Meta["ver"] != "2" {
		t.Fatalf("unexpected TXT round-trip: %+v ok=%v", parsedTXT, ok)
	}
	if decoded.Additionals[2].Type != TypeA || decoded.Additionals[2].IPv4.String() != "192.168.1.42" {
		t.Fatalf("unexpected A record: %+v", decoded.Additionals[2])
	}

	// 3. RFC 1035 compression pointer decoding inside PTR target.
	// Header: 1 answer, QR=1.
	pkt := make([]byte, dnsHeaderLen)
	binary.BigEndian.PutUint16(pkt[2:4], dnsFlagResponse)
	binary.BigEndian.PutUint16(pkt[6:8], 1)
	svcOff := len(pkt) // offset 12 -> "_mygo._tcp.local."
	svcWire, _ := encodeDNSName(ServiceDomain)
	pkt = append(pkt, svcWire...)
	pkt = binary.BigEndian.AppendUint16(pkt, TypePTR)
	pkt = binary.BigEndian.AppendUint16(pkt, ClassIN)
	pkt = binary.BigEndian.AppendUint32(pkt, 120)
	// RDATA: label "media-6dfc47e6b1f97ee5" followed by pointer to svcOff (0xc00c).
	lbl := "media-" + id.Hex()
	rdata := make([]byte, 0, 1+len(lbl)+2)
	rdata = append(rdata, byte(len(lbl)))
	rdata = append(rdata, lbl...)
	rdata = append(rdata, 0xc0, byte(svcOff))
	pkt = binary.BigEndian.AppendUint16(pkt, uint16(len(rdata)))
	pkt = append(pkt, rdata...)

	compMsg, err := DecodeMessage(pkt)
	if err != nil {
		t.Fatalf("DecodeMessage(compressed PTR): %v", err)
	}
	if len(compMsg.Answers) != 1 || compMsg.Answers[0].Target != "media-"+id.Hex()+"."+ServiceDomain {
		t.Fatalf("unexpected compressed PTR target: %+v", compMsg.Answers)
	}

	// 4. Malformed & cyclic compression pointer packets must return errors without panicking.
	badPackets := [][]byte{
		{},
		{0, 1, 2},
		// Compression pointer cycle pointing to itself (offset 12 -> 0xc00c).
		{0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 0xc0, 0x0c, 0, 12, 0, 1},
		// Truncated RDATA length.
		{0, 0, 0x84, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 0, 1, 0, 1, 0, 0, 0, 10, 0, 50, 1, 2},
	}
	for i, bp := range badPackets {
		if _, err := DecodeMessage(bp); err == nil {
			t.Errorf("bad packet %d unexpectedly decoded without error", i)
		}
	}
}

func TestTXTMetadataSanitizationAndLimits(t *testing.T) {
	id, _ := nodeid.Parse("1111 2222 3333 4444")

	// Control characters stripped from DisplayName, invalid/oversized meta entries dropped, max 6 kept.
	ad := Advertisement{
		NodeID:      id,
		Service:     "androfuse",
		DisplayName: "Pixel\r\n 9\x00 Pro",
		Platform:    "Android",
		Port:        54321,
		Meta: map[string]string{
			"k1":      "v1",
			"k2":      "v2",
			"k3":      "v3",
			"k4":      "v4",
			"k5":      "v5",
			"k6":      "v6",
			"k7":      "dropped-over-max-6",
			"bad\n":   "ctrl-key",
			"badval":  "has\x07bell",
			"toolong": strings.Repeat("a", 100),
		},
	}
	txt, err := BuildTXTRecords(ad)
	if err != nil {
		t.Fatalf("BuildTXTRecords: %v", err)
	}
	parsed, ok := parseTXTRecords(txt)
	if !ok {
		t.Fatalf("parseTXTRecords rejected sanitized TXT: %v", txt)
	}
	if parsed.DisplayName != "Pixel 9 Pro" {
		t.Fatalf("DisplayName control chars not stripped: %q", parsed.DisplayName)
	}
	if parsed.Platform != "android" {
		t.Fatalf("Platform not normalized lowercase: %q", parsed.Platform)
	}
	if len(parsed.Meta) != MaxMetaEntries {
		t.Fatalf("expected %d meta entries, got %d: %+v", MaxMetaEntries, len(parsed.Meta), parsed.Meta)
	}
	if _, hasK7 := parsed.Meta["k7"]; hasK7 {
		t.Fatalf("expected k7 to be dropped after MaxMetaEntries cap: %+v", parsed.Meta)
	}
	if _, hasLong := parsed.Meta["toolong"]; hasLong {
		t.Fatalf("expected oversized meta entry to be rejected: %+v", parsed.Meta)
	}

	// Verify UTF-8 CJK display names round-trip cleanly and truncate on valid rune boundaries.
	utf8Name := "客厅媒体服务器-" + strings.Repeat("音", 40)
	sanitizedUTF8 := SanitizeTXTField(utf8Name, maxDisplayNameBytes)
	if len(sanitizedUTF8) > maxDisplayNameBytes || !strings.HasPrefix(sanitizedUTF8, "客厅媒体服务器-") {
		t.Fatalf("UTF-8 display name truncation invalid: len=%d val=%q", len(sanitizedUTF8), sanitizedUTF8)
	}
	adUTF8 := Advertisement{NodeID: id, Service: "media-peer", DisplayName: "客厅主机", Platform: "windows", Port: 51234}
	txtUTF8, err := BuildTXTRecords(adUTF8)
	if err != nil {
		t.Fatalf("BuildTXTRecords(UTF-8): %v", err)
	}
	parsedUTF8, ok := parseTXTRecords(txtUTF8)
	if !ok || parsedUTF8.DisplayName != "客厅主机" {
		t.Fatalf("UTF-8 DisplayName round-trip failed: %+v ok=%v", parsedUTF8, ok)
	}

	// Reject malformed TXT entries directly.
	if _, ok := parseTXTRecords([]string{"v=2", "svc=media", "nid=" + id.Hex()}); ok {
		t.Fatal("expected unknown version v=2 to be rejected")
	}
	if _, ok := parseTXTRecords([]string{"v=1", "svc=media", "nid=0000000000000000"}); ok {
		t.Fatal("expected zero nid to be rejected")
	}
	if _, ok := parseTXTRecords([]string{"v=1", "svc=media", "nid=" + id.Hex(), "name=bad\x00name"}); ok {
		t.Fatal("expected control character in TXT entry to be rejected")
	}
}

func TestFilterLANInterfacesProxyAndSentinelRejection(t *testing.T) {
	mustCIDR := func(s string) net.IPNet {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatalf("ParseCIDR(%q): %v", s, err)
		}
		return net.IPNet{IP: ip, Mask: n.Mask}
	}

	ifaces := []netaddr.InterfaceSnapshot{
		// Valid physical LAN interfaces.
		{Name: "en0", Flags: net.FlagUp | net.FlagBroadcast | net.FlagMulticast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("192.168.1.42/24")}},
		{Name: "eth0", Flags: net.FlagUp | net.FlagBroadcast | net.FlagMulticast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("10.0.10.5/24")}},
		// Loopback + EasyTier local DNS sentinel on loopback.
		{Name: "lo", Flags: net.FlagUp | net.FlagLoopback, Addrs: []net.IPNet{mustCIDR("127.0.0.1/8"), mustCIDR("127.0.0.153/32")}},
		// Proxy TUNs & Fake-IPs.
		{Name: "Clash", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("198.18.0.1/16")}},
		{Name: "mihomo-tun", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("172.19.0.1/30")}},
		{Name: "SingBox", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("198.19.0.1/16")}},
		// CGNAT / Tailscale / EasyTier / WireGuard overlay adapters.
		{Name: "tailscale0", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("100.80.10.9/32")}},
		{Name: "easytier0", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("10.126.126.5/24")}},
		{Name: "utun4", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("10.144.0.5/24")}},
		{Name: "en1", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("100.64.5.5/24")}},
		// Fusion sentinels and link-local.
		{Name: "en2", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{
			mustCIDR("100.100.100.1/32"),
			mustCIDR("100.100.100.2/32"),
			mustCIDR("100.100.100.53/32"),
			mustCIDR("100.100.100.100/32"),
			mustCIDR("100.100.100.101/32"),
			mustCIDR("169.254.53.53/16"),
			mustCIDR("169.254.12.34/16"),
		}},
		// Virtual bridges (Hyper-V, localized Hyper-V, WSL, Docker, VMware).
		{Name: "vEthernet (Default Switch)", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("172.24.0.1/20")}},
		{Name: "vEthernet (默认交换机)", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("172.25.0.1/20")}},
		{Name: "vEthernet (WSL)", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("172.26.0.1/20")}},
		{Name: "docker0", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("172.17.0.1/16")}},
		{Name: "vmnet8", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("192.168.180.1/24")}},
		// Cellular adapters (by name and explicit flag).
		{Name: "rmnet_data0", Flags: net.FlagUp | net.FlagBroadcast, Addrs: []net.IPNet{mustCIDR("10.50.1.2/24")}},
		{Name: "ccmni0", Flags: net.FlagUp | net.FlagBroadcast, Addrs: []net.IPNet{mustCIDR("10.50.2.2/24")}},
		{Name: "cell0", Flags: net.FlagUp | net.FlagBroadcast, Cellular: true, Addrs: []net.IPNet{mustCIDR("192.168.99.2/24")}},
	}

	gotProd := FilterLANInterfaces(ifaces, false)
	if len(gotProd) != 2 || gotProd[0].IP.String() != "10.0.10.5" || gotProd[1].IP.String() != "192.168.1.42" {
		t.Fatalf("production FilterLANInterfaces mismatch: got %+v", gotProd)
	}

	gotLoop := FilterLANInterfaces(ifaces, true)
	if len(gotLoop) != 3 || gotLoop[0].IP.String() != "10.0.10.5" || gotLoop[1].IP.String() != "127.0.0.1" || gotLoop[2].IP.String() != "192.168.1.42" {
		t.Fatalf("allowLoopback FilterLANInterfaces mismatch (must still drop 127.0.0.153): got %+v", gotLoop)
	}
}

func TestSelectPeerIPsFakeIPCGNATRejectionAndSubnetPreference(t *testing.T) {
	local := []LANInterface{
		{Name: "en0", IP: net.IPv4(192, 168, 1, 10).To4(), Mask: net.CIDRMask(24, 32)},
		{Name: "en1", IP: net.IPv4(10, 0, 5, 10).To4(), Mask: net.CIDRMask(24, 32)},
	}

	// 1. Multiple A records: prefer the one matching raddr.IP's subnet.
	got := selectPeerIPs(
		[]net.IP{net.IPv4(10, 0, 5, 88), net.IPv4(192, 168, 1, 88)},
		net.IPv4(192, 168, 1, 20),
		local,
		false,
	)
	if len(got) != 2 || got[0].String() != "192.168.1.88" {
		t.Fatalf("expected subnet-matching IP 192.168.1.88 first, got %v", got)
	}

	// 2. Missing A record: fall back to raddr.IP when it is a valid LAN IPv4.
	gotMissing := selectPeerIPs(nil, net.IPv4(192, 168, 1, 77), local, false)
	if len(gotMissing) != 1 || gotMissing[0].String() != "192.168.1.77" {
		t.Fatalf("expected raddr fallback 192.168.1.77, got %v", gotMissing)
	}
	if bad := selectPeerIPs(nil, net.IPv4(198, 18, 0, 5), local, false); len(bad) != 0 {
		t.Fatalf("expected Fake-IP raddr fallback to be rejected, got %v", bad)
	}
	if bad := selectPeerIPs(nil, net.IPv4(100, 64, 0, 5), local, false); len(bad) != 0 {
		t.Fatalf("expected CGNAT raddr fallback to be rejected, got %v", bad)
	}

	// 3. Explicit Fake-IP / CGNAT / Fusion sentinel A records MUST be rejected (no loopback fallback!).
	for _, badIP := range []net.IP{
		net.IPv4(198, 18, 0, 99),
		net.IPv4(100, 64, 1, 2),
		net.IPv4(100, 100, 100, 2),
		net.IPv4(169, 254, 10, 20),
		net.IPv4(127, 0, 0, 153),
	} {
		if res := selectPeerIPs([]net.IP{badIP}, net.IPv4(127, 0, 0, 1), local, true); len(res) != 0 {
			t.Fatalf("expected invalid A record %s to be rejected completely, got %v", badIP, res)
		}
	}

	// 4. Mixed valid + invalid A records: strip invalid, keep valid.
	mixed := selectPeerIPs(
		[]net.IP{net.IPv4(198, 18, 0, 99), net.IPv4(100, 64, 0, 5), net.IPv4(192, 168, 1, 66)},
		net.IPv4(192, 168, 1, 66),
		local,
		false,
	)
	if len(mixed) != 1 || mixed[0].String() != "192.168.1.66" {
		t.Fatalf("expected only valid LAN IP 192.168.1.66 from mixed A records, got %v", mixed)
	}
}

func TestLoopbackUnicastQueryAndCacheTTL(t *testing.T) {
	port := reserveEphemeralUDPPort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)

	idA, _ := nodeid.Parse("aaaa 1111 bbbb 2222")
	idB, _ := nodeid.Parse("cccc 3333 dddd 4444")

	now := time.Date(2026, 12, 25, 18, 0, 0, 0, time.UTC)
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

	responder := New(Config{
		Service:            "media-peer",
		AppID:              "com.example.media",
		SelfNodeID:         func() nodeid.NodeID { return idA },
		MulticastAddr:      addr,
		AllowLoopback:      true,
		InterfaceSnapshots: loopbackOnlySnapshots,
		Now:                getNow,
	})
	defer responder.Close()

	if err := responder.SetAdvertising(&Advertisement{
		NodeID:      idA,
		DisplayName: "NAS Box",
		Platform:    "linux",
		Port:        51987,
		Meta:        map[string]string{"kind": "library", "proto": "v2"},
	}); err != nil {
		t.Fatalf("responder SetAdvertising: %v", err)
	}
	if !responder.IsAdvertising() || responder.ResponderAddr() == "" {
		t.Fatal("expected responder socket to be open")
	}

	// Querier with responder completely OFF (:5353 not bound) discovers responder over ephemeral :0 socket!
	querier := New(Config{
		SelfNodeID:         func() nodeid.NodeID { return idB },
		MulticastAddr:      addr,
		AllowLoopback:      true,
		InterfaceSnapshots: loopbackOnlySnapshots,
		QueryWindow:        250 * time.Millisecond,
		Now:                getNow,
	})
	defer querier.Close()

	if querier.IsAdvertising() {
		t.Fatal("querier should not open responder socket")
	}

	peers, err := querier.Query(context.Background(), "media-peer")
	if err != nil {
		t.Fatalf("querier.Query: %v", err)
	}
	if len(peers) != 1 {
		t.Fatalf("expected 1 discovered peer, got %d: %+v", len(peers), peers)
	}
	p := peers[0]
	if p.NodeID != idA || p.Service != "media-peer" || p.AppID != "com.example.media" ||
		p.DisplayName != "NAS Box" || p.Platform != "linux" || p.Port != 51987 ||
		p.Host != "127.0.0.1" || p.Addr != "127.0.0.1:51987" ||
		p.Meta["kind"] != "library" || p.Meta["proto"] != "v2" {
		t.Fatalf("unexpected discovered peer fields: %+v", p)
	}

	// Self-exclusion: a querier sharing idA must ignore its own advertisement.
	selfQuerier := New(Config{
		SelfNodeID:         func() nodeid.NodeID { return idA },
		MulticastAddr:      addr,
		AllowLoopback:      true,
		InterfaceSnapshots: loopbackOnlySnapshots,
		QueryWindow:        120 * time.Millisecond,
	})
	defer selfQuerier.Close()
	selfPeers, err := selfQuerier.Query(context.Background(), "media-peer")
	if err != nil {
		t.Fatalf("selfQuerier.Query: %v", err)
	}
	if len(selfPeers) != 0 {
		t.Fatalf("expected self-advertisement to be ignored, got %+v", selfPeers)
	}

	// Cache TTL expiration after 121s.
	advance(121 * time.Second)
	if expired := querier.Peers("media-peer"); len(expired) != 0 {
		t.Fatalf("expected peer cache entry to expire after 120s, got %+v", expired)
	}
}

func TestMultiInstanceCoexistenceGoodbyeAndSuspendTeardown(t *testing.T) {
	port := reserveEphemeralUDPPort(t)
	mcastAddr := fmt.Sprintf("224.0.0.251:%d", port)

	idA, _ := nodeid.Parse("1111 2222 3333 4444")
	idB, _ := nodeid.Parse("5555 6666 7777 8888")
	idQ, _ := nodeid.Parse("9999 aaaa bbbb cccc")

	var peerChangeCalls atomic.Int32
	svcA := New(Config{
		Service:            "media-peer",
		SelfNodeID:         func() nodeid.NodeID { return idA },
		MulticastAddr:      mcastAddr,
		AllowLoopback:      true,
		InterfaceSnapshots: loopbackOnlySnapshots,
		QueryWindow:        300 * time.Millisecond,
		OnPeerChange: func([]Peer) {
			peerChangeCalls.Add(1)
		},
	})
	defer svcA.Close()

	svcB := New(Config{
		Service:            "androfuse",
		SelfNodeID:         func() nodeid.NodeID { return idB },
		MulticastAddr:      mcastAddr,
		AllowLoopback:      true,
		InterfaceSnapshots: loopbackOnlySnapshots,
		QueryWindow:        300 * time.Millisecond,
	})
	defer svcB.Close()

	// Both responders bind the SAME UDP multicast port simultaneously via SO_REUSEADDR / SO_REUSEPORT!
	if err := svcA.SetAdvertising(&Advertisement{
		NodeID:      idA,
		DisplayName: "Desktop A",
		Platform:    "windows",
		Port:        51111,
		Meta:        map[string]string{"role": "desktop"},
	}); err != nil {
		t.Fatalf("svcA SetAdvertising: %v", err)
	}
	if err := svcB.SetAdvertising(&Advertisement{
		NodeID:      idB,
		DisplayName: "Phone B",
		Platform:    "android",
		Port:        52222,
		Meta:        map[string]string{"kind": "phone"},
	}); err != nil {
		t.Fatalf("svcB SetAdvertising (coexistence on same port): %v", err)
	}

	// Third querier (no responder running) discovers BOTH instances on the shared multicast port!
	querier := New(Config{
		SelfNodeID:         func() nodeid.NodeID { return idQ },
		MulticastAddr:      mcastAddr,
		AllowLoopback:      true,
		InterfaceSnapshots: loopbackOnlySnapshots,
		QueryWindow:        350 * time.Millisecond,
	})
	defer querier.Close()

	allPeers, err := querier.Query(context.Background(), "")
	if err != nil {
		t.Fatalf("querier.Query(all): %v", err)
	}
	if len(allPeers) != 2 {
		t.Fatalf("expected 2 coexisting instances discovered, got %d: %+v", len(allPeers), allPeers)
	}

	// Service filter isolates only "androfuse".
	afPeers := querier.Peers("androfuse")
	if len(afPeers) != 1 || afPeers[0].NodeID != idB || afPeers[0].Port != 52222 || afPeers[0].Meta["kind"] != "phone" {
		t.Fatalf("unexpected filtered androfuse peers: %+v", afPeers)
	}

	// Ensure svcA has svcB in its passive cache (either from startup announcement or query).
	if len(svcA.Peers("androfuse")) == 0 {
		_, _ = svcA.Query(context.Background(), "androfuse")
	}
	if len(svcA.Peers("androfuse")) != 1 {
		t.Fatalf("expected svcA to see svcB before goodbye, got %+v", svcA.Peers(""))
	}

	// StopResponder on svcB emits TTL=0 goodbye packet -> svcA evicts svcB immediately & svcB closes socket!
	if err := svcB.StopResponder(); err != nil {
		t.Fatalf("svcB.StopResponder: %v", err)
	}
	if svcB.IsAdvertising() || svcB.ResponderAddr() != "" {
		t.Fatal("expected svcB responder socket to be completely closed after StopResponder")
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if len(svcA.Peers("androfuse")) == 0 {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if rem := svcA.Peers("androfuse"); len(rem) != 0 {
		t.Fatalf("expected TTL=0 goodbye to evict svcB from svcA cache, still present: %+v", rem)
	}
	if peerChangeCalls.Load() == 0 {
		t.Fatal("expected OnPeerChange callback to fire on peer arrival/goodbye")
	}

	// SetSuspended(true) on svcA tears down responder socket completely & skips active queries!
	if err := svcA.SetSuspended(true); err != nil {
		t.Fatalf("svcA.SetSuspended(true): %v", err)
	}
	if svcA.IsAdvertising() || svcA.ResponderAddr() != "" || !svcA.IsSuspended() {
		t.Fatal("expected svcA socket torn down while suspended")
	}
	querier.ClearCache()
	if gotWhileSuspended, err := querier.Query(context.Background(), "media-peer"); err != nil || len(gotWhileSuspended) != 0 {
		t.Fatalf("expected suspended responder to be unreachable, got %+v err=%v", gotWhileSuspended, err)
	}

	// Suspended querier skips network I/O and returns cache immediately.
	_ = querier.SetSuspended(true)
	t0 := time.Now()
	if _, err := querier.Query(context.Background(), ""); err != nil {
		t.Fatalf("suspended Query returned unexpected error: %v", err)
	}
	if time.Since(t0) > 100*time.Millisecond {
		t.Fatalf("suspended Query should return immediately without waiting on network window, took %v", time.Since(t0))
	}
	_ = querier.SetSuspended(false)

	// SetSuspended(false) automatically resumes svcA's preserved Advertisement!
	if err := svcA.SetSuspended(false); err != nil {
		t.Fatalf("svcA.SetSuspended(false): %v", err)
	}
	if !svcA.IsAdvertising() || svcA.ResponderAddr() == "" {
		t.Fatal("expected svcA responder to reopen automatically after SetSuspended(false)")
	}
	resumed, err := querier.Query(context.Background(), "media-peer")
	if err != nil || len(resumed) != 1 || resumed[0].NodeID != idA || resumed[0].Port != 51111 {
		t.Fatalf("expected svcA discoverable again after resume, got %+v err=%v", resumed, err)
	}

	// Two DIFFERENT services on the SAME NodeID coexist in cache without overwriting each other!
	svcA2 := New(Config{
		Service:            "androfuse",
		SelfNodeID:         func() nodeid.NodeID { return idA },
		MulticastAddr:      mcastAddr,
		AllowLoopback:      true,
		InterfaceSnapshots: loopbackOnlySnapshots,
	})
	defer svcA2.Close()
	if err := svcA2.SetAdvertising(&Advertisement{
		NodeID:      idA,
		DisplayName: "Desktop A Companion",
		Platform:    "windows",
		Port:        53333,
	}); err != nil {
		t.Fatalf("svcA2 SetAdvertising (same NodeID, different service): %v", err)
	}
	querier.ClearCache()
	bothSameNode, err := querier.Query(context.Background(), "")
	if err != nil || len(bothSameNode) != 2 {
		t.Fatalf("expected 2 distinct services for same NodeID idA, got %d: %+v err=%v", len(bothSameNode), bothSameNode, err)
	}
}
