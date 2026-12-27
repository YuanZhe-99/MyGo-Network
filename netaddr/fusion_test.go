package netaddr

import (
	"net"
	"testing"
)

// TestDynamicFusionAdapters checks that locally chosen addresses never become remote endpoints.
func TestDynamicFusionAdapters(t *testing.T) {
	for _, name := range []string{"EasyTier MyGo", "ETMYGO0", "utun3", "tun0"} {
		iface := InterfaceSnapshot{Name: name, Flags: net.FlagUp | net.FlagPointToPoint, Addrs: []net.IPNet{
			{IP: net.ParseIP("172.28.0.1"), Mask: net.CIDRMask(30, 32)},
			{IP: net.ParseIP("fdb9:2204:2026::1"), Mask: net.CIDRMask(126, 128)},
		}}
		if got := ClassifyInterfaces([]InterfaceSnapshot{iface}, "4444", MeshProbeResult{}); len(got) != 0 || !IsOverlayOrTUNInterface(iface) {
			t.Errorf("%s advertised local adapter: %v", name, got)
		}
	}
	for _, name := range []string{"EasyTier home", "eth0"} {
		iface := InterfaceSnapshot{Name: name, Flags: net.FlagUp, Addrs: []net.IPNet{{IP: net.ParseIP("172.28.0.1"), Mask: net.CIDRMask(24, 32)}}}
		if got := ClassifyInterfaces([]InterfaceSnapshot{iface}, "4444", MeshProbeResult{}); len(got) != 1 {
			t.Errorf("removed usable address on %s", name)
		}
	}
}
