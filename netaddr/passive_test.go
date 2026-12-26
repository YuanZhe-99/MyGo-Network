package netaddr

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

// TestInterfaceFailureIsNotWithdrawal distinguishes an empty committed view from unavailable evidence.
func TestInterfaceFailureIsNotWithdrawal(t *testing.T) {
	probeMu.RLock()
	old := interfaceProviderFn
	probeMu.RUnlock()
	defer RegisterInterfaceProvider(old)
	failure := errors.New("no interface snapshot")
	RegisterInterfaceProvider(func() ([]InterfaceSnapshot, error) { return nil, failure })
	if _, err := ReadLocalEndpoints(t.Context(), "41234", nil); !errors.Is(err, failure) {
		t.Fatal(err)
	}
	RegisterInterfaceProvider(func() ([]InterfaceSnapshot, error) { return nil, nil })
	if eps, err := ReadLocalEndpoints(t.Context(), "41234", nil); err != nil || len(eps) > 0 {
		t.Fatal(eps, err)
	}
}

// TestExplicitNameSnapshot keeps verified results available without a second lookup.
func TestExplicitNameSnapshot(t *testing.T) {
	probeMu.Lock()
	old, oldMDNS, oldLookup := interfaceProviderFn, localMDNSHostnameFn, systemLookupIPFn
	var calls atomic.Int32
	ip := net.IPv4(192, 168, 1, 21)
	localMDNSHostnameFn = func(context.Context) string { return "desktop.local" }
	systemLookupIPFn = func(context.Context, string) ([]net.IP, error) { calls.Add(1); return []net.IP{ip}, nil }
	probeMu.Unlock()
	t.Cleanup(func() {
		probeMu.Lock()
		localMDNSHostnameFn, systemLookupIPFn = oldMDNS, oldLookup
		probeMu.Unlock()
		RegisterInterfaceProvider(old)
	})
	RegisterInterfaceProvider(func() ([]InterfaceSnapshot, error) {
		return []InterfaceSnapshot{{Name: "wifi", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{{IP: ip, Mask: net.CIDRMask(24, 32)}}}}, nil
	})
	ProbeLocalEndpoints(t.Context(), "12001", &bridge.Status{})
	got := DetectLocalEndpoints(t.Context(), "12002", nil)
	if calls.Load() != 1 || len(got) != 2 || got[1].Addr != "desktop.local:12002" {
		t.Fatalf("lost verified name %v, calls %d", got, calls.Load())
	}
	InvalidateLocalCache()
	if got := DetectLocalEndpoints(t.Context(), "12002", nil); len(got) != 1 {
		t.Fatalf("stale name %v", got)
	}
}

// TestNetworkScopedEndpoints keeps equal socket addresses separate across networks.
func TestNetworkScopedEndpoints(t *testing.T) {
	const host = "10.2.3.4"
	st := &bridge.Status{Networks: []bridge.NetworkStatus{{ID: "a", Connected: true, SelfIPv4: host}, {ID: "b", Connected: true, SelfIPv4: host}}}
	adv := MergeBridgeStatus(nil, "12345", st)
	got := FilterRemoteEndpoints(adv, FilterOptions{LocalIPs: map[string]bool{}})
	if len(got) != 2 || got[0].NetworkID == got[1].NetworkID {
		t.Fatalf("paths were collapsed: %v => %v", adv, got)
	}
}

// TestBridgeAdvertisementCapacity protects a scoped address when direct addresses fill the list.
func TestBridgeAdvertisementCapacity(t *testing.T) {
	var local []AdvertisedEndpoint
	for i := range maxAdvertisedEndpoints {
		local = append(local, AdvertisedEndpoint{Addr: fmt.Sprintf("10.1.1.%d:443", i+1), Kind: KindLAN})
	}
	local[0].Manual = true
	st := &bridge.Status{Networks: []bridge.NetworkStatus{{ID: "other", Connected: true, SelfIPv4: "10.1.1.1"}}}
	got := MergeBridgeStatus(local, "443", st)
	if len(got) != maxAdvertisedEndpoints || !got[0].Manual || !slices.ContainsFunc(got, func(ep AdvertisedEndpoint) bool {
		return ep.NetworkID == "other" && ep.Addr == local[0].Addr
	}) {
		t.Fatal("manual or scoped path lost at the advertisement limit")
	}
}

// TestPassiveAdvertisement verifies that reading an advertisement cannot wake helpers or DNS.
func TestPassiveAdvertisement(t *testing.T) {
	var calls, enumerations atomic.Int32
	probeMu.Lock()
	original, lookup, mdns, provider := bridgeStatusProbeFn, systemLookupIPFn, localMDNSHostnameFn, interfaceProviderFn
	bridgeStatusProbeFn = func(context.Context) (*bridge.Status, error) { calls.Add(1); return nil, net.ErrClosed }
	systemLookupIPFn = func(context.Context, string) ([]net.IP, error) { calls.Add(1); return nil, net.ErrClosed }
	localMDNSHostnameFn = func(context.Context) string { calls.Add(1); return "desktop.local" }
	probeMu.Unlock()
	t.Cleanup(func() {
		probeMu.Lock()
		bridgeStatusProbeFn, systemLookupIPFn, localMDNSHostnameFn = original, lookup, mdns
		probeMu.Unlock()
		RegisterInterfaceProvider(provider)
	})
	RegisterInterfaceProvider(func() ([]InterfaceSnapshot, error) {
		enumerations.Add(1)
		return []InterfaceSnapshot{{Name: "wifi", Flags: net.FlagUp | net.FlagBroadcast, HasHWAddr: true, Addrs: []net.IPNet{{IP: net.IPv4(192, 168, 1, 21), Mask: net.CIDRMask(24, 32)}}}}, nil
	})
	for _, port := range []string{"12001", "12002", "12001"} {
		got := DetectLocalEndpoints(t.Context(), port, nil)
		if len(got) != 1 || got[0].Addr != "192.168.1.21:"+port {
			t.Fatalf("wrong port projection: %+v", got)
		}
	}
	if calls.Load() != 0 || enumerations.Load() != 1 {
		t.Fatalf("implicit work = %d, interface reads = %d", calls.Load(), enumerations.Load())
	}
}

// TestLANDoesNotUseOverlayPTR checks that a DNS server alone cannot promote a LAN address.
func TestLANDoesNotUseOverlayPTR(t *testing.T) {
	server, stop := startMockDNSServer(t, map[string][]string{"PTR:21.1.168.192.in-addr.arpa.": {"box.et.net."}, "A:box.et.net.": {"192.168.1.21"}})
	defer stop()
	ep := Endpoint{Addr: "192.168.1.21:12001", Kind: KindLAN, Source: SourcePeerAuto}
	got := EnrichEndpointsByLocalPTR(t.Context(), []Endpoint{ep}, server)
	if len(got) != 1 || got[0] != ep {
		t.Fatalf("LAN address sent to unrelated resolver: %+v", got)
	}
}
