package netaddr

import (
	"context"
	"net"
	"net/netip"
	"sort"
	"strings"
)

// IsProxyTUNName reports whether a network interface name belongs to a local
// proxy TUN adapter (Clash, Mihomo, Sing-box, Surge, Hiddify, V2Ray, Xray, Karing, FlClash, etc.).
func IsProxyTUNName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, sub := range []string{
		"mihomo", "clash", "sing-box", "singbox", "surge", "tun2socks",
		"nekoray", "nekobox", "v2ray", "xray", "hiddify", "karing",
		"flclash", "shadowrocket", "proxifier",
	} {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	for _, tok := range []string{"meta", "loon", "stash"} {
		if matchAdapterToken(lower, tok) {
			return true
		}
	}
	return false
}

// IsLocalVirtualBridgeName reports whether an interface name belongs to a
// local-only container, VM/Hyper-V host-only switch (including localized
// Windows Hyper-V switch names), WSL, Sandbox, Waydroid, macOS bridgeN/peer
// link, or Windows pseudo/debug/tunnel adapter.
func IsLocalVirtualBridgeName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if isDockerBridgeName(lower) || isMacOSVMBridge(lower) {
		return true
	}
	for _, sub := range []string{
		"docker", "veth", "virbr", "podman", "flannel", "calico",
		"lxcbr", "lxdbr", "waydroid",
		"vethernet (", "vethernet (default switch)", "vethernet (wsl",
		"vswitch (", "hyper-v", "default switch", "默认交换机",
		"wsl", "sandbox", "multipass", "lima", "orbstack", "colima", "parallels",
		"isatap", "teredo", "6to4", "iphttps", "ip-https", "wan miniport", "kdnic", "kernel debug", "bluetooth", "蓝牙",
		"vmware", "vmnet", "virtualbox", "vboxnet",
		"npcap loopback", "vmenet",
	} {
		if strings.Contains(lower, sub) {
			return true
		}
	}
	for _, prefix := range []string{"cni", "awdl", "llw", "anpi", "ap1", "wsl", "vethernet"} {
		if matchAdapterToken(lower, prefix) {
			return true
		}
	}
	return false
}

// IsCellularInterfaceName reports whether an interface name belongs to a
// mobile carrier cellular radio (rmnet, v4-rmnet, ccmni, pdp_ip, clat, wwan)
// whose CGNAT/private addresses must not be advertised as LAN/mesh or probed as MagicDNS.
func IsCellularInterfaceName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	for _, prefix := range []string{"rmnet", "v4-rmnet", "ccmni", "pdp_ip", "clat", "wwan"} {
		if strings.HasPrefix(lower, prefix) || matchAdapterToken(lower, prefix) {
			return true
		}
	}
	return false
}

// isCellularInterface reports whether iface is explicitly flagged cellular or matches a cellular adapter name.
func isCellularInterface(iface InterfaceSnapshot, lower string) bool {
	return iface.Cellular || IsCellularInterfaceName(lower)
}

// ClassifyInterfaces filters out proxy TUN adapters, Fake-IP/sentinel/reserved
// ranges, cellular carrier interfaces, tiny P2P proxy subnets, and local
// VM/container bridges while ranking valid LAN, verified mDNS, Tailscale,
// EasyTier, mesh, and WAN endpoints.
func ClassifyInterfaces(ifaces []InterfaceSnapshot, port string, mesh MeshProbeResult) []AdvertisedEndpoint {
	type bucketItem struct {
		ep       AdvertisedEndpoint
		isDomain bool
	}
	var items []bucketItem
	seen := map[string]int{}
	add := func(ep AdvertisedEndpoint, isDomain bool) {
		norm := NormalizeAddress(ep.Addr, "")
		if norm == "" || IsBareOverlayZone(norm) || (!ep.Manual && IsInvalidProxyOrReservedAddress(norm)) {
			return
		}
		ep.Addr = norm
		key := strings.ToLower(norm)
		if idx, ok := seen[key]; ok {
			prev := items[idx].ep
			if endpointAdvertiseRank(ep, isDomain) < endpointAdvertiseRank(prev, items[idx].isDomain) {
				items[idx] = bucketItem{ep: ep, isDomain: isDomain}
			}
			return
		}
		seen[key] = len(items)
		items = append(items, bucketItem{ep: ep, isDomain: isDomain})
	}

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		lower := strings.ToLower(strings.TrimSpace(iface.Name))
		if isFusionDevice(lower) || IsProxyTUNName(lower) || IsLocalVirtualBridgeName(lower) || isCellularInterface(iface, lower) {
			continue
		}
		for _, ipNet := range iface.Addrs {
			ip := ipNet.IP
			if ip == nil || ip.IsLoopback() || IsInvalidProxyOrReservedIP(ip) {
				continue
			}
			if v4 := ip.To4(); v4 != nil {
				ip = v4
			} else if _, known := knownMeshKindFromName(lower); !known && (!ip.IsPrivate() || isPointToPointTUN(iface, lower)) {
				continue
			}
			ipStr := ip.String()
			var kind string
			switch {
			case mesh.TailscaleIPs[ipStr]:
				kind = KindTailscale
			case mesh.EasyTierIPs[ipStr]:
				kind = KindEasyTier
			default:
				if mk, ok := knownMeshKindFromName(lower); ok {
					kind = mk
				} else if IsCGNATIP(ip) {
					kind = KindMesh
				} else if isPointToPointTUN(iface, lower) {
					ones, bits := ipNet.Mask.Size()
					if bits == 32 && ones >= 30 {
						continue
					}
					if bits == 32 && ones >= 28 && ip[0] == 172 && ip[1] == 19 {
						continue
					}
					kind = KindMesh
				} else if ip.IsPrivate() {
					kind = KindLAN
				} else {
					kind = KindWAN
				}
			}
			add(AdvertisedEndpoint{
				Addr: net.JoinHostPort(ipStr, port),
				Kind: kind,
			}, false)
		}
	}

	if h := cleanHostDomain(mesh.MDNSHostname); h != "" {
		add(AdvertisedEndpoint{Addr: net.JoinHostPort(h, port), Kind: KindMDNS}, true)
	}
	for _, d := range mesh.TailscaleDomains {
		if h := cleanHostDomain(d); h != "" {
			add(AdvertisedEndpoint{Addr: net.JoinHostPort(h, port), Kind: KindTailscale}, true)
		}
	}
	for _, d := range mesh.EasyTierDomains {
		if h := cleanHostDomain(d); h != "" && !isBareScopedMyGoZone(h) {
			add(AdvertisedEndpoint{Addr: net.JoinHostPort(h, port), Kind: KindEasyTier}, true)
		}
	}

	sort.SliceStable(items, func(i, j int) bool {
		ri := endpointAdvertiseRank(items[i].ep, items[i].isDomain)
		rj := endpointAdvertiseRank(items[j].ep, items[j].isDomain)
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(items[i].ep.Addr) < strings.ToLower(items[j].ep.Addr)
	})
	if len(items) > maxAdvertisedEndpoints {
		items = items[:maxAdvertisedEndpoints]
	}
	out := make([]AdvertisedEndpoint, len(items))
	for i, it := range items {
		out[i] = it.ep
	}
	return out
}

// InterfaceSnapshots returns active OS network interface snapshots from any
// registered platform provider (such as Android ConnectivityManager snapshots
// on Android 11+) or the standard net.Interfaces fallback.
func InterfaceSnapshots() ([]InterfaceSnapshot, error) {
	return currentInterfaceSnapshots()
}

// currentInterfaceSnapshots returns snapshots from any registered platform
// provider (e.g. Android ConnectivityManager) or the OS net.Interfaces fallback.
func currentInterfaceSnapshots() ([]InterfaceSnapshot, error) {
	probeMu.RLock()
	prov := interfaceProviderFn
	snapFn := localInterfacesSnapFn
	probeMu.RUnlock()
	if prov != nil {
		return prov()
	}
	return snapFn()
}

// snapshotOSInterfaces reads active OS interfaces via net.Interfaces.
func snapshotOSInterfaces() ([]InterfaceSnapshot, error) {
	ifaces, err := net.Interfaces()
	if err != nil {
		return nil, err
	}
	out := make([]InterfaceSnapshot, 0, len(ifaces))
	for _, iface := range ifaces {
		rawAddrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		var nets []net.IPNet
		for _, a := range rawAddrs {
			if ipNet, ok := a.(*net.IPNet); ok && ipNet != nil && ipNet.IP != nil {
				nets = append(nets, *ipNet)
			}
		}
		out = append(out, InterfaceSnapshot{
			Index:     iface.Index,
			Name:      iface.Name,
			Flags:     iface.Flags,
			HasHWAddr: len(iface.HardwareAddr) > 0,
			Addrs:     nets,
		})
	}
	return out, nil
}

// localNonLoopbackIPSet returns all non-loopback IPs bound on this host's active interfaces.
func localNonLoopbackIPSet() map[string]bool {
	ifaces, err := cachedInterfaces(context.Background())
	if err != nil {
		return nil
	}
	out := map[string]bool{}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		for _, n := range iface.Addrs {
			if n.IP == nil || n.IP.IsLoopback() || n.IP.IsUnspecified() {
				continue
			}
			if v4 := n.IP.To4(); v4 != nil {
				out[v4.String()] = true
			} else {
				out[n.IP.String()] = true
			}
		}
	}
	return out
}

// isAdapterSep reports whether b is a token boundary delimiter in adapter names.
func isAdapterSep(b byte) bool {
	return b == ' ' || b == '-' || b == '_' || b == '(' || b == ')' || b == '.'
}

// matchAdapterToken matches an isolated adapter name token delimited by punctuation or digits.
func matchAdapterToken(lower, tok string) bool {
	if tok == "" || len(lower) < len(tok) {
		return false
	}
	for start := 0; start <= len(lower)-len(tok); {
		idx := strings.Index(lower[start:], tok)
		if idx < 0 {
			return false
		}
		pos := start + idx
		leftOK := pos == 0 || isAdapterSep(lower[pos-1])
		end := pos + len(tok)
		rightOK := end == len(lower) || isAdapterSep(lower[end]) || (lower[end] >= '0' && lower[end] <= '9')
		if leftOK && rightOK {
			return true
		}
		start = pos + 1
	}
	return false
}

// isDockerBridgeName reports whether lower is a Docker auto-generated br-<hex> bridge.
func isDockerBridgeName(lower string) bool {
	if !strings.HasPrefix(lower, "br-") || len(lower) < 15 {
		return false
	}
	hexPart := lower[3:]
	for i := 0; i < len(hexPart); i++ {
		c := hexPart[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// isMacOSVMBridge reports whether lower is a macOS bridge<N> VM/sharing interface.
func isMacOSVMBridge(lower string) bool {
	if !strings.HasPrefix(lower, "bridge") || len(lower) <= len("bridge") {
		return false
	}
	for i := len("bridge"); i < len(lower); i++ {
		if lower[i] < '0' || lower[i] > '9' {
			return false
		}
	}
	return true
}

// isFusionDevice recognizes the desktop dispatcher's local adapters independently of the chosen IP.
func isFusionDevice(lower string) bool {
	return lower == "easytier mygo" || lower == "etmygo0"
}

// knownMeshKindFromName identifies known mesh VPN adapter names.
func knownMeshKindFromName(lower string) (string, bool) {
	if strings.Contains(lower, "tailscale") {
		return KindTailscale, true
	}
	if strings.Contains(lower, "easytier") || strings.HasPrefix(lower, "et_") || strings.HasPrefix(lower, "et-") {
		return KindEasyTier, true
	}
	if strings.Contains(lower, "wireguard") || strings.Contains(lower, "zerotier") || strings.Contains(lower, "netbird") ||
		lower == "wt0" || matchAdapterToken(lower, "wg") || strings.HasPrefix(lower, "zt") {
		return KindMesh, true
	}
	return "", false
}

// IsOverlayOrTUNInterface reports whether iface belongs to a known mesh/VPN
// overlay adapter (Tailscale, EasyTier, WireGuard, ZeroTier, NetBird) or a
// point-to-point OS TUN device that should not be treated as a physical LAN NIC.
func IsOverlayOrTUNInterface(iface InterfaceSnapshot) bool {
	lower := strings.ToLower(strings.TrimSpace(iface.Name))
	if isFusionDevice(lower) {
		return true
	}
	if _, ok := knownMeshKindFromName(lower); ok {
		return true
	}
	return isPointToPointTUN(iface, lower)
}

// isPointToPointTUN reports whether iface looks like an OS point-to-point TUN device.
func isPointToPointTUN(iface InterfaceSnapshot, lower string) bool {
	if iface.Flags&net.FlagPointToPoint != 0 && iface.Flags&net.FlagBroadcast == 0 && !iface.HasHWAddr {
		return true
	}
	return strings.HasPrefix(lower, "utun") || strings.HasPrefix(lower, "tun") || strings.Contains(lower, "wintun")
}

// hasFusionTUNInterface checks active interfaces for a Fusion address.
func hasFusionTUNInterface(ifaces []InterfaceSnapshot) bool {
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		lower := strings.ToLower(strings.TrimSpace(iface.Name))
		if IsProxyTUNName(lower) || IsLocalVirtualBridgeName(lower) || isCellularInterface(iface, lower) {
			continue
		}
		for _, ipNet := range iface.Addrs {
			if ipNet.IP == nil {
				continue
			}
			addr, ok := netip.AddrFromSlice(ipNet.IP)
			if !ok {
				continue
			}
			unmapped := addr.Unmap()
			if unmapped == easyTierFusionTUNIPv4 || easyTierFusionIPv6Prefix.Contains(unmapped) {
				return true
			}
		}
	}
	return false
}
