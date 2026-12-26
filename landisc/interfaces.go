package landisc

import (
	"net"
	"sort"
	"strconv"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

// IsValidLANIPv4 reports whether ip is a valid LAN IPv4 address eligible for
// mDNS advertisement or peer acceptance, rejecting nil, IPv6, unspecified,
// multicast, link-local (169.254.0.0/16), Fake-IP (198.18.0.0/15), CGNAT /
// Tailscale (100.64.0.0/10), EasyTier Fusion sentinels (100.100.100.x, 127.0.0.153),
// reserved/public WAN ranges, and loopback (unless allowLoopback is true).
func IsValidLANIPv4(ip net.IP, allowLoopback bool) bool {
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if netaddr.IsInvalidProxyOrReservedIP(v4) || netaddr.IsCGNATIP(v4) {
		return false
	}
	if v4.IsLoopback() {
		return allowLoopback
	}
	return v4.IsPrivate()
}

// IsValidLANIPv6 admits native unicast addresses, excluding reserved and scoped endpoints.
func IsValidLANIPv6(ip net.IP, allowLoopback bool) bool {
	if ip.To4() != nil || ip.To16() == nil || netaddr.IsInvalidProxyOrReservedIP(ip) {
		return false
	}
	return ip.IsPrivate() || ip[0]&0xe0 == 0x20 || allowLoopback && ip.IsLoopback()
}

// validLANIP applies both families' endpoint rules.
func validLANIP(ip net.IP, loop bool) bool {
	return IsValidLANIPv4(ip, loop) || IsValidLANIPv6(ip, loop)
}

// FilterLANInterfaces filters OS or Android ConnectivityManager interface snapshots
// via netaddr rules, returning only proxy-clean physical LAN addresses
// (excluding loopback unless allowLoopback is true, proxy TUNs, virtual Hyper-V /
// WSL / Docker / VMware bridges, cellular rmnet/ccmni adapters, mesh/point-to-point
// overlay TUNs, Fake-IPs, CGNAT/Tailscale, Fusion sentinels, and link-local IPs).
func FilterLANInterfaces(ifaces []netaddr.InterfaceSnapshot, allowLoopback bool) []LANInterface {
	var out []LANInterface
	seen := map[string]bool{}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		isLoop := iface.Flags&net.FlagLoopback != 0
		if isLoop && !allowLoopback {
			continue
		}
		if !isLoop {
			if iface.Cellular ||
				netaddr.IsCellularInterfaceName(iface.Name) ||
				netaddr.IsProxyTUNName(iface.Name) ||
				netaddr.IsLocalVirtualBridgeName(iface.Name) ||
				netaddr.IsOverlayOrTUNInterface(iface) {
				continue
			}
		}
		for _, ipNet := range iface.Addrs {
			ip := ipNet.IP
			if !validLANIP(ip, allowLoopback) {
				continue
			}
			if v4 := ip.To4(); v4 != nil {
				ip = v4
			}
			key := iface.Name + "/" + ip.String()
			if seen[key] {
				continue
			}
			seen[key] = true
			mask := ipNet.Mask
			if len(mask) > len(ip) {
				mask = mask[len(mask)-len(ip):]
			}
			out = append(out, LANInterface{Index: iface.Index, Name: iface.Name, IP: append(net.IP(nil), ip...), Mask: append(net.IPMask(nil), mask...)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].IP.Equal(out[j].IP) {
			return out[i].Name < out[j].Name
		}
		return out[i].IP.String() < out[j].IP.String()
	})
	return out
}

// lanInterfaces resolves indices once per snapshot, including after a device rename.
func (s *Service) lanInterfaces() []LANInterface {
	read := s.cfg.InterfaceSnapshots
	if read == nil {
		if s.cfg.AllowLoopback && s.mcastAddr.IP.IsLoopback() {
			ip := s.mcastAddr.IP
			bits := 128
			if ip.To4() != nil {
				ip = ip.To4()
				bits = 32
			}
			return []LANInterface{{Name: "lo", IP: ip, Mask: net.CIDRMask(bits, bits)}}
		}
		read = netaddr.InterfaceSnapshots
	}
	snaps, err := read()
	if err != nil {
		return nil
	}
	links := FilterLANInterfaces(snaps, s.cfg.AllowLoopback)
	if !s.mcastAddr.IP.IsMulticast() || allIndexed(links) {
		return links
	}
	interfaces, _ := net.Interfaces()
	byName := map[string][]net.Interface{}
	var loopIndex int
	for _, iface := range interfaces {
		byName[iface.Name] = append(byName[iface.Name], iface)
		if iface.Flags&net.FlagLoopback != 0 {
			loopIndex = iface.Index
		}
	}
	resolved := links[:0]
	for _, link := range links {
		if link.Index > 0 {
			resolved = append(resolved, link)
			continue
		}
		matches := byName[link.Name]
		switch {
		case len(matches) == 1:
			link.Index = matches[0].Index
		case len(matches) > 1:
			link.Index = addressIndex(matches, link.IP)
			if link.Index == 0 {
				continue
			}
		case link.IP.IsLoopback():
			link.Index = loopIndex
		}
		resolved = append(resolved, link)
	}
	return resolved
}

// allIndexed avoids a second system enumeration for authoritative snapshots.
func allIndexed(links []LANInterface) bool {
	for _, l := range links {
		if l.Index <= 0 {
			return false
		}
	}
	return true
}

// addressIndex disambiguates repeated adapter names only when one owns this address.
func addressIndex(matches []net.Interface, ip net.IP) int {
	index := 0
	for _, iface := range matches {
		addrs, err := iface.Addrs()
		if err != nil {
			continue
		}
		for _, addr := range addrs {
			if n, ok := addr.(*net.IPNet); ok && n.IP.Equal(ip) {
				if index != 0 && index != iface.Index {
					return 0
				}
				index = iface.Index
			}
		}
	}
	return index
}

// scope identifies the link independently of its address families.
func (l LANInterface) scope() string {
	if l.Index > 0 {
		return "#" + strconv.Itoa(l.Index)
	}
	return ":" + l.Name
}

// linkIPs limits advertised records to the outgoing interface.
func linkIPs(links []LANInterface, local LANInterface) []net.IP {
	var ips []net.IP
	for _, link := range links {
		if link.scope() == local.scope() {
			ips = append(ips, link.IP)
		}
	}
	return ips
}

// onLink checks advertised addresses against the receiving link's available prefixes.
func onLink(ip net.IP, links []LANInterface) bool {
	if len(links) == 0 {
		return true
	}
	for _, l := range links {
		if (ip.To4() == nil) != (l.IP.To4() == nil) {
			continue
		}
		if len(l.Mask) == 0 || l.IP.Equal(ip) || (&net.IPNet{IP: l.IP, Mask: l.Mask}).Contains(ip) {
			return true
		}
	}
	return false
}

// selectPeerIPs prefers local addresses and uses the source only for absent records.
func selectPeerIPs(rawAs []net.IP, srcIP net.IP, localIfaces []LANInterface, allowLoopback bool) []net.IP {
	if len(rawAs) == 0 {
		rawAs = []net.IP{srcIP}
	}

	seen := map[string]bool{}
	var valid []net.IP
	for _, raw := range rawAs {
		if !validLANIP(raw, allowLoopback) || !onLink(raw, localIfaces) {
			continue
		}
		k := raw.String()
		if seen[k] {
			continue
		}
		seen[k] = true
		if v4 := raw.To4(); v4 != nil {
			raw = v4
		}
		valid = append(valid, append(net.IP(nil), raw...))
	}
	if len(valid) == 0 {
		return nil
	}
	srcV4 := srcIP.To4()
	sort.SliceStable(valid, func(i, j int) bool {
		if (valid[i].To4() == nil) != (valid[j].To4() == nil) {
			return valid[i].To4() != nil
		}
		if valid[i].To4() == nil || srcV4 == nil {
			return valid[i].String() < valid[j].String()
		}
		ri := ipAffinityRank(valid[i], srcV4, localIfaces)
		rj := ipAffinityRank(valid[j], srcV4, localIfaces)
		return ri < rj
	})
	return valid
}

// ipAffinityRank ranks candidate peer IPv4s relative to packet source IP srcV4:
// 0 = exact match to srcV4, 1 = same local interface subnet as srcV4,
// 2 = same /24 prefix as srcV4, 3 = other valid LAN IPv4.
func ipAffinityRank(cand, srcV4 net.IP, localIfaces []LANInterface) int {
	if cand.Equal(srcV4) {
		return 0
	}
	for _, lif := range localIfaces {
		if len(lif.Mask) == 4 && len(lif.IP) == 4 {
			netMask := net.IPNet{IP: lif.IP.Mask(lif.Mask), Mask: lif.Mask}
			if netMask.Contains(srcV4) && netMask.Contains(cand) {
				return 1
			}
		}
	}
	if cand[0] == srcV4[0] && cand[1] == srcV4[1] && cand[2] == srcV4[2] {
		return 2
	}
	return 3
}
