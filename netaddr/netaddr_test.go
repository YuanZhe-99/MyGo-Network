package netaddr

import (
	"context"
	"encoding/binary"
	"net"
	"strings"
	"testing"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

func TestEasyTierSentinelsAndFakeIP(t *testing.T) {
	sentinels := []string{
		"100.100.100.1",
		"100.100.100.2",
		"100.100.100.53",
		"100.100.100.100",
		"100.100.100.101",
		"fd4d:7947:6f00::1",
		"fd4d:7947:6f00::2",
		"fd4d:7947:6f00:abcd::53",
		"169.254.53.53",
		"127.0.0.153",
	}
	for _, s := range sentinels {
		ip := net.ParseIP(s)
		if !IsEasyTierSentinelIP(ip) {
			t.Errorf("IsEasyTierSentinelIP(%s) = false, want true", s)
		}
		if !IsInvalidProxyOrReservedIP(ip) {
			t.Errorf("IsInvalidProxyOrReservedIP(%s) = false, want true", s)
		}
		if !IsInvalidProxyOrReservedAddress(net.JoinHostPort(s, "42891")) {
			t.Errorf("IsInvalidProxyOrReservedAddress(%s:42891) = false, want true", s)
		}
	}

	for _, f := range []string{"198.18.0.1", "198.18.12.34", "198.19.255.254"} {
		ip := net.ParseIP(f)
		if !IsFakeIP(ip) || !IsInvalidProxyOrReservedIP(ip) {
			t.Errorf("expected Fake-IP %s to be blocked", f)
		}
	}

	for _, ll := range []string{"169.254.1.2", "169.254.254.254", "fe80::1", "fe80::abcd:1234"} {
		ip := net.ParseIP(ll)
		if !IsInvalidProxyOrReservedIP(ip) {
			t.Errorf("expected link-local IP %s to be blocked", ll)
		}
		if !IsInvalidProxyOrReservedAddress(net.JoinHostPort(ll, "42891")) {
			t.Errorf("expected link-local addr %s:42891 to be blocked", ll)
		}
	}
	for _, zoned := range []string{"[fe80::1%eth0]:42891", "[fe80::1%12]:42891"} {
		if !IsInvalidProxyOrReservedAddress(zoned) {
			t.Errorf("expected zoned link-local addr %s to be blocked", zoned)
		}
		if IsHostname(zoned) {
			t.Errorf("zoned IPv6 %s should not be treated as a hostname", zoned)
		}
	}

	valid := []string{"192.168.1.25", "10.126.126.2", "100.64.0.12", "fd7a:115c:a1e0::2"}
	for _, v := range valid {
		ip := net.ParseIP(v)
		if IsEasyTierSentinelIP(ip) || IsInvalidProxyOrReservedIP(ip) {
			t.Errorf("valid IP %s unexpectedly rejected", v)
		}
	}

	// Ordinary 127.0.0.1 is checked via IsLoopbackAddress, not sentinel rejection.
	if IsEasyTierSentinelIP(net.ParseIP("127.0.0.1")) {
		t.Fatal("127.0.0.1 should not be classified as an EasyTier sentinel")
	}
	if !IsLoopbackAddress("127.0.0.1:42891") || !IsLoopbackAddress("localhost:42891") {
		t.Fatal("expected loopback detection for 127.0.0.1 and localhost")
	}
}

func TestClassifyInterfacesFiltering(t *testing.T) {
	mustCIDR := func(s string) net.IPNet {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatalf("ParseCIDR(%q): %v", s, err)
		}
		return net.IPNet{IP: ip, Mask: n.Mask}
	}

	ifaces := []InterfaceSnapshot{
		// Proxy TUNs and bridges that MUST be excluded.
		{Name: "Clash", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("198.18.0.1/16")}},
		{Name: "mihomo-tun", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("172.19.0.1/30")}},
		{Name: "SingBox", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("172.19.0.1/28")}},
		{Name: "FlClash", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("10.0.0.2/30")}},
		{Name: "utun9", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("172.19.0.1/28")}},
		{Name: "utun10", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("10.88.0.1/30")}},
		{Name: "br-0123456789ab", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("172.22.0.1/16")}},
		{Name: "bridge100", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("192.168.64.1/24")}},
		{Name: "vEthernet (WSL (Hyper-V firewall))", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("172.25.16.1/20")}},
		{Name: "waydroid0", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("192.168.240.1/24")}},
		// Fusion sentinel TUN IP MUST be excluded even on a valid TUN name.
		{Name: "mygo0", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("100.100.100.2/32")}},
		// Valid interfaces that MUST survive.
		{Name: "en0", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("192.168.1.42/24")}},
		{Name: "utun4", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("10.126.126.5/24")}},
		{Name: "tailscale0", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("100.80.10.9/32")}},
	}

	mesh := MeshProbeResult{
		TailscaleIPs:     map[string]bool{"100.80.10.9": true},
		EasyTierIPs:      map[string]bool{"10.126.126.5": true},
		TailscaleDomains: []string{"host.example.ts.net"},
		EasyTierDomains:  []string{"host.et.net"},
		MDNSHostname:     "studio.local",
	}

	got := ClassifyInterfaces(ifaces, "42891", mesh)
	wantAddrs := []string{
		"192.168.1.42:42891",
		"studio.local:42891",
		"host.example.ts.net:42891",
		"100.80.10.9:42891",
		"host.et.net:42891",
		"10.126.126.5:42891",
	}
	if len(got) != len(wantAddrs) {
		t.Fatalf("ClassifyInterfaces got %+v, want %v", got, wantAddrs)
	}
	for i, w := range wantAddrs {
		if got[i].Addr != w {
			t.Errorf("got[%d] = %+v, want addr %q", i, got[i], w)
		}
	}
}

func TestFilterRemoteEndpointsLoopbackTrap(t *testing.T) {
	in := []AdvertisedEndpoint{
		{Addr: "127.0.0.1:42891", Kind: KindLAN},
		{Addr: "127.0.0.1:42891", Kind: KindManual, Manual: true},
		{Addr: "[::1]:42891", Kind: KindLAN},
		{Addr: "localhost:42891", Kind: KindLAN},
		{Addr: "100.100.100.2:42891", Kind: KindMesh},
		{Addr: "198.18.0.5:42891", Kind: KindLAN},
		{Addr: "192.168.1.99:42891", Kind: KindLAN}, // collides with local IP
		{Addr: "192.168.1.50:42891", Kind: KindLAN},
		{Addr: "nas.home.mygo.internal:42891", Kind: KindEasyTier},
	}

	got := FilterRemoteEndpoints(in, FilterOptions{
		AllowLoopback: false,
		LocalIPs:      map[string]bool{"192.168.1.99": true},
	})
	if len(got) != 2 {
		t.Fatalf("FilterRemoteEndpoints default got %+v, want 2 endpoints", got)
	}
	for _, ep := range got {
		if IsLoopbackAddress(ep.Addr) || IsInvalidProxyOrReservedAddress(ep.Addr) {
			t.Fatalf("unsafe endpoint leaked: %+v", ep)
		}
	}

	gotWithLoopback := FilterRemoteEndpoints([]AdvertisedEndpoint{{Addr: "127.0.0.1:42891"}}, FilterOptions{
		AllowLoopback: true,
		LocalIPs:      map[string]bool{},
	})
	if len(gotWithLoopback) != 1 || gotWithLoopback[0].Addr != "127.0.0.1:42891" {
		t.Fatalf("expected explicit AllowLoopback to preserve 127.0.0.1, got %+v", gotWithLoopback)
	}
}

func TestMergeBridgeStatus(t *testing.T) {
	base := []AdvertisedEndpoint{
		{Addr: "192.168.1.10:42891", Kind: KindLAN},
	}
	st := &bridge.Status{
		Networks: []bridge.NetworkStatus{
			{
				ID:             "et-home",
				Kind:           "easytier",
				Connected:      true,
				SelfIPv4:       "10.126.126.8",
				SelfIPv6:       "fd12:3456::8",
				MagicDNSDomain: "desk.et.net",
				ScopedDomain:   "desk.home.mygo.internal",
			},
			{
				ID:             "ts-work",
				Kind:           "tailscale",
				Connected:      true,
				SelfIPv4:       "100.77.88.99",
				MagicDNSDomain: "desk.tail.ts.net",
			},
			{
				ID:        "offline-net",
				Kind:      "easytier",
				Connected: false,
				SelfIPv4:  "10.200.0.2",
			},
			{
				ID:        "bad-sentinel",
				Kind:      "easytier",
				Connected: true,
				SelfIPv4:  "100.100.100.2",
			},
		},
	}

	got := MergeBridgeStatus(base, "42891", st)
	has := map[string]AdvertisedEndpoint{}
	for _, ep := range got {
		has[ep.Addr] = ep
	}
	for _, want := range []string{
		"192.168.1.10:42891",
		"desk.tail.ts.net:42891",
		"100.77.88.99:42891",
		"desk.et.net:42891",
		"desk.home.mygo.internal:42891",
		"10.126.126.8:42891",
		"[fd12:3456::8]:42891",
	} {
		if _, ok := has[want]; !ok {
			t.Errorf("MergeBridgeStatus missing %q in %+v", want, got)
		}
	}
	if _, leaked := has["10.200.0.2:42891"]; leaked {
		t.Errorf("disconnected network IP should not be merged")
	}
	if _, leaked := has["100.100.100.2:42891"]; leaked {
		t.Errorf("sentinel IP should not be merged")
	}
}

func TestDirectDNSLookupAndEnrichLocalPTR(t *testing.T) {
	dnsAddr, stop := startMockDNSServer(t, map[string][]string{
		"PTR:10.0.64.100.in-addr.arpa.": {"nas.tail.ts.net."},
		"A:nas.tail.ts.net.":            {"100.64.0.10"},
		"PTR:20.0.64.100.in-addr.arpa.": {"spoofed.tail.ts.net."},
		"A:spoofed.tail.ts.net.":        {"100.64.0.99"}, // forward mismatch -> rejected
		"A:fake.tail.ts.net.":           {"198.18.0.77"}, // Fake-IP -> rejected
	})
	defer stop()

	ctx := context.Background()
	ptrs, err := LookupPTRAt(ctx, dnsAddr, "100.64.0.10")
	if err != nil || len(ptrs) != 1 || ptrs[0] != "nas.tail.ts.net" {
		t.Fatalf("LookupPTRAt got %v, err=%v", ptrs, err)
	}
	ips, err := LookupHostAt(ctx, dnsAddr, "nas.tail.ts.net")
	if err != nil || len(ips) != 1 || ips[0].String() != "100.64.0.10" {
		t.Fatalf("LookupHostAt got %v, err=%v", ips, err)
	}
	if _, err := LookupHostAt(ctx, dnsAddr, "fake.tail.ts.net"); err == nil {
		t.Fatal("expected Fake-IP answer to be rejected by LookupHostAt")
	}

	enriched := EnrichEndpointsByLocalPTR(ctx, []Endpoint{
		{Addr: "100.64.0.10:42891", Kind: KindMesh, Source: SourcePeerAuto},
		{Addr: "100.64.0.20:42891", Kind: KindMesh, Source: SourcePeerAuto},
	}, dnsAddr)

	foundValid := false
	for _, ep := range enriched {
		if ep.Addr == "nas.tail.ts.net:42891" && ep.Source == SourceLocalPTR && ep.Kind == KindTailscale {
			foundValid = true
		}
		if strings.Contains(ep.Addr, "spoofed") {
			t.Fatalf("unverified PTR domain leaked: %+v", ep)
		}
	}
	if !foundValid {
		t.Fatalf("expected verified PTR domain in enriched endpoints: %+v", enriched)
	}
}

func TestCellularInterfacesExcludedAndNoCarrierMagicDNSLeak(t *testing.T) {
	mustCIDR := func(s string) net.IPNet {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatalf("ParseCIDR(%q): %v", s, err)
		}
		return net.IPNet{IP: ip, Mask: n.Mask}
	}

	cases := []struct {
		name  string
		iface InterfaceSnapshot
	}{
		{name: "rmnet_data0 CGNAT", iface: InterfaceSnapshot{Name: "rmnet_data0", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("100.64.25.10/32")}}},
		{name: "v4-rmnet_data0 private", iface: InterfaceSnapshot{Name: "v4-rmnet_data0", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("10.42.0.5/24")}}},
		{name: "ccmni0 CGNAT", iface: InterfaceSnapshot{Name: "ccmni0", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("100.88.1.2/24")}}},
		{name: "pdp_ip0 CGNAT", iface: InterfaceSnapshot{Name: "pdp_ip0", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("100.90.2.3/24")}}},
		{name: "clat4 private", iface: InterfaceSnapshot{Name: "clat4", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("192.0.0.4/32")}}},
		{name: "wwan0 private", iface: InterfaceSnapshot{Name: "wwan0", Flags: net.FlagUp | net.FlagBroadcast, Addrs: []net.IPNet{mustCIDR("10.10.20.30/24")}}},
		{name: "flagged cellular generic name", iface: InterfaceSnapshot{Name: "cell0", Flags: net.FlagUp | net.FlagPointToPoint, Cellular: true, Addrs: []net.IPNet{mustCIDR("100.70.1.9/24")}}},
	}

	// Spin up a local DNS spy to verify probeLocalMeshDomains sends ZERO UDP packets for cellular CGNAT.
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	defer pc.Close()
	queries := make(chan struct{}, 8)
	go func() {
		buf := make([]byte, 512)
		for {
			if _, _, err := pc.ReadFrom(buf); err != nil {
				return
			}
			select {
			case queries <- struct{}{}:
			default:
			}
		}
	}()

	probeMu.Lock()
	origTS, origET, origOverride := tailscaleDNSServer, easyTierDNSServer, dnsOverrideActive
	origTSCLI, origETCLI := tailscaleCLIProbeFn, easyTierCLIProbeFn
	tailscaleDNSServer = pc.LocalAddr().String()
	easyTierDNSServer = pc.LocalAddr().String()
	dnsOverrideActive = false
	tailscaleCLIProbeFn = nil
	easyTierCLIProbeFn = nil
	probeMu.Unlock()
	defer func() {
		probeMu.Lock()
		tailscaleDNSServer, easyTierDNSServer, dnsOverrideActive = origTS, origET, origOverride
		tailscaleCLIProbeFn, easyTierCLIProbeFn = origTSCLI, origETCLI
		probeMu.Unlock()
	}()

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !tc.iface.Cellular && !IsCellularInterfaceName(tc.iface.Name) {
				t.Fatalf("expected IsCellularInterfaceName(%q) == true", tc.iface.Name)
			}
			eps := ClassifyInterfaces([]InterfaceSnapshot{tc.iface}, "42891", MeshProbeResult{})
			if len(eps) != 0 {
				t.Fatalf("cellular interface %q leaked endpoints: %+v", tc.iface.Name, eps)
			}
			res := probeLocalMeshDomains(context.Background(), []InterfaceSnapshot{tc.iface})
			if len(res.TailscaleIPs) != 0 || len(res.EasyTierIPs) != 0 || len(res.TailscaleDomains) != 0 || len(res.EasyTierDomains) != 0 {
				t.Fatalf("cellular interface %q triggered mesh probe results: %+v", tc.iface.Name, res)
			}
		})
	}

	select {
	case <-queries:
		t.Fatal("cellular CGNAT interface leaked a MagicDNS UDP query")
	default:
	}
}

func TestIsBareOverlayZone(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		// Bare zone suffixes MUST be rejected.
		{host: "et.net", want: true},
		{host: "ET.NET.", want: true},
		{host: "et.net:42891", want: true},
		{host: "ts.net", want: true},
		{host: "tail12345.ts.net", want: true},
		{host: "tail12345.ts.net.", want: true},
		{host: "tail12345.ts.net:42891", want: true},
		{host: "mygo.internal", want: true},
		{host: "mygo.internal:42891", want: true},
		{host: "local", want: true},
		{host: "local:42891", want: true},
		// Valid host FQDNs and IP literals MUST be allowed.
		{host: "desk.et.net", want: false},
		{host: "desk.et.net:42891", want: false},
		{host: "desk.tail12345.ts.net", want: false},
		{host: "desk.tail12345.ts.net:42891", want: false},
		{host: "sub.desk.tail12345.ts.net", want: false},
		{host: "desk.home.mygo.internal", want: false},
		{host: "nas.mygo.internal", want: false},
		{host: "studio.local", want: false},
		{host: "example.com", want: false},
		{host: "192.168.1.42:42891", want: false},
		{host: "", want: false},
	}
	for _, tc := range cases {
		if got := IsBareOverlayZone(tc.host); got != tc.want {
			t.Errorf("IsBareOverlayZone(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

func TestLocalizedWindowsVirtualBridgeFiltering(t *testing.T) {
	mustCIDR := func(s string) net.IPNet {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatalf("ParseCIDR(%q): %v", s, err)
		}
		return net.IPNet{IP: ip, Mask: n.Mask}
	}

	blocked := []string{
		"vEthernet (默认交换机)",
		"vEthernet (Default Switch)",
		"vEthernet (DockerNAT)",
		"vEthernet (WSL (Hyper-V firewall))",
		"vSwitch (Internal)",
		"Hyper-V Virtual Ethernet Adapter",
		"默认交换机",
		"WSL",
		"Windows Sandbox",
		"multipass0",
		"lima0",
		"orbstack0",
		"colima0",
		"Parallels Shared Networking Adapter",
		"Microsoft ISATAP Adapter",
		"Teredo Tunneling Pseudo-Interface",
		"Microsoft 6to4 Adapter",
		"Microsoft IP-HTTPS Platform Interface",
		"iphttpsinterface",
		"WAN Miniport (IP)",
		"Microsoft Kernel Debug Network Adapter (kdnic)",
		"Bluetooth Network Connection",
		"蓝牙网络连接",
	}
	for _, name := range blocked {
		if !IsLocalVirtualBridgeName(name) {
			t.Errorf("IsLocalVirtualBridgeName(%q) = false, want true", name)
		}
	}

	allowed := []string{
		"Ethernet",
		"以太网",
		"Wi-Fi",
		"WLAN",
		"本地连接",
		"en0",
		"eth0",
		"tailscale0",
		"EasyTier MyGo",
		"mygo0",
		"wg0",
	}
	for _, name := range allowed {
		if IsLocalVirtualBridgeName(name) {
			t.Errorf("IsLocalVirtualBridgeName(%q) = true, want false", name)
		}
	}

	ifaces := []InterfaceSnapshot{
		{Name: "vEthernet (默认交换机)", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("172.25.16.1/20")}},
		{Name: "vSwitch (Internal)", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("172.28.0.1/24")}},
		{Name: "WAN Miniport (IP)", Flags: net.FlagUp | net.FlagBroadcast, Addrs: []net.IPNet{mustCIDR("10.0.99.1/24")}},
		{Name: "Bluetooth Network Connection", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("192.168.44.1/24")}},
		{Name: "EasyTier MyGo", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("100.100.100.2/32"), mustCIDR("100.100.100.1/32"), mustCIDR("fd4d:7947:6f00::1/128")}},
		{Name: "以太网", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("192.168.1.42/24"), mustCIDR("169.254.88.9/16"), mustCIDR("fe80::1/64")}},
	}
	mesh := MeshProbeResult{
		TailscaleDomains: []string{"tail12345.ts.net", "ts.net", "desk.tail12345.ts.net"},
		EasyTierDomains:  []string{"et.net", "mygo.internal", "home.mygo.internal", "desk.et.net", "desk.home.mygo.internal"},
		MDNSHostname:     "local",
	}

	got := ClassifyInterfaces(ifaces, "42891", mesh)
	want := []string{
		"192.168.1.42:42891",
		"desk.tail12345.ts.net:42891",
		"desk.et.net:42891",
		"desk.home.mygo.internal:42891",
	}
	if len(got) != len(want) {
		t.Fatalf("ClassifyInterfaces got %+v, want %v", got, want)
	}
	for i, w := range want {
		if got[i].Addr != w {
			t.Errorf("got[%d] = %+v, want %q", i, got[i], w)
		}
	}
}

func TestFusionModeAutoBridgeAndPTRRecovery(t *testing.T) {
	mustCIDR := func(s string) net.IPNet {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatalf("ParseCIDR(%q): %v", s, err)
		}
		return net.IPNet{IP: ip, Mask: n.Mask}
	}

	dnsAddr, stopDNS := startMockDNSServer(t, map[string][]string{
		// EasyTier IPv4 PTR + forward A for both scoped and legacy et.net domains.
		"PTR:5.126.126.10.in-addr.arpa.": {"desk.home.mygo.internal.", "et.net."},
		"A:desk.home.mygo.internal.":     {"10.126.126.5"},
		"A:desk.et.net.":                 {"10.126.126.5"},
		// Tailscale IPv4 PTR + forward A (also includes a bare zone that must be ignored).
		"PTR:9.10.80.100.in-addr.arpa.": {"tail12345.ts.net.", "desk.tail12345.ts.net."},
		"A:desk.tail12345.ts.net.":      {"100.80.10.9"},
		// Tailscale IPv4 without PTR (older Easytier-MyGo v0.8.1 behavior), recoverable via bare zone + host label.
		"A:mybox.tail99999.ts.net.":      {"100.80.10.19"},
		"A:mybox.work.mygo.internal.":    {"100.80.10.19"},
		"A:spoof.tail99999.ts.net.":      {"100.80.10.99"},
		"PTR:8.126.126.10.in-addr.arpa.": {"peer.home.mygo.internal."},
		"A:peer.home.mygo.internal.":     {"10.126.126.8"},
	})
	defer stopDNS()

	// Verify LookupPTRAt drops bare overlay zone suffixes directly.
	ptrs, err := LookupPTRAt(context.Background(), dnsAddr, "100.80.10.9")
	if err != nil || len(ptrs) != 1 || ptrs[0] != "desk.tail12345.ts.net" {
		t.Fatalf("LookupPTRAt bare-zone filter got %v, err=%v", ptrs, err)
	}

	fusionIfaces := []InterfaceSnapshot{
		{Name: "以太网", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("192.168.1.42/24"), mustCIDR("169.254.22.33/16")}},
		{Name: "vEthernet (默认交换机)", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("172.25.16.1/20")}},
		{Name: "EasyTier MyGo", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("100.100.100.2/32"), mustCIDR("fd4d:7947:6f00::1/128")}},
	}

	probeMu.Lock()
	origSnap := localInterfacesSnapFn
	origProv := interfaceProviderFn
	origBridge := bridgeStatusProbeFn
	origFusionDNS := fusionDNSServers
	origTSDNS, origETDNS := tailscaleDNSServer, easyTierDNSServer
	origHostLabel := localHostLabelFn
	origTSCLI, origETCLI, origMDNS := tailscaleCLIProbeFn, easyTierCLIProbeFn, localMDNSHostnameFn
	localInterfacesSnapFn = func() ([]InterfaceSnapshot, error) { return fusionIfaces, nil }
	interfaceProviderFn = nil
	fusionDNSServers = []string{dnsAddr}
	// Simulate Tailscale Quad100 and EasyTier MagicDNS being OFF in Fusion Mode.
	tailscaleDNSServer = "127.0.0.1:1"
	easyTierDNSServer = "127.0.0.1:1"
	localHostLabelFn = func() string { return "mybox" }
	tailscaleCLIProbeFn = nil
	easyTierCLIProbeFn = nil
	localMDNSHostnameFn = nil
	bridgeStatusProbeFn = func(context.Context) (*bridge.Status, error) {
		return &bridge.Status{
			Protocol:  bridge.Protocol,
			Dataplane: bridge.DataplaneTUN,
			DNSAddr:   dnsAddr,
			Networks: []bridge.NetworkStatus{
				{
					ID:             "ts-1",
					Kind:           "tailscale",
					Connected:      true,
					SelfIPv4:       "100.80.10.9",
					MagicDNSDomain: "tail12345.ts.net", // bare 3-label zone from older daemon
				},
				{
					ID:             "et-1",
					Kind:           "easytier",
					Connected:      true,
					SelfIPv4:       "10.126.126.5",
					MagicDNSDomain: "et.net",             // bare 2-label zone from older daemon
					ScopedDomain:   "home.mygo.internal", // bare 3-label network zone from older daemon
				},
			},
		}, nil
	}
	probeMu.Unlock()
	InvalidateLocalCache()
	defer func() {
		probeMu.Lock()
		localInterfacesSnapFn = origSnap
		interfaceProviderFn = origProv
		bridgeStatusProbeFn = origBridge
		fusionDNSServers = origFusionDNS
		tailscaleDNSServer, easyTierDNSServer = origTSDNS, origETDNS
		localHostLabelFn = origHostLabel
		tailscaleCLIProbeFn, easyTierCLIProbeFn, localMDNSHostnameFn = origTSCLI, origETCLI, origMDNS
		probeMu.Unlock()
		InvalidateLocalCache()
	}()

	t.Run("explicit diagnostic auto-bridge and PTR recovery", func(t *testing.T) {
		got := ProbeLocalEndpoints(context.Background(), "42891", nil)
		has := map[string]AdvertisedEndpoint{}
		for _, ep := range got {
			has[ep.Addr] = ep
		}
		for _, want := range []string{
			"192.168.1.42:42891",
			"desk.tail12345.ts.net:42891",
			"100.80.10.9:42891",
			"desk.et.net:42891",
			"desk.home.mygo.internal:42891",
			"10.126.126.5:42891",
		} {
			if _, ok := has[want]; !ok {
				t.Errorf("DetectLocalEndpoints missing %q in %+v", want, got)
			}
		}
		for _, bad := range []string{
			"100.100.100.2:42891",
			"172.25.16.1:42891",
			"169.254.22.33:42891",
			"et.net:42891",
			"tail12345.ts.net:42891",
			"home.mygo.internal:42891",
			"mygo.internal:42891",
		} {
			if _, leaked := has[bad]; leaked {
				t.Errorf("DetectLocalEndpoints leaked forbidden endpoint %q in %+v", bad, got)
			}
		}
	})

	t.Run("explicit bare-zone forward recovery without PTR", func(t *testing.T) {
		st := &bridge.Status{
			DNSAddr: dnsAddr,
			Networks: []bridge.NetworkStatus{
				{
					ID:             "ts-v081",
					Kind:           "tailscale",
					Connected:      true,
					SelfIPv4:       "100.80.10.19",
					MagicDNSDomain: "tail99999.ts.net",
					ScopedDomain:   "work.mygo.internal",
				},
			},
		}
		got := RecoverBridgeNames(context.Background(), nil, "42891", st)
		has := map[string]AdvertisedEndpoint{}
		for _, ep := range got {
			has[ep.Addr] = ep
		}
		for _, want := range []string{
			"mybox.tail99999.ts.net:42891",
			"mybox.work.mygo.internal:42891",
			"100.80.10.19:42891",
		} {
			if _, ok := has[want]; !ok {
				t.Errorf("MergeBridgeStatus missing recovered %q in %+v", want, got)
			}
		}
		for _, bad := range []string{"tail99999.ts.net:42891", "work.mygo.internal:42891"} {
			if _, leaked := has[bad]; leaked {
				t.Errorf("MergeBridgeStatus leaked bare zone %q", bad)
			}
		}
	})

	t.Run("EnrichEndpointsByLocalPTR auto-probes Fusion 100.100.100.53 via 100.100.100.2 TUN", func(t *testing.T) {
		enriched := EnrichEndpointsByLocalPTR(context.Background(), []Endpoint{
			{Addr: "100.80.10.9:42891", Kind: KindMesh, Source: SourcePeerAuto},
			{Addr: "10.126.126.8:42891", Kind: KindMesh, Source: SourcePeerAuto},
		})
		has := map[string]Endpoint{}
		for _, ep := range enriched {
			has[ep.Addr] = ep
		}
		if ep, ok := has["desk.tail12345.ts.net:42891"]; !ok || ep.Kind != KindTailscale || ep.Source != SourceLocalPTR {
			t.Errorf("expected Tailscale PTR enrichment via Fusion DNS, got %+v", enriched)
		}
		if ep, ok := has["peer.home.mygo.internal:42891"]; !ok || ep.Kind != KindEasyTier || ep.Source != SourceLocalPTR {
			t.Errorf("expected EasyTier PTR enrichment via Fusion DNS, got %+v", enriched)
		}
		if _, leaked := has["tail12345.ts.net:42891"]; leaked {
			t.Errorf("bare zone leaked into EnrichEndpointsByLocalPTR: %+v", enriched)
		}
	})

	t.Run("probeLocalMeshDomains probes Fusion DNS when 100.100.100.2 is present", func(t *testing.T) {
		ifacesWithOverlay := append([]InterfaceSnapshot{}, fusionIfaces...)
		ifacesWithOverlay = append(ifacesWithOverlay,
			InterfaceSnapshot{Name: "utun4", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("100.80.10.9/32")}},
			InterfaceSnapshot{Name: "utun5", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("10.126.126.5/24")}},
		)
		res := probeLocalMeshDomains(context.Background(), ifacesWithOverlay)
		if !res.TailscaleIPs["100.80.10.9"] || len(res.TailscaleDomains) != 1 || res.TailscaleDomains[0] != "desk.tail12345.ts.net" {
			t.Errorf("unexpected Tailscale Fusion probe result: %+v", res)
		}
		if !res.EasyTierIPs["10.126.126.5"] || len(res.EasyTierDomains) != 1 || res.EasyTierDomains[0] != "desk.home.mygo.internal" {
			t.Errorf("unexpected EasyTier Fusion probe result: %+v", res)
		}
	})
}

func TestNormalizeEndpointsAndFilterPurgeStaleInvalidEntries(t *testing.T) {
	staleAndValid := []Endpoint{
		// Stale invalid IPs & sentinels that MUST be purged.
		{Addr: "100.100.100.1:42891", Kind: KindMesh, Source: SourcePeerAuto},
		{Addr: "100.100.100.2:42891", Kind: KindMesh, Source: SourcePeerAuto},
		{Addr: "100.100.100.53:42891", Kind: KindMesh, Source: SourcePeerAuto},
		{Addr: "100.100.100.100:42891", Kind: KindMesh, Source: SourcePeerAuto},
		{Addr: "100.100.100.101:42891", Kind: KindMesh, Source: SourcePeerAuto},
		{Addr: "127.0.0.153:42891", Kind: KindMesh, Source: SourcePeerAuto},
		{Addr: "169.254.53.53:42891", Kind: KindMesh, Source: SourcePeerAuto},
		{Addr: "[fd4d:7947:6f00::1]:42891", Kind: KindMesh, Source: SourcePeerAuto},
		{Addr: "[fd4d:7947:6f00::42]:42891", Kind: KindMesh, Source: SourcePeerAuto},
		{Addr: "198.18.0.5:42891", Kind: KindLAN, Source: SourcePeerAuto},
		{Addr: "169.254.10.20:42891", Kind: KindLAN, Source: SourcePeerAuto},
		{Addr: "[fe80::1]:42891", Kind: KindLAN, Source: SourcePeerAuto},
		{Addr: "[fe80::1%eth0]:42891", Kind: KindLAN, Source: SourcePeerAuto},
		// Stale bare overlay DNS zones that MUST be purged.
		{Addr: "et.net:42891", Kind: KindEasyTier, Source: SourcePeerAuto},
		{Addr: "ts.net:42891", Kind: KindTailscale, Source: SourcePeerAuto},
		{Addr: "tail12345.ts.net:42891", Kind: KindTailscale, Source: SourcePeerAuto},
		{Addr: "mygo.internal:42891", Kind: KindEasyTier, Source: SourcePeerAuto},
		{Addr: "local:42891", Kind: KindMDNS, Source: SourcePeerAuto},
		// Valid endpoints that MUST survive.
		{Addr: "192.168.1.50:42891", Kind: KindLAN, Source: SourcePeerAuto},
		{Addr: "studio.local:42891", Kind: KindMDNS, Source: SourcePeerAuto},
		{Addr: "nas.tail12345.ts.net:42891", Kind: KindTailscale, Source: SourcePeerAuto},
		{Addr: "nas.et.net:42891", Kind: KindEasyTier, Source: SourcePeerAuto},
		{Addr: "nas.home.mygo.internal:42891", Kind: KindEasyTier, Source: SourcePeerAuto},
		{Addr: "100.80.10.9:42891", Kind: KindTailscale, Source: SourcePeerAuto},
		{Addr: "10.126.126.5:42891", Kind: KindEasyTier, Source: SourcePeerAuto},
	}

	got := NormalizeEndpoints(staleAndValid)
	want := []string{
		"192.168.1.50:42891",
		"studio.local:42891",
		"nas.tail12345.ts.net:42891",
		"nas.et.net:42891",
		"nas.home.mygo.internal:42891",
		"100.80.10.9:42891",
		"10.126.126.5:42891",
	}
	if len(got) != len(want) {
		t.Fatalf("NormalizeEndpoints got %+v (len %d), want %v (len %d)", got, len(got), want, len(want))
	}
	for i, w := range want {
		if got[i].Addr != w {
			t.Errorf("got[%d] = %+v, want %q", i, got[i], w)
		}
	}

	// Verify FilterRemoteEndpoints also rejects bare zones and new sentinels.
	adv := make([]AdvertisedEndpoint, len(staleAndValid))
	for i, ep := range staleAndValid {
		adv[i] = AdvertisedEndpoint{Addr: ep.Addr, Kind: ep.Kind}
	}
	filtered := FilterRemoteEndpoints(adv, FilterOptions{LocalIPs: map[string]bool{}})
	if len(filtered) != len(want) {
		t.Fatalf("FilterRemoteEndpoints got %+v (len %d), want len %d", filtered, len(filtered), len(want))
	}
}

func TestNormalizeDNSServerAddr(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"100.100.100.53", "100.100.100.53:53"},
		{"127.0.0.153:53", "127.0.0.153:53"},
		{"127.0.0.1:53535", "127.0.0.1:53535"},
		{"fd4d:7947:6f00::53", "[fd4d:7947:6f00::53]:53"},
		{"[::1]:5353", "[::1]:5353"},
		{"", ""},
		{"not-an-ip", ""},
		{"127.0.0.1:0", ""},
	}
	for _, tc := range cases {
		if got := normalizeDNSServerAddr(tc.in); got != tc.want {
			t.Errorf("normalizeDNSServerAddr(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestAsymmetricChannel1HostWithChannel3StandalonePeer(t *testing.T) {
	mustCIDR := func(s string) net.IPNet {
		ip, n, err := net.ParseCIDR(s)
		if err != nil {
			t.Fatalf("ParseCIDR(%q): %v", s, err)
		}
		return net.IPNet{IP: ip, Mask: n.Mask}
	}

	dnsAddr, stopDNS := startMockDNSServer(t, map[string][]string{
		"A:custom-rig.et.net.": {"10.126.126.5"},
	})
	defer stopDNS()

	hostIfaces := []InterfaceSnapshot{
		{Name: "Ethernet", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{mustCIDR("192.168.1.42/24")}},
		{Name: "EasyTier MyGo", Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{mustCIDR("100.100.100.2/32"), mustCIDR("fd4d:7947:6f00::1/128")}},
	}

	probeMu.Lock()
	origSnap := localInterfacesSnapFn
	origProv := interfaceProviderFn
	origFusionDNS := fusionDNSServers
	origMDNS := localMDNSHostnameFn
	origLookup := systemLookupIPFn
	origHostLabel := localHostLabelFn
	localInterfacesSnapFn = func() ([]InterfaceSnapshot, error) { return hostIfaces, nil }
	interfaceProviderFn = nil
	fusionDNSServers = []string{dnsAddr}
	localMDNSHostnameFn = func(context.Context) string { return "custom-rig.local" }
	systemLookupIPFn = func(_ context.Context, host string) ([]net.IP, error) {
		if host == "custom-rig.local" {
			return []net.IP{net.ParseIP("192.168.1.42")}, nil
		}
		return nil, net.ErrClosed
	}
	localHostLabelFn = func() string { return "different-os-host" }
	probeMu.Unlock()
	InvalidateLocalCache()
	defer func() {
		probeMu.Lock()
		localInterfacesSnapFn = origSnap
		interfaceProviderFn = origProv
		fusionDNSServers = origFusionDNS
		localMDNSHostnameFn = origMDNS
		systemLookupIPFn = origLookup
		localHostLabelFn = origHostLabel
		probeMu.Unlock()
		InvalidateLocalCache()
	}()

	// Host A runs EasyTier MyGo (Channel 1) connected to Tailscale + EasyTier.
	// Even with ScopedDomain populated, Channel 3 MUST still broadcast universal
	// SelfIPv4 + *.ts.net + *.et.net alongside LAN + .local so standalone Peer B
	// (without EasyTier MyGo) can dial Host A directly.
	hubStatus := &bridge.Status{
		Protocol:  bridge.Protocol,
		Dataplane: bridge.DataplaneTUN,
		DNSAddr:   dnsAddr,
		Networks: []bridge.NetworkStatus{
			{
				ID:             "ts-1",
				Kind:           "tailscale",
				Connected:      true,
				SelfIPv4:       "100.80.10.9",
				MagicDNSDomain: "custom-rig.tail12345.ts.net",
				ScopedDomain:   "custom-rig.tsnet.mygo.internal",
			},
			{
				ID:             "et-1",
				Kind:           "easytier",
				Connected:      true,
				SelfIPv4:       "10.126.126.5",
				MagicDNSDomain: "et.net", // bare zone -> recovered to custom-rig.et.net via scopedHost label
				ScopedDomain:   "custom-rig.home.mygo.internal",
			},
		},
	}

	hostAdv := ProbeLocalEndpoints(context.Background(), "42891", hubStatus)
	pos := map[string]int{}
	for i, ep := range hostAdv {
		pos[ep.Addr] = i
	}
	for _, want := range []string{
		"192.168.1.42:42891",
		"custom-rig.local:42891",
		"custom-rig.tail12345.ts.net:42891",
		"100.80.10.9:42891",
		"custom-rig.tsnet.mygo.internal:42891",
		"custom-rig.et.net:42891",
		"10.126.126.5:42891",
		"custom-rig.home.mygo.internal:42891",
	} {
		if _, ok := pos[want]; !ok {
			t.Fatalf("Channel 3 advertisement missing %q in %+v", want, hostAdv)
		}
	}
	// Universal Channel 3 addresses MUST rank ahead of *.mygo.internal scoped names.
	if !(pos["custom-rig.tail12345.ts.net:42891"] < pos["100.80.10.9:42891"] &&
		pos["100.80.10.9:42891"] < pos["custom-rig.tsnet.mygo.internal:42891"]) {
		t.Errorf("Tailscale universal endpoints did not outrank *.mygo.internal: %+v", hostAdv)
	}
	if !(pos["custom-rig.et.net:42891"] < pos["10.126.126.5:42891"] &&
		pos["10.126.126.5:42891"] < pos["custom-rig.home.mygo.internal:42891"]) {
		t.Errorf("EasyTier universal endpoints did not outrank *.mygo.internal: %+v", hostAdv)
	}

	// Standalone Peer B (no EasyTier MyGo) filters Host A's advertised list and
	// receives all directly dialable LAN, .local, Tailscale, and EasyTier endpoints.
	peerView := FilterRemoteEndpoints(hostAdv, FilterOptions{
		LocalIPs: map[string]bool{"192.168.1.99": true, "100.80.10.2": true, "10.126.126.2": true},
	})
	peerHas := map[string]Endpoint{}
	for _, ep := range peerView {
		peerHas[ep.Addr] = ep
	}
	for _, want := range []string{
		"192.168.1.42:42891",
		"custom-rig.local:42891",
		"custom-rig.tail12345.ts.net:42891",
		"100.80.10.9:42891",
		"custom-rig.et.net:42891",
		"10.126.126.5:42891",
	} {
		if _, ok := peerHas[want]; !ok {
			t.Errorf("standalone Peer B missing universal Channel 3 endpoint %q in %+v", want, peerView)
		}
	}
}

// startMockDNSServer runs a minimal pure-Go UDP DNS responder supporting A and PTR questions.
func startMockDNSServer(t *testing.T, records map[string][]string) (string, func()) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			reply := buildMockDNSReply(buf[:n], records)
			if len(reply) > 0 {
				_, _ = pc.WriteTo(reply, addr)
			}
		}
	}()
	return pc.LocalAddr().String(), func() { _ = pc.Close() }
}

func buildMockDNSReply(req []byte, records map[string][]string) []byte {
	if len(req) < 12 {
		return nil
	}
	name, off, ok := decodeDNSName(req, 12)
	if !ok || off+4 > len(req) {
		return nil
	}
	qtype := binary.BigEndian.Uint16(req[off : off+2])
	qend := off + 4

	var key string
	switch qtype {
	case 1:
		key = "A:" + strings.ToLower(name)
	case 12:
		key = "PTR:" + strings.ToLower(name)
	}
	vals := records[key]

	resp := make([]byte, 0, 512)
	resp = append(resp, req[:2]...)
	flags := uint16(0x8180)
	if len(vals) == 0 {
		flags = 0x8183 // NXDOMAIN
	}
	resp = binary.BigEndian.AppendUint16(resp, flags)
	resp = binary.BigEndian.AppendUint16(resp, 1) // QDCOUNT
	resp = binary.BigEndian.AppendUint16(resp, uint16(len(vals)))
	resp = binary.BigEndian.AppendUint16(resp, 0)
	resp = binary.BigEndian.AppendUint16(resp, 0)
	resp = append(resp, req[12:qend]...)

	for _, v := range vals {
		resp = append(resp, 0xc0, 0x0c) // pointer to question name
		resp = binary.BigEndian.AppendUint16(resp, qtype)
		resp = binary.BigEndian.AppendUint16(resp, 1)  // IN
		resp = binary.BigEndian.AppendUint32(resp, 60) // TTL
		switch qtype {
		case 1:
			ip := net.ParseIP(v).To4()
			if ip == nil {
				continue
			}
			resp = binary.BigEndian.AppendUint16(resp, 4)
			resp = append(resp, ip...)
		case 12:
			enc := encodeDNSName(v)
			resp = binary.BigEndian.AppendUint16(resp, uint16(len(enc)))
			resp = append(resp, enc...)
		}
	}
	return resp
}

func decodeDNSName(msg []byte, off int) (string, int, bool) {
	var labels []string
	for off < len(msg) {
		l := int(msg[off])
		off++
		if l == 0 {
			return strings.Join(labels, ".") + ".", off, true
		}
		if off+l > len(msg) {
			return "", 0, false
		}
		labels = append(labels, string(msg[off:off+l]))
		off += l
	}
	return "", 0, false
}

func encodeDNSName(name string) []byte {
	name = strings.TrimSuffix(name, ".")
	var out []byte
	for _, lbl := range strings.Split(name, ".") {
		out = append(out, byte(len(lbl)))
		out = append(out, lbl...)
	}
	out = append(out, 0)
	return out
}
