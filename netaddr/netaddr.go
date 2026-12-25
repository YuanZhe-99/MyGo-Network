// Package netaddr normalizes, classifies, filters, and enriches local and
// remote peer network endpoints across LAN, verified mDNS (.local), Tailscale,
// EasyTier, and generic mesh networks while excluding proxy TUNs, Fake-IPs,
// container/VM bridges, and Easytier-MyGo internal Fusion sentinels.
package netaddr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

const (
	// TailscaleQuad100Addr is Tailscale's device-local MagicDNS resolver.
	TailscaleQuad100Addr = "100.100.100.100:53"
	// EasyTierMagicDNSAddr is EasyTier's default device-local MagicDNS resolver.
	EasyTierMagicDNSAddr = "100.100.100.101:53"
	// EasyTierMyGoFusionDNSAddr is EasyTier MyGo's unified Fusion virtual DNS resolver.
	EasyTierMyGoFusionDNSAddr = "100.100.100.53:53"
	// EasyTierMyGoLocalDNSAddr is EasyTier MyGo's desktop local DNS resolver.
	EasyTierMyGoLocalDNSAddr = "127.0.0.153:53"

	// KindManual identifies an explicitly configured hostname or IP endpoint.
	KindManual = "manual"
	// KindLAN identifies an RFC 1918 / ULA private LAN endpoint.
	KindLAN = "lan"
	// KindMDNS identifies a locally verified <host>.local mDNS endpoint.
	KindMDNS = "mdns"
	// KindTailscale identifies a Tailscale IP or *.ts.net MagicDNS endpoint.
	KindTailscale = "tailscale"
	// KindEasyTier identifies an EasyTier IP or *.et.net / scoped overlay endpoint.
	KindEasyTier = "easytier"
	// KindMesh identifies a generic overlay/VPN mesh endpoint (e.g. WireGuard, ZeroTier).
	KindMesh = "mesh"
	// KindWAN identifies a public routable IP endpoint.
	KindWAN = "wan"

	// SourceLocalManual denotes a Tier 1 local manual override configured on the caller.
	SourceLocalManual = "local_manual"
	// SourcePeerManual denotes a Tier 2 manual address advertised by the remote peer.
	SourcePeerManual = "peer_manual"
	// SourcePeerAuto denotes a Tier 3 auto-discovered endpoint advertised by the remote peer.
	SourcePeerAuto = "peer_auto"
	// SourceLANDiscovery denotes a Tier 3 endpoint learned from local broadcast/mDNS discovery.
	SourceLANDiscovery = "lan_discovery"
	// SourceLocalPTR denotes a Tier 3 domain enriched via local MagicDNS reverse PTR + forward check.
	SourceLocalPTR = "local_ptr"
	// SourceBridge denotes an authoritative overlay endpoint learned from Easytier-MyGo's bridge.
	SourceBridge = "bridge"

	maxAdvertisedEndpoints = 16
	maxPeerEndpoints       = 24
	localEndpointCacheTTL  = 2 * time.Minute
	directDNSQueryTimeout  = 550 * time.Millisecond
	directDNSDialTimeout   = 500 * time.Millisecond
	autoBridgeProbeTimeout = 250 * time.Millisecond
)

// easyTierFusionIPv6Prefix is Easytier-MyGo's internal Fusion TUN IPv6 ULA
// prefix (fd4d:7947:6f00::/48) that must never be advertised or accepted as a peer IP.
var easyTierFusionIPv6Prefix = netip.MustParsePrefix("fd4d:7947:6f00::/48")

// easyTierFusionTUNIPv4 is Easytier-MyGo's fixed Fusion TUN host IPv4 address.
var easyTierFusionTUNIPv4 = netip.MustParseAddr("100.100.100.2")

// easyTierSentinels lists Easytier-MyGo internal Fusion TUN, gateway, and DNS
// sentinel addresses that must never be advertised or accepted as peer endpoints.
var easyTierSentinels = map[netip.Addr]struct{}{
	netip.MustParseAddr("100.100.100.1"):   {},
	netip.MustParseAddr("100.100.100.2"):   {},
	netip.MustParseAddr("100.100.100.53"):  {},
	netip.MustParseAddr("100.100.100.100"): {},
	netip.MustParseAddr("100.100.100.101"): {},
	netip.MustParseAddr("169.254.53.53"):   {},
	netip.MustParseAddr("127.0.0.153"):     {},
}

// InterfaceSnapshot is an immutable snapshot of one OS network interface used
// for deterministic cross-platform filtering, Android ConnectivityManager injection,
// and table-driven tests.
type InterfaceSnapshot struct {
	Name      string
	Flags     net.Flags
	HasHWAddr bool
	Cellular  bool
	Addrs     []net.IPNet
}

// AdvertisedEndpoint describes one connectable host:port advertised by a node.
type AdvertisedEndpoint struct {
	Addr      string `json:"addr"`
	Kind      string `json:"kind"`
	Manual    bool   `json:"manual,omitempty"`
	NetworkID string `json:"network_id,omitempty"`
}

// Endpoint describes one normalized remote peer endpoint with provenance and probe metadata.
type Endpoint struct {
	Addr           string `json:"addr"`
	Kind           string `json:"kind,omitempty"`
	Source         string `json:"source,omitempty"`
	NetworkID      string `json:"network_id,omitempty"`
	Reachable      bool   `json:"reachable,omitempty"`
	RTTMs          int    `json:"rtt_ms,omitempty"`
	LastVerifiedAt int64  `json:"last_verified_at,omitempty"`
}

// MeshProbeResult carries verified local overlay and mDNS domain discoveries.
type MeshProbeResult struct {
	TailscaleIPs     map[string]bool
	EasyTierIPs      map[string]bool
	TailscaleDomains []string
	EasyTierDomains  []string
	MDNSHostname     string
}

// FilterOptions controls FilterRemoteEndpoints behavior.
// Notes: AllowLoopback defaults to false; a remote 127.0.0.1 socket source must
// never be treated as proof of same-host without explicit opt-in.
type FilterOptions struct {
	AllowLoopback bool
	LocalIPs      map[string]bool
	DefaultPort   string
}

var (
	probeMu               sync.RWMutex
	tailscaleDNSServer    = TailscaleQuad100Addr
	easyTierDNSServer     = EasyTierMagicDNSAddr
	fusionDNSServers      = []string{EasyTierMyGoFusionDNSAddr, EasyTierMyGoLocalDNSAddr}
	dnsOverrideActive     bool
	systemLookupIPFn      = defaultSystemLookupIP
	tailscaleCLIProbeFn   = probeTailscaleCLI
	easyTierCLIProbeFn    = probeEasyTierCLI
	localMDNSHostnameFn   = detectLocalMDNSHostname
	localHostLabelFn      = defaultLocalHostLabel
	bridgeStatusProbeFn   = defaultBridgeStatusProbe
	interfaceProviderFn   func() ([]InterfaceSnapshot, error)
	localInterfacesSnapFn = snapshotOSInterfaces

	localCacheMu        sync.Mutex
	localCacheKey       string
	localCacheAt        time.Time
	localCacheEndpoints []AdvertisedEndpoint
)

// RegisterInterfaceProvider registers a platform interface snapshot provider
// (used by androidbridge on Android 11+ where Go's net.Interfaces is restricted).
// Side effects: invalidates the cached local endpoint snapshot.
func RegisterInterfaceProvider(fn func() ([]InterfaceSnapshot, error)) {
	probeMu.Lock()
	interfaceProviderFn = fn
	probeMu.Unlock()
	InvalidateLocalCache()
}

// InvalidateLocalCache clears the cached local interface and domain discovery snapshot.
func InvalidateLocalCache() {
	localCacheMu.Lock()
	localCacheKey = ""
	localCacheAt = time.Time{}
	localCacheEndpoints = nil
	localCacheMu.Unlock()
}

// IsFakeIP reports whether ip falls within RFC 2544 benchmark space
// (198.18.0.0/15), commonly allocated to local proxy TUN adapters and Fake-IP DNS pools.
func IsFakeIP(ip net.IP) bool {
	v4 := ip.To4()
	return v4 != nil && v4[0] == 198 && (v4[1] == 18 || v4[1] == 19)
}

// IsCGNATIP reports whether ip falls within RFC 6598 shared address space (100.64.0.0/10).
func IsCGNATIP(ip net.IP) bool {
	v4 := ip.To4()
	return v4 != nil && v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127
}

// IsMagicDNSServiceIP reports whether ip is a device-local overlay DNS service
// address (Tailscale 100.100.100.100 or EasyTier 100.100.100.101).
func IsMagicDNSServiceIP(ip net.IP) bool {
	v4 := ip.To4()
	return v4 != nil && v4[0] == 100 && v4[1] == 100 && v4[2] == 100 && (v4[3] == 100 || v4[3] == 101)
}

// IsEasyTierSentinelIP reports whether ip is one of Easytier-MyGo's internal
// Fusion TUN, gateway, or DNS sentinel addresses (100.100.100.1, 100.100.100.2,
// 100.100.100.53, 100.100.100.100, 100.100.100.101, 169.254.53.53, 127.0.0.153,
// or any address in fd4d:7947:6f00::/48).
func IsEasyTierSentinelIP(ip net.IP) bool {
	if ip == nil {
		return false
	}
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return false
	}
	unmapped := addr.Unmap()
	if easyTierFusionIPv6Prefix.Contains(unmapped) {
		return true
	}
	_, found := easyTierSentinels[unmapped]
	return found
}

// IsInvalidProxyOrReservedIP reports whether ip is non-routable, proxy Fake-IP,
// an Easytier-MyGo internal sentinel, link-local, documentation, or reserved space
// that must never be auto-advertised or stored as an automatic peer IP.
// Notes: ordinary loopback (127.0.0.1, ::1) is checked separately via ip.IsLoopback()
// except for Easytier-MyGo's sentinel 127.0.0.153 which is always rejected here.
func IsInvalidProxyOrReservedIP(ip net.IP) bool {
	if ip == nil || ip.IsUnspecified() || ip.IsMulticast() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() {
		return true
	}
	if IsEasyTierSentinelIP(ip) {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		if IsFakeIP(v4) || IsMagicDNSServiceIP(v4) {
			return true
		}
		if v4[0] == 0 || v4[0] >= 240 {
			return true
		}
		if v4[0] == 192 && v4[1] == 0 && (v4[2] == 0 || v4[2] == 2) {
			return true
		}
		if v4[0] == 198 && v4[1] == 51 && v4[2] == 100 {
			return true
		}
		if v4[0] == 203 && v4[1] == 0 && v4[2] == 113 {
			return true
		}
		return false
	}
	v6 := ip.To16()
	if v6 == nil {
		return true
	}
	// 2001:db8::/32 (documentation)
	if v6[0] == 0x20 && v6[1] == 0x01 && v6[2] == 0x0d && v6[3] == 0xb8 {
		return true
	}
	// 100::/64 (discard-only)
	if v6[0] == 0x01 && v6[1] == 0x00 && v6[2] == 0 && v6[3] == 0 && v6[4] == 0 && v6[5] == 0 && v6[6] == 0 && v6[7] == 0 {
		return true
	}
	// 64:ff9b::/96 (NAT64 well-known prefix)
	if v6[0] == 0x00 && v6[1] == 0x64 && v6[2] == 0xff && v6[3] == 0x9b &&
		v6[4] == 0 && v6[5] == 0 && v6[6] == 0 && v6[7] == 0 && v6[8] == 0 && v6[9] == 0 && v6[10] == 0 && v6[11] == 0 {
		return true
	}
	// 2001::/32 (Teredo) and 2002::/16 (6to4)
	if v6[0] == 0x20 && v6[1] == 0x01 && v6[2] == 0x00 && v6[3] == 0x00 {
		return true
	}
	if v6[0] == 0x20 && v6[1] == 0x02 {
		return true
	}
	return false
}

// NormalizeAddress cleans raw into a canonical host:port (or [ipv6]:port),
// stripping optional http(s):// scheme and path, rejecting wildcard bind hosts
// and whitespace/control characters, and appending defaultPort when no port is given.
// Inputs: raw address string; defaultPort is optional (when empty, bare hosts without port return "").
// Returns: normalized host:port, or "" when invalid.
func NormalizeAddress(raw, defaultPort string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	ls := strings.ToLower(s)
	if strings.HasPrefix(ls, "https://") {
		s = s[8:]
	} else if strings.HasPrefix(ls, "http://") {
		s = s[7:]
	}
	if slash := strings.IndexByte(s, '/'); slash >= 0 {
		s = s[:slash]
	}
	s = strings.TrimSpace(s)
	if s == "" || len(s) > 255 {
		return ""
	}
	for _, r := range s {
		if unicode.IsSpace(r) || unicode.IsControl(r) {
			return ""
		}
	}
	var host, port string
	if h, p, err := net.SplitHostPort(s); err == nil {
		host, port = strings.TrimSpace(h), strings.TrimSpace(p)
	} else {
		trimmed := strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
		if strings.Contains(trimmed, ":") && net.ParseIP(trimmed) == nil {
			return ""
		}
		if strings.TrimSpace(defaultPort) == "" {
			return ""
		}
		host, port = trimmed, strings.TrimSpace(defaultPort)
	}
	if host == "" || host == "*" || host == "0.0.0.0" || host == "::" {
		return ""
	}
	pn, err := strconv.Atoi(port)
	if err != nil || pn < 1 || pn > 65535 {
		return ""
	}
	return net.JoinHostPort(host, strconv.Itoa(pn))
}

// IsHostname reports whether addr's host portion is a DNS/mDNS hostname rather than an IP literal.
func IsHostname(addr string) bool {
	norm := NormalizeAddress(addr, "1")
	if norm == "" {
		return false
	}
	host, _, err := net.SplitHostPort(norm)
	if err != nil || host == "" {
		return false
	}
	return parseIPAllowZone(host) == nil
}

// IsBareOverlayZone reports whether host (or the host portion of host:port) is
// a bare overlay DNS zone suffix rather than a concrete host FQDN:
//   - "et.net" (valid EasyTier host FQDNs have >= 3 labels: <host>.et.net)
//   - "ts.net" or "<tailnet>.ts.net" (valid Tailscale MagicDNS host FQDNs have >= 4 labels: <host>.<tailnet>.ts.net)
//   - "mygo.internal" (valid MyGo DNS hostnames have >= 3 labels; network-scoped hosts have >= 4 labels: <host>.<net>.mygo.internal)
//   - "local" (valid mDNS hostnames have >= 2 labels: <host>.local)
func IsBareOverlayZone(host string) bool {
	s := strings.TrimSpace(host)
	if s == "" {
		return false
	}
	if h, _, err := net.SplitHostPort(s); err == nil {
		s = h
	}
	s = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]"))
	s = strings.ToLower(strings.Trim(s, "."))
	if s == "" || parseIPAllowZone(s) != nil {
		return false
	}
	labels := strings.Split(s, ".")
	switch {
	case s == "local":
		return true
	case s == "et.net":
		return true
	case s == "ts.net" || (strings.HasSuffix(s, ".ts.net") && len(labels) < 4):
		return true
	case s == "mygo.internal":
		return true
	default:
		return false
	}
}

// IsLoopbackAddress reports whether addr targets localhost or a loopback IP literal.
func IsLoopbackAddress(addr string) bool {
	norm := NormalizeAddress(addr, "1")
	if norm == "" {
		return false
	}
	host, _, err := net.SplitHostPort(norm)
	if err != nil || host == "" {
		return false
	}
	lh := strings.ToLower(strings.TrimSuffix(host, "."))
	if lh == "localhost" || strings.HasSuffix(lh, ".localhost") {
		return true
	}
	if ip := parseIPAllowZone(host); ip != nil && ip.IsLoopback() {
		return true
	}
	return false
}

// IsInvalidProxyOrReservedAddress reports whether addr's host is a literal IP
// in a proxy Fake-IP, Easytier-MyGo sentinel, link-local, or reserved range.
func IsInvalidProxyOrReservedAddress(addr string) bool {
	norm := NormalizeAddress(addr, "1")
	if norm == "" {
		return true
	}
	host, _, err := net.SplitHostPort(norm)
	if err != nil || host == "" {
		return true
	}
	if ip := parseIPAllowZone(host); ip != nil {
		return IsInvalidProxyOrReservedIP(ip)
	}
	return false
}

// InferEndpointKind classifies addr into one of the Kind* constants based on
// its hostname suffix or IP address space.
func InferEndpointKind(addr string) string {
	norm := NormalizeAddress(addr, "1")
	if norm == "" {
		return KindManual
	}
	host, _, err := net.SplitHostPort(norm)
	if err != nil || host == "" {
		return KindManual
	}
	lh := strings.ToLower(strings.TrimSuffix(host, "."))
	switch {
	case strings.HasSuffix(lh, ".local"):
		return KindMDNS
	case strings.HasSuffix(lh, ".ts.net"):
		return KindTailscale
	case strings.HasSuffix(lh, ".et.net"), strings.HasSuffix(lh, ".mygo.internal"):
		return KindEasyTier
	}
	if ip := net.ParseIP(host); ip != nil {
		switch {
		case IsCGNATIP(ip):
			return KindMesh
		case ip.IsPrivate() || ip.IsLoopback():
			return KindLAN
		default:
			return KindWAN
		}
	}
	return KindManual
}

// NormalizeEndpointKind validates kind or falls back to InferEndpointKind(addr).
func NormalizeEndpointKind(kind, addr string) string {
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case KindManual:
		return KindManual
	case KindLAN:
		return KindLAN
	case KindMDNS:
		return KindMDNS
	case KindTailscale:
		return KindTailscale
	case KindEasyTier:
		return KindEasyTier
	case KindMesh:
		return KindMesh
	case KindWAN:
		return KindWAN
	default:
		return InferEndpointKind(addr)
	}
}

// NormalizeEndpointSource validates source or defaults to SourcePeerAuto.
func NormalizeEndpointSource(source string) string {
	switch strings.ToLower(strings.TrimSpace(source)) {
	case SourceLocalManual:
		return SourceLocalManual
	case SourcePeerManual:
		return SourcePeerManual
	case SourcePeerAuto:
		return SourcePeerAuto
	case SourceLANDiscovery:
		return SourceLANDiscovery
	case SourceLocalPTR:
		return SourceLocalPTR
	case SourceBridge:
		return SourceBridge
	default:
		return SourcePeerAuto
	}
}

// EndpointSourceRank orders provenance sources from highest to lowest authority.
func EndpointSourceRank(source string) int {
	switch NormalizeEndpointSource(source) {
	case SourceLocalManual:
		return 0
	case SourcePeerManual:
		return 1
	case SourceBridge:
		return 2
	case SourceLANDiscovery:
		return 3
	case SourceLocalPTR:
		return 4
	case SourcePeerAuto:
		return 5
	default:
		return 6
	}
}

// EndpointKindRank orders network kinds from local-first to wide-area.
func EndpointKindRank(kind string) int {
	switch kind {
	case KindManual:
		return 0
	case KindLAN:
		return 1
	case KindMDNS:
		return 2
	case KindTailscale:
		return 3
	case KindEasyTier:
		return 4
	case KindMesh:
		return 5
	case KindWAN:
		return 6
	default:
		return 7
	}
}

// NormalizeEndpoints cleans, deduplicates (preferring higher-priority provenance
// and richer overlay network kinds), and caps remote Endpoint entries while
// dropping invalid proxy/sentinel/reserved IP literals and bare overlay DNS zones.
func NormalizeEndpoints(in []Endpoint) []Endpoint {
	byKey := map[string]int{}
	out := make([]Endpoint, 0, len(in))
	for _, ep := range in {
		norm := NormalizeAddress(ep.Addr, "")
		if norm == "" || IsInvalidProxyOrReservedAddress(norm) || IsBareOverlayZone(norm) {
			continue
		}
		ep.Addr = norm
		ep.Source = NormalizeEndpointSource(ep.Source)
		ep.Kind = NormalizeEndpointKind(ep.Kind, norm)
		if ep.RTTMs < 0 {
			ep.RTTMs = 0
		}
		key := strings.ToLower(norm)
		if idx, exists := byKey[key]; exists {
			prev := out[idx]
			if EndpointSourceRank(ep.Source) < EndpointSourceRank(prev.Source) {
				if !ep.Reachable && prev.Reachable && ep.LastVerifiedAt == 0 {
					ep.Reachable = prev.Reachable
					ep.RTTMs = prev.RTTMs
					ep.LastVerifiedAt = prev.LastVerifiedAt
				}
				if ep.NetworkID == "" {
					ep.NetworkID = prev.NetworkID
				}
				out[idx] = ep
			} else {
				if ep.LastVerifiedAt > prev.LastVerifiedAt {
					prev.Reachable = ep.Reachable
					prev.RTTMs = ep.RTTMs
					prev.LastVerifiedAt = ep.LastVerifiedAt
				}
				if (prev.Kind == KindLAN || prev.Kind == KindMesh) &&
					(ep.Kind == KindTailscale || ep.Kind == KindEasyTier) {
					prev.Kind = ep.Kind
				}
				if prev.NetworkID == "" {
					prev.NetworkID = ep.NetworkID
				}
				out[idx] = prev
			}
			continue
		}
		if len(out) >= maxPeerEndpoints {
			continue
		}
		byKey[key] = len(out)
		out = append(out, ep)
	}
	return out
}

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
		if IsProxyTUNName(lower) || IsLocalVirtualBridgeName(lower) || isCellularInterface(iface, lower) {
			continue
		}
		for _, ipNet := range iface.Addrs {
			ip := ipNet.IP.To4()
			if ip == nil || ip.IsLoopback() || IsInvalidProxyOrReservedIP(ip) {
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

// MergeBridgeStatus merges authoritative overlay endpoints (SelfIPv4, SelfIPv6,
// MagicDNSDomain, ScopedDomain) from an active Easytier-MyGo bridge.Status into eps.
// Bare DNS zone suffixes (such as "et.net", "<tailnet>.ts.net", "mygo.internal",
// or 3-label "<net>.mygo.internal" network zones) are never advertised; when
// st.DNSAddr is available, self IPv4s missing concrete host FQDNs are recovered
// via direct reverse PTR and forward A verification against st.DNSAddr.
// Inputs: eps is the base endpoint slice; port is the listening port; st may be nil.
// Returns: deduplicated AdvertisedEndpoint slice prioritizing authoritative hub overlay metadata.
func MergeBridgeStatus(eps []AdvertisedEndpoint, port string, st *bridge.Status) []AdvertisedEndpoint {
	return mergeBridgeStatusWithContext(context.Background(), eps, port, st, nil)
}

// mergeBridgeStatusWithContext merges authoritative hub status endpoints using
// ctx for bounded DNS recovery against st.DNSAddr (and optional fallbackDNS).
func mergeBridgeStatusWithContext(ctx context.Context, eps []AdvertisedEndpoint, port string, st *bridge.Status, fallbackDNS []string) []AdvertisedEndpoint {
	if st == nil || len(st.Networks) == 0 || strings.TrimSpace(port) == "" {
		return append([]AdvertisedEndpoint(nil), eps...)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out := make([]AdvertisedEndpoint, 0, len(eps)+len(st.Networks)*4)
	byAddr := map[string]int{}
	upsert := func(ep AdvertisedEndpoint, overwrite bool) {
		norm := NormalizeAddress(ep.Addr, "")
		if norm == "" || IsBareOverlayZone(norm) || (!ep.Manual && IsInvalidProxyOrReservedAddress(norm)) {
			return
		}
		ep.Addr = norm
		key := strings.ToLower(norm)
		if idx, exists := byAddr[key]; exists {
			if overwrite {
				out[idx].Kind = ep.Kind
				if ep.NetworkID != "" {
					out[idx].NetworkID = ep.NetworkID
				}
			}
			return
		}
		byAddr[key] = len(out)
		out = append(out, ep)
	}

	for _, ep := range eps {
		upsert(ep, false)
	}

	var recoveryDNS []string
	if hubDNS := normalizeDNSServerAddr(st.DNSAddr); hubDNS != "" {
		recoveryDNS = appendUniqueString(recoveryDNS, hubDNS)
	}
	for _, raw := range fallbackDNS {
		if d := normalizeDNSServerAddr(raw); d != "" {
			recoveryDNS = appendUniqueString(recoveryDNS, d)
		}
	}

	type recoverJob struct {
		netID      string
		kind       string
		selfIPv4   string
		bareZones  []string
		seedLabels []string
	}
	var jobs []recoverJob

	for _, n := range st.Networks {
		if !n.Connected {
			continue
		}
		kind := KindEasyTier
		if strings.EqualFold(n.Kind, "tailscale") {
			kind = KindTailscale
		}

		scopedHost := cleanHostDomain(n.ScopedDomain)
		if isBareScopedMyGoZone(scopedHost) {
			scopedHost = ""
		}
		if scopedHost != "" {
			upsert(AdvertisedEndpoint{Addr: net.JoinHostPort(scopedHost, port), Kind: kind, NetworkID: n.ID}, true)
		}

		magicHost := cleanHostDomain(n.MagicDNSDomain)
		if isBareScopedMyGoZone(magicHost) {
			magicHost = ""
		}
		if magicHost != "" {
			upsert(AdvertisedEndpoint{Addr: net.JoinHostPort(magicHost, port), Kind: kind, NetworkID: n.ID}, true)
		}

		selfV4 := ""
		if ip := net.ParseIP(strings.TrimSpace(n.SelfIPv4)); ip != nil && !ip.IsLoopback() && !IsInvalidProxyOrReservedIP(ip) {
			upsert(AdvertisedEndpoint{Addr: net.JoinHostPort(ip.String(), port), Kind: kind, NetworkID: n.ID}, true)
			if v4 := ip.To4(); v4 != nil {
				selfV4 = v4.String()
			}
		}
		if ip := net.ParseIP(strings.TrimSpace(n.SelfIPv6)); ip != nil && !ip.IsLoopback() && !IsInvalidProxyOrReservedIP(ip) {
			upsert(AdvertisedEndpoint{Addr: net.JoinHostPort(ip.String(), port), Kind: kind, NetworkID: n.ID}, true)
		}

		if len(recoveryDNS) > 0 && selfV4 != "" && (scopedHost == "" || magicHost == "") {
			var bareZones []string
			var seedLabels []string
			if scopedHost != "" {
				if first, _, ok := strings.Cut(scopedHost, "."); ok && first != "" {
					seedLabels = appendUniqueString(seedLabels, first)
				}
			}
			if magicHost != "" {
				if first, _, ok := strings.Cut(magicHost, "."); ok && first != "" {
					seedLabels = appendUniqueString(seedLabels, first)
				}
			}
			if magicHost == "" {
				if z := cleanDomainLabel(n.MagicDNSDomain); z != "" && IsBareOverlayZone(z) && z != "ts.net" && z != "local" {
					bareZones = appendUniqueString(bareZones, z)
				}
			}
			if scopedHost == "" {
				if z := cleanDomainLabel(n.ScopedDomain); z != "" && isBareScopedMyGoZone(z) && z != "mygo.internal" {
					bareZones = appendUniqueString(bareZones, z)
				}
			}
			jobs = append(jobs, recoverJob{
				netID:      n.ID,
				kind:       kind,
				selfIPv4:   selfV4,
				bareZones:  bareZones,
				seedLabels: seedLabels,
			})
		}
	}

	if len(jobs) > 0 {
		probeMu.RLock()
		hostLabelFn := localHostLabelFn
		probeMu.RUnlock()
		osHostLabel := ""
		if hostLabelFn != nil {
			osHostLabel = hostLabelFn()
		}

		rctx, cancel := context.WithTimeout(ctx, 750*time.Millisecond)
		defer cancel()

		type recoveredEntry struct {
			domain string
			kind   string
			netID  string
		}
		var (
			mu        sync.Mutex
			wg        sync.WaitGroup
			recovered []recoveredEntry
		)
		for _, job := range jobs {
			wg.Add(1)
			go func(j recoverJob) {
				defer wg.Done()
				seenDomain := map[string]bool{}
				hostLabels := append([]string(nil), j.seedLabels...)
				for _, dnsAddr := range recoveryDNS {
					names, err := LookupPTRAt(rctx, dnsAddr, j.selfIPv4)
					if err != nil || len(names) == 0 {
						continue
					}
					foundVerified := false
					for _, fqdn := range names {
						if strings.HasSuffix(fqdn, ".local") || isBareScopedMyGoZone(fqdn) {
							continue
						}
						if !verifyDirectHostMatch(rctx, dnsAddr, fqdn, j.selfIPv4) {
							continue
						}
						foundVerified = true
						seenDomain[fqdn] = true
						dk := overlayDomainKind(fqdn, j.kind)
						mu.Lock()
						recovered = append(recovered, recoveredEntry{domain: fqdn, kind: dk, netID: j.netID})
						mu.Unlock()
						if first, _, ok := strings.Cut(fqdn, "."); ok && first != "" {
							hostLabels = appendUniqueString(hostLabels, first)
						}
					}
					if foundVerified {
						break
					}
				}
				if len(j.bareZones) == 0 {
					return
				}
				if osHostLabel != "" {
					hostLabels = appendUniqueString(hostLabels, osHostLabel)
				}
				for _, zone := range j.bareZones {
					matchedZone := false
					for _, lbl := range hostLabels {
						cand := cleanHostDomain(lbl + "." + zone)
						if cand == "" || isBareScopedMyGoZone(cand) {
							continue
						}
						if seenDomain[cand] {
							matchedZone = true
							break
						}
						for _, dnsAddr := range recoveryDNS {
							if verifyDirectHostMatch(rctx, dnsAddr, cand, j.selfIPv4) {
								seenDomain[cand] = true
								dk := overlayDomainKind(cand, j.kind)
								mu.Lock()
								recovered = append(recovered, recoveredEntry{domain: cand, kind: dk, netID: j.netID})
								mu.Unlock()
								matchedZone = true
								break
							}
						}
						if matchedZone {
							break
						}
					}
				}
			}(job)
		}
		wg.Wait()

		for _, rec := range recovered {
			upsert(AdvertisedEndpoint{
				Addr:      net.JoinHostPort(rec.domain, port),
				Kind:      rec.kind,
				NetworkID: rec.netID,
			}, true)
		}
	}

	sort.SliceStable(out, func(i, j int) bool {
		ri := endpointAdvertiseRank(out[i], IsHostname(out[i].Addr))
		rj := endpointAdvertiseRank(out[j], IsHostname(out[j].Addr))
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(out[i].Addr) < strings.ToLower(out[j].Addr)
	})
	if len(out) > maxAdvertisedEndpoints {
		out = out[:maxAdvertisedEndpoints]
	}
	return out
}

// DetectLocalEndpoints enumerates, filters, caches, and enriches this host's
// valid auto-discovered endpoints with authoritative bridge.Status overlays.
// Notes: when hubStatus is nil, DetectLocalEndpoints performs a fast (250ms)
// best-effort lookup against bridge.NewDefaultClient().Status so EasyTier MyGo
// Fusion Mode overlays (whose real IPs and domains do not appear on OS
// net.Interfaces) are discovered automatically.
func DetectLocalEndpoints(ctx context.Context, port string, hubStatus *bridge.Status) []AdvertisedEndpoint {
	if ctx == nil {
		ctx = context.Background()
	}
	if hubStatus == nil {
		probeMu.RLock()
		bfn := bridgeStatusProbeFn
		probeMu.RUnlock()
		if bfn != nil {
			if st, err := bfn(ctx); err == nil && st != nil {
				hubStatus = st
			}
		}
	}
	ifaces, err := currentInterfaceSnapshots()
	if err != nil {
		return mergeBridgeStatusWithContext(ctx, nil, port, hubStatus, nil)
	}
	fp := interfaceFingerprint(ifaces, port)
	localCacheMu.Lock()
	var base []AdvertisedEndpoint
	if localCacheKey == fp && time.Since(localCacheAt) < localEndpointCacheTTL && localCacheEndpoints != nil {
		base = append([]AdvertisedEndpoint(nil), localCacheEndpoints...)
	}
	localCacheMu.Unlock()

	if base == nil {
		pctx, cancel := context.WithTimeout(ctx, 1200*time.Millisecond)
		defer cancel()
		mesh := probeLocalMeshDomains(pctx, ifaces)
		base = ClassifyInterfaces(ifaces, port, mesh)

		localCacheMu.Lock()
		localCacheKey = fp
		localCacheAt = time.Now()
		localCacheEndpoints = append([]AdvertisedEndpoint(nil), base...)
		localCacheMu.Unlock()
	}
	var fallbackDNS []string
	if hubStatus != nil && hasFusionTUNInterface(ifaces) {
		probeMu.RLock()
		fallbackDNS = append([]string(nil), fusionDNSServers...)
		probeMu.RUnlock()
	}
	return mergeBridgeStatusWithContext(ctx, base, port, hubStatus, fallbackDNS)
}

// LookupPTRAt executes a bounded pure-Go reverse DNS (PTR) lookup against a
// specific local MagicDNS or Hub DNS server without touching the system resolver.
func LookupPTRAt(ctx context.Context, dnsServer, ip string) ([]string, error) {
	server := normalizeDNSServerAddr(dnsServer)
	if server == "" || net.ParseIP(strings.TrimSpace(ip)) == nil {
		return nil, errors.New("netaddr: invalid PTR lookup arguments")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lctx, cancel := context.WithTimeout(ctx, directDNSQueryTimeout)
	defer cancel()
	names, err := newDirectDNSResolver(server).LookupAddr(lctx, ip)
	if err != nil {
		return nil, err
	}
	var clean []string
	seen := map[string]bool{}
	for _, n := range names {
		d := cleanHostDomain(n)
		if d != "" && !seen[d] {
			seen[d] = true
			clean = append(clean, d)
		}
	}
	return clean, nil
}

// LookupHostAt resolves host directly against dnsServer (bypassing OS DNS and
// proxy Fake-IP hijacking), filtering out Fake-IP, sentinel, and reserved results.
func LookupHostAt(ctx context.Context, dnsServer, host string) ([]net.IP, error) {
	server := normalizeDNSServerAddr(dnsServer)
	if server == "" || strings.TrimSpace(host) == "" {
		return nil, errors.New("netaddr: invalid direct host lookup arguments")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lctx, cancel := context.WithTimeout(ctx, directDNSQueryTimeout)
	defer cancel()
	addrs, err := newDirectDNSResolver(server).LookupIPAddr(lctx, host)
	if err != nil {
		return nil, err
	}
	var out []net.IP
	for _, a := range addrs {
		if a.IP != nil && !IsFakeIP(a.IP) && !IsInvalidProxyOrReservedIP(a.IP) {
			out = append(out, a.IP)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("netaddr: no valid IP returned by direct DNS")
	}
	return out, nil
}

// EnrichEndpointsByLocalPTR checks local Tailscale (100.100.100.100:53),
// EasyTier (100.100.100.101:53), EasyTier MyGo unified DNS (100.100.100.53:53 /
// 127.0.0.153:53 when Fusion TUN is active), and any supplied extraDNS (e.g.
// Hub DNS) servers for reverse PTR names of remote IP endpoints, verifying
// forward resolution matches before appending SourceLocalPTR domain endpoints.
func EnrichEndpointsByLocalPTR(ctx context.Context, eps []Endpoint, extraDNS ...string) []Endpoint {
	if len(eps) == 0 {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeMu.RLock()
	tsDNS := tailscaleDNSServer
	etDNS := easyTierDNSServer
	fusionDNS := append([]string(nil), fusionDNSServers...)
	override := dnsOverrideActive
	bfn := bridgeStatusProbeFn
	probeMu.RUnlock()

	var cleanedExtra []string
	for _, d := range extraDNS {
		if s := normalizeDNSServerAddr(d); s != "" {
			cleanedExtra = appendUniqueString(cleanedExtra, s)
		}
	}

	hasTS, hasET, hasFusion := override, override, false
	if !override && len(cleanedExtra) == 0 {
		if ifaces, err := currentInterfaceSnapshots(); err == nil {
			if hasFusionTUNInterface(ifaces) {
				hasFusion = true
			}
			for _, iface := range ifaces {
				if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
					continue
				}
				lower := strings.ToLower(strings.TrimSpace(iface.Name))
				if IsProxyTUNName(lower) || IsLocalVirtualBridgeName(lower) || isCellularInterface(iface, lower) {
					continue
				}
				mk, _ := knownMeshKindFromName(lower)
				if mk == KindTailscale {
					hasTS = true
				}
				if mk == KindEasyTier || isPointToPointTUN(iface, lower) {
					hasET = true
				}
				for _, ipNet := range iface.Addrs {
					if v4 := ipNet.IP.To4(); v4 != nil && IsCGNATIP(v4) && !IsInvalidProxyOrReservedIP(v4) {
						hasTS = true
					}
				}
			}
		}
		if hasFusion {
			for _, d := range fusionDNS {
				if s := normalizeDNSServerAddr(d); s != "" {
					cleanedExtra = appendUniqueString(cleanedExtra, s)
				}
			}
		}
		if len(cleanedExtra) == 0 && bfn != nil {
			if st, err := bfn(ctx); err == nil && st != nil {
				if s := normalizeDNSServerAddr(st.DNSAddr); s != "" {
					cleanedExtra = appendUniqueString(cleanedExtra, s)
				}
			}
		}
	}
	if !hasTS && !hasET && len(cleanedExtra) == 0 {
		return eps
	}

	out := append([]Endpoint(nil), eps...)
	var added []Endpoint
	for i := range out {
		ep := &out[i]
		host, port, err := net.SplitHostPort(NormalizeAddress(ep.Addr, ""))
		if err != nil {
			continue
		}
		ip := net.ParseIP(host)
		if ip == nil {
			continue
		}
		v4 := ip.To4()
		if v4 == nil || v4.IsLoopback() || IsInvalidProxyOrReservedIP(v4) {
			continue
		}
		ipStr := v4.String()

		tryPTR := func(dnsAddr, kind string, suffixCheck func(string) bool) bool {
			names, err := LookupPTRAt(ctx, dnsAddr, ipStr)
			if err != nil {
				return false
			}
			for _, fqdn := range names {
				if isBareScopedMyGoZone(fqdn) || !suffixCheck(fqdn) {
					continue
				}
				if !verifyDirectHostMatch(ctx, dnsAddr, fqdn, ipStr) {
					continue
				}
				resolvedKind := overlayDomainKind(fqdn, kind)
				if ep.Source != SourcePeerManual {
					ep.Kind = resolvedKind
				}
				added = append(added, Endpoint{
					Addr:      net.JoinHostPort(fqdn, port),
					Kind:      resolvedKind,
					Source:    SourceLocalPTR,
					NetworkID: ep.NetworkID,
				})
				return true
			}
			return false
		}

		matched := false
		for _, hubDNS := range cleanedExtra {
			if tryPTR(hubDNS, KindEasyTier, func(d string) bool { return !strings.HasSuffix(d, ".local") }) {
				matched = true
				break
			}
		}
		if matched {
			continue
		}
		if hasTS && IsCGNATIP(v4) {
			if tryPTR(tsDNS, KindTailscale, func(d string) bool { return strings.HasSuffix(d, ".ts.net") }) {
				continue
			}
		}
		if hasET && (v4.IsPrivate() || IsCGNATIP(v4)) {
			_ = tryPTR(etDNS, KindEasyTier, func(d string) bool {
				return !strings.HasSuffix(d, ".ts.net") && !strings.HasSuffix(d, ".local")
			})
		}
	}
	if len(added) == 0 {
		return out
	}
	return NormalizeEndpoints(append(out, added...))
}

// FilterRemoteEndpoints converts a remote peer's advertised endpoints into
// sanitized Endpoint entries, discarding proxy Fake-IP, Easytier-MyGo sentinels,
// reserved ranges, bare overlay DNS zone suffixes, local-interface IP collisions,
// and remote loopback entries (unless opts.AllowLoopback is explicitly true).
// Notes: a 127.0.0.1 remote socket source is never treated as proof of same-host.
func FilterRemoteEndpoints(in []AdvertisedEndpoint, opts FilterOptions) []Endpoint {
	localIPs := opts.LocalIPs
	if localIPs == nil {
		localIPs = localNonLoopbackIPSet()
	}
	out := make([]Endpoint, 0, len(in))
	for _, ae := range in {
		norm := NormalizeAddress(ae.Addr, opts.DefaultPort)
		if norm == "" || IsInvalidProxyOrReservedAddress(norm) || IsBareOverlayZone(norm) {
			continue
		}
		host, _, err := net.SplitHostPort(norm)
		if err != nil || host == "" {
			continue
		}
		src := SourcePeerAuto
		if ae.Manual {
			src = SourcePeerManual
		}
		if !ae.Manual {
			if !opts.AllowLoopback && IsLoopbackAddress(norm) {
				continue
			}
			if ip := net.ParseIP(host); ip != nil {
				key := ip.String()
				if v4 := ip.To4(); v4 != nil {
					key = v4.String()
				}
				if localIPs[key] {
					continue
				}
			}
		} else if !opts.AllowLoopback && IsLoopbackAddress(norm) {
			// Even peer-advertised manual loopback addresses cannot reach a remote host.
			continue
		}
		kind := NormalizeEndpointKind(ae.Kind, norm)
		if ae.Manual && kind == "" {
			kind = KindManual
		}
		out = append(out, Endpoint{
			Addr:      norm,
			Kind:      kind,
			Source:    src,
			NetworkID: ae.NetworkID,
		})
	}
	return NormalizeEndpoints(out)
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
	ifaces, err := currentInterfaceSnapshots()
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

// interfaceFingerprint produces a stable cache key for active interface IPv4 bindings.
func interfaceFingerprint(ifaces []InterfaceSnapshot, port string) string {
	var parts []string
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		for _, n := range iface.Addrs {
			if v4 := n.IP.To4(); v4 != nil {
				ones, _ := n.Mask.Size()
				parts = append(parts, fmt.Sprintf("%s|%d|%s/%d", iface.Name, iface.Flags, v4.String(), ones))
			}
		}
	}
	sort.Strings(parts)
	return port + "::" + strings.Join(parts, ";")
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

// isMyGoInternalAddr reports whether addr's host is a MyGo DNS *.mygo.internal name.
func isMyGoInternalAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = addr
	}
	lh := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	return strings.HasSuffix(lh, ".mygo.internal")
}

// endpointAdvertiseRank orders advertised endpoints from manual/LAN through overlay/WAN.
// Universal overlay addresses (*.ts.net, *.et.net, SelfIPv4) always rank ahead of
// *.mygo.internal scoped domains so standalone peers without EasyTier MyGo always
// receive directly dialable Channel 3 endpoints even under maxAdvertisedEndpoints caps.
func endpointAdvertiseRank(ep AdvertisedEndpoint, isDomain bool) int {
	if ep.Manual {
		return 0
	}
	switch ep.Kind {
	case KindLAN:
		return 10
	case KindMDNS:
		return 20
	case KindTailscale:
		if isDomain {
			if isMyGoInternalAddr(ep.Addr) {
				return 32
			}
			return 30
		}
		return 31
	case KindEasyTier:
		if isDomain {
			if isMyGoInternalAddr(ep.Addr) {
				return 42
			}
			return 40
		}
		return 41
	case KindMesh:
		if isDomain {
			return 50
		}
		return 51
	case KindWAN:
		return 60
	default:
		return 70
	}
}

// parseIPAllowZone parses an IP literal including optional IPv6 zone suffixes
// (such as fe80::1%eth0), returning the zone-stripped net.IP or nil.
func parseIPAllowZone(host string) net.IP {
	if ip := net.ParseIP(host); ip != nil {
		return ip
	}
	if a, err := netip.ParseAddr(host); err == nil {
		return a.WithZone("").AsSlice()
	}
	return nil
}

// isBareScopedMyGoZone reports whether host is "mygo.internal" or a 3-label
// "<net>.mygo.internal" network zone rather than a 4-label "<host>.<net>.mygo.internal" FQDN.
func isBareScopedMyGoZone(host string) bool {
	s := strings.ToLower(strings.Trim(strings.TrimSpace(host), "."))
	if s == "mygo.internal" {
		return true
	}
	return strings.HasSuffix(s, ".mygo.internal") && len(strings.Split(s, ".")) < 4
}

// cleanHostDomain validates and lowercases a concrete multi-label host FQDN,
// rejecting IP literals, invalid DNS syntax, and bare overlay DNS zone suffixes.
func cleanHostDomain(raw string) string {
	d := cleanDomainLabel(raw)
	if d == "" || IsBareOverlayZone(d) {
		return ""
	}
	return d
}

// cleanDomainLabel validates and lowercases a multi-label DNS name.
func cleanDomainLabel(raw string) string {
	s := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if s == "" || len(s) > 253 || parseIPAllowZone(s) != nil {
		return ""
	}
	s = strings.ToLower(s)
	if !strings.Contains(s, ".") {
		return ""
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '.') {
			return ""
		}
	}
	if strings.HasPrefix(s, ".") || strings.HasSuffix(s, ".") || strings.Contains(s, "..") {
		return ""
	}
	return s
}

// normalizeDNSServerAddr normalizes raw into host:port, defaulting bare IP
// literals (such as "100.100.100.53") to port 53.
func normalizeDNSServerAddr(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if host, port, err := net.SplitHostPort(s); err == nil {
		host = strings.TrimSpace(host)
		port = strings.TrimSpace(port)
		pn, perr := strconv.Atoi(port)
		if host == "" || perr != nil || pn < 1 || pn > 65535 {
			return ""
		}
		return net.JoinHostPort(host, strconv.Itoa(pn))
	}
	trimmed := strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if ip := net.ParseIP(trimmed); ip != nil {
		return net.JoinHostPort(ip.String(), "53")
	}
	return ""
}

// overlayDomainKind classifies a verified overlay FQDN into KindTailscale,
// KindEasyTier, or fallback.
func overlayDomainKind(fqdn, fallback string) string {
	switch {
	case strings.HasSuffix(fqdn, ".ts.net"):
		return KindTailscale
	case strings.HasSuffix(fqdn, ".et.net"), strings.HasSuffix(fqdn, ".mygo.internal"):
		return KindEasyTier
	default:
		return fallback
	}
}

// verifyDirectHostMatch resolves fqdn directly against dnsServer and reports
// whether at least one valid returned IPv4 equals targetIPv4.
func verifyDirectHostMatch(ctx context.Context, dnsServer, fqdn, targetIPv4 string) bool {
	fwdIPs, err := LookupHostAt(ctx, dnsServer, fqdn)
	if err != nil {
		return false
	}
	for _, fi := range fwdIPs {
		if fv4 := fi.To4(); fv4 != nil && fv4.String() == targetIPv4 {
			return true
		}
	}
	return false
}

// hasFusionTUNInterface reports whether any active non-proxy/non-bridge
// interface carries Easytier-MyGo's Fusion TUN sentinel IP (100.100.100.2
// or fd4d:7947:6f00::/48).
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

// defaultBridgeStatusProbe fetches bridge.Status with a fast 250ms timeout.
func defaultBridgeStatusProbe(ctx context.Context) (*bridge.Status, error) {
	bctx, cancel := context.WithTimeout(ctx, autoBridgeProbeTimeout)
	defer cancel()
	st, err := bridge.NewDefaultClient().Status(bctx)
	if err != nil {
		return nil, err
	}
	return &st, nil
}

// defaultLocalHostLabel returns the sanitized local OS hostname label for
// forward-verified overlay domain recovery.
func defaultLocalHostLabel() string {
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	if dot := strings.IndexByte(h, '.'); dot > 0 {
		h = h[:dot]
	}
	return sanitizeEasyTierHostname(h)
}

// newDirectDNSResolver creates a pure-Go resolver pinned to a single DNS server.
func newDirectDNSResolver(dnsServer string) *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := &net.Dialer{Timeout: directDNSDialTimeout}
			proto := "udp"
			if strings.HasPrefix(network, "tcp") {
				proto = "tcp"
			}
			return d.DialContext(ctx, proto, dnsServer)
		},
	}
}

// defaultSystemLookupIP performs a standard system DNS lookup.
func defaultSystemLookupIP(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if a.IP != nil {
			out = append(out, a.IP)
		}
	}
	return out, nil
}

// probeLocalMeshDomains probes local Tailscale MagicDNS, EasyTier MagicDNS,
// EasyTier MyGo unified DNS (when Fusion TUN is active), and verified .local
// mDNS hostnames in parallel with bounded timeouts.
func probeLocalMeshDomains(ctx context.Context, ifaces []InterfaceSnapshot) MeshProbeResult {
	return probeLocalMeshDomainsWithHub(ctx, ifaces, nil)
}

// probeLocalMeshDomainsWithHub probes local overlay MagicDNS resolvers,
// EasyTier MyGo unified DNS (hubStatus.DNSAddr and 100.100.100.53:53 /
// 127.0.0.153:53 when Fusion TUN is active), and verified .local mDNS in parallel.
func probeLocalMeshDomainsWithHub(ctx context.Context, ifaces []InterfaceSnapshot, hubStatus *bridge.Status) MeshProbeResult {
	res := MeshProbeResult{
		TailscaleIPs: map[string]bool{},
		EasyTierIPs:  map[string]bool{},
	}
	probeMu.RLock()
	tsDNS := tailscaleDNSServer
	etDNS := easyTierDNSServer
	fusionDNS := append([]string(nil), fusionDNSServers...)
	lookupIP := systemLookupIPFn
	tsCLI := tailscaleCLIProbeFn
	etCLI := easyTierCLIProbeFn
	mdnsHostFn := localMDNSHostnameFn
	override := dnsOverrideActive
	probeMu.RUnlock()

	lanIPs := map[string]bool{}
	var cgnatIPs []string
	var virtualIPs []string
	hasTailscaleHint := override
	hasEasyTierHint := override
	hasFusionTUN := hasFusionTUNInterface(ifaces)

	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		lower := strings.ToLower(strings.TrimSpace(iface.Name))
		if IsProxyTUNName(lower) || IsLocalVirtualBridgeName(lower) || isCellularInterface(iface, lower) {
			continue
		}
		mk, hasMeshName := knownMeshKindFromName(lower)
		if mk == KindTailscale {
			hasTailscaleHint = true
		}
		if mk == KindEasyTier {
			hasEasyTierHint = true
		}
		p2p := isPointToPointTUN(iface, lower)
		if p2p {
			hasEasyTierHint = true
		}
		for _, ipNet := range iface.Addrs {
			ip := ipNet.IP.To4()
			if ip == nil || ip.IsLoopback() || IsInvalidProxyOrReservedIP(ip) {
				continue
			}
			s := ip.String()
			if IsCGNATIP(ip) {
				cgnatIPs = appendUniqueString(cgnatIPs, s)
				hasTailscaleHint = true
				virtualIPs = appendUniqueString(virtualIPs, s)
			} else if p2p || hasMeshName {
				ones, bits := ipNet.Mask.Size()
				if !(bits == 32 && ones >= 30) && !(bits == 32 && ones >= 28 && ip[0] == 172 && ip[1] == 19) {
					virtualIPs = appendUniqueString(virtualIPs, s)
				}
			} else if ip.IsPrivate() {
				lanIPs[s] = true
			}
		}
	}

	var mygoDNSAddrs []string
	if hubStatus != nil {
		if s := normalizeDNSServerAddr(hubStatus.DNSAddr); s != "" {
			mygoDNSAddrs = appendUniqueString(mygoDNSAddrs, s)
		}
	}
	if hasFusionTUN {
		for _, d := range fusionDNS {
			if s := normalizeDNSServerAddr(d); s != "" {
				mygoDNSAddrs = appendUniqueString(mygoDNSAddrs, s)
			}
		}
	}

	var mygoOverlayIPs []string
	for _, ip := range virtualIPs {
		mygoOverlayIPs = appendUniqueString(mygoOverlayIPs, ip)
	}
	if hubStatus != nil {
		for _, n := range hubStatus.Networks {
			if !n.Connected {
				continue
			}
			if ip := net.ParseIP(strings.TrimSpace(n.SelfIPv4)); ip != nil {
				if v4 := ip.To4(); v4 != nil && !v4.IsLoopback() && !IsInvalidProxyOrReservedIP(v4) {
					mygoOverlayIPs = appendUniqueString(mygoOverlayIPs, v4.String())
				}
			}
		}
	}

	var mu sync.Mutex
	var wg sync.WaitGroup

	if len(mygoDNSAddrs) > 0 && len(mygoOverlayIPs) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for _, ip := range mygoOverlayIPs {
				for _, dnsAddr := range mygoDNSAddrs {
					names, err := LookupPTRAt(ctx, dnsAddr, ip)
					if err != nil || len(names) == 0 {
						continue
					}
					found := false
					for _, name := range names {
						if strings.HasSuffix(name, ".local") || isBareScopedMyGoZone(name) {
							continue
						}
						if !verifyDirectHostMatch(ctx, dnsAddr, name, ip) {
							continue
						}
						mu.Lock()
						if strings.HasSuffix(name, ".ts.net") {
							res.TailscaleIPs[ip] = true
							res.TailscaleDomains = appendUniqueString(res.TailscaleDomains, name)
						} else {
							res.EasyTierIPs[ip] = true
							res.EasyTierDomains = appendUniqueString(res.EasyTierDomains, name)
						}
						mu.Unlock()
						found = true
					}
					if found {
						break
					}
				}
			}
		}()
	}

	if hasTailscaleHint && len(cgnatIPs) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			foundTS := false
			for _, ip := range cgnatIPs {
				names, err := LookupPTRAt(ctx, tsDNS, ip)
				if err != nil {
					continue
				}
				for _, name := range names {
					if strings.HasSuffix(name, ".ts.net") {
						mu.Lock()
						res.TailscaleIPs[ip] = true
						res.TailscaleDomains = appendUniqueString(res.TailscaleDomains, name)
						mu.Unlock()
						foundTS = true
					}
				}
			}
			if !foundTS && tsCLI != nil {
				if domain, ips := tsCLI(ctx); domain != "" || len(ips) > 0 {
					domain = cleanHostDomain(domain)
					mu.Lock()
					for _, ip := range ips {
						res.TailscaleIPs[ip] = true
					}
					if domain != "" {
						res.TailscaleDomains = appendUniqueString(res.TailscaleDomains, domain)
					}
					mu.Unlock()
				}
			}
		}()
	}

	if hasEasyTierHint && len(virtualIPs) > 0 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			foundET := false
			for _, ip := range virtualIPs {
				names, err := LookupPTRAt(ctx, etDNS, ip)
				if err != nil {
					continue
				}
				for _, name := range names {
					if !strings.HasSuffix(name, ".ts.net") && !strings.HasSuffix(name, ".local") && !isBareScopedMyGoZone(name) {
						mu.Lock()
						res.EasyTierIPs[ip] = true
						res.EasyTierDomains = appendUniqueString(res.EasyTierDomains, name)
						mu.Unlock()
						foundET = true
					}
				}
			}
			if !foundET && etCLI != nil {
				if domain, ips := etCLI(ctx); domain != "" || len(ips) > 0 {
					domain = cleanHostDomain(domain)
					if isBareScopedMyGoZone(domain) {
						domain = ""
					}
					mu.Lock()
					for _, ip := range ips {
						res.EasyTierIPs[ip] = true
					}
					if domain != "" {
						res.EasyTierDomains = appendUniqueString(res.EasyTierDomains, domain)
					}
					mu.Unlock()
				}
			}
		}()
	}

	if len(lanIPs) > 0 && mdnsHostFn != nil && lookupIP != nil {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cand := cleanHostDomain(mdnsHostFn(ctx))
			if cand == "" || !strings.HasSuffix(cand, ".local") {
				return
			}
			lctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
			defer cancel()
			ips, err := lookupIP(lctx, cand)
			if err != nil {
				return
			}
			for _, ip := range ips {
				if v4 := ip.To4(); v4 != nil && !IsFakeIP(v4) && !IsInvalidProxyOrReservedIP(v4) && lanIPs[v4.String()] {
					mu.Lock()
					res.MDNSHostname = cand
					mu.Unlock()
					return
				}
			}
		}()
	}

	wg.Wait()
	return res
}

// appendUniqueString appends val to list if not already present (case-insensitively).
func appendUniqueString(list []string, val string) []string {
	for _, x := range list {
		if strings.EqualFold(x, val) {
			return list
		}
	}
	return append(list, val)
}

// detectLocalMDNSHostname derives the candidate <host>.local label on desktop OSes.
func detectLocalMDNSHostname(ctx context.Context) string {
	if runtime.GOOS == "android" || runtime.GOOS == "ios" {
		return ""
	}
	var host string
	if runtime.GOOS == "darwin" {
		cctx, cancel := context.WithTimeout(ctx, 250*time.Millisecond)
		cmd := exec.CommandContext(cctx, "/usr/sbin/scutil", "--get", "LocalHostName")
		if out, err := cmd.Output(); err == nil {
			host = strings.TrimSpace(string(out))
		}
		cancel()
	}
	if host == "" {
		if h, err := os.Hostname(); err == nil {
			host = strings.TrimSpace(h)
		}
	}
	if dot := strings.IndexByte(host, '.'); dot > 0 {
		host = host[:dot]
	}
	host = strings.ToLower(strings.TrimSpace(host))
	if host == "" || host == "localhost" || len(host) > 63 {
		return ""
	}
	for _, r := range host {
		if !((r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-') {
			return ""
		}
	}
	return host + ".local"
}

// probeTailscaleCLI reads Tailscale self DNSName and IPv4s when Quad100 PTR fails.
func probeTailscaleCLI(ctx context.Context) (string, []string) {
	if runtime.GOOS == "android" || runtime.GOOS == "ios" {
		return "", nil
	}
	extra := []string{
		"/Applications/Tailscale.app/Contents/MacOS/Tailscale",
		"/usr/local/bin/tailscale",
		"/opt/homebrew/bin/tailscale",
		`C:\Program Files\Tailscale\tailscale.exe`,
		`C:\Program Files (x86)\Tailscale\tailscale.exe`,
	}
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		extra = append(extra, filepath.Join(localAppData, "Tailscale", "tailscale.exe"))
	}
	bin := findOptionalBinary("tailscale", extra)
	if bin == "" {
		return "", nil
	}
	cctx, cancel := context.WithTimeout(ctx, 550*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, "status", "--json")
	hideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return "", nil
	}
	var status struct {
		Self struct {
			DNSName      string   `json:"DNSName"`
			TailscaleIPs []string `json:"TailscaleIPs"`
		} `json:"Self"`
	}
	if json.Unmarshal(out, &status) != nil {
		return "", nil
	}
	var ips []string
	for _, raw := range status.Self.TailscaleIPs {
		if ip := net.ParseIP(strings.TrimSpace(raw)); ip != nil {
			if v4 := ip.To4(); v4 != nil && !IsInvalidProxyOrReservedIP(v4) {
				ips = append(ips, v4.String())
			}
		}
	}
	return cleanHostDomain(status.Self.DNSName), ips
}

// probeEasyTierCLI reads EasyTier self hostname and IPv4 when MagicDNS PTR fails.
func probeEasyTierCLI(ctx context.Context) (string, []string) {
	if runtime.GOOS == "android" || runtime.GOOS == "ios" {
		return "", nil
	}
	extra := []string{
		"/usr/local/bin/easytier-cli",
		"/opt/homebrew/bin/easytier-cli",
	}
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		extra = append(extra, filepath.Join(localAppData, "easytier", "easytier-cli.exe"))
	}
	extra = append(extra, sharedEasyTierCLIPaths()...)
	bin := findOptionalBinary("easytier-cli", extra)
	if bin == "" {
		return "", nil
	}
	cctx, cancel := context.WithTimeout(ctx, 550*time.Millisecond)
	defer cancel()
	cmd := exec.CommandContext(cctx, bin, "-o", "json", "node")
	hideCmdWindow(cmd)
	out, err := cmd.Output()
	if err != nil || len(out) == 0 {
		return "", nil
	}
	var raw map[string]any
	if json.Unmarshal(out, &raw) != nil {
		return "", nil
	}
	var ips []string
	if v, ok := raw["ipv4_addr"].(string); ok {
		ipPart := strings.TrimSpace(v)
		if slash := strings.IndexByte(ipPart, '/'); slash >= 0 {
			ipPart = ipPart[:slash]
		}
		if ip := net.ParseIP(ipPart); ip != nil {
			if v4 := ip.To4(); v4 != nil && !IsInvalidProxyOrReservedIP(v4) {
				ips = append(ips, v4.String())
			}
		}
	}
	host := ""
	if h, ok := raw["hostname"].(string); ok {
		host = sanitizeEasyTierHostname(h)
	}
	if host == "" {
		return "", ips
	}
	zone := "et.net"
	if z, ok := raw["tld_dns_zone"].(string); ok {
		if cz := cleanDomainLabel("x." + strings.TrimPrefix(strings.TrimSuffix(strings.TrimSpace(z), "."), ".")); cz != "" {
			zone = strings.TrimPrefix(cz, "x.")
		}
	}
	return cleanHostDomain(host + "." + zone), ips
}

// sharedEasyTierCLIPaths enumerates installed easytier-cli binaries inside the
// shared per-user MyGo cores directory (newest version folder first).
func sharedEasyTierCLIPaths() []string {
	var baseDir string
	cliName := "easytier-cli"
	switch runtime.GOOS {
	case "windows":
		cliName = "easytier-cli.exe"
		if base := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); base != "" {
			baseDir = filepath.Join(base, "MyGo", "cores")
		} else if dir, err := os.UserCacheDir(); err == nil && dir != "" {
			baseDir = filepath.Join(dir, "MyGo", "cores")
		}
	case "darwin":
		if dir, err := os.UserConfigDir(); err == nil && dir != "" {
			baseDir = filepath.Join(dir, "MyGo", "cores")
		}
	default:
		if xdg := strings.TrimSpace(os.Getenv("XDG_DATA_HOME")); xdg != "" {
			baseDir = filepath.Join(xdg, "mygo", "cores")
		} else if home, err := os.UserHomeDir(); err == nil && home != "" {
			baseDir = filepath.Join(home, ".local", "share", "mygo", "cores")
		}
	}
	if baseDir == "" {
		return nil
	}
	entries, err := os.ReadDir(baseDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	sort.Sort(sort.Reverse(sort.StringSlice(names)))
	out := make([]string, 0, len(names))
	for _, name := range names {
		out = append(out, filepath.Join(baseDir, name, cliName))
	}
	return out
}

// sanitizeEasyTierHostname cleans an EasyTier node hostname into a DNS label.
func sanitizeEasyTierHostname(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	if s == "" {
		return ""
	}
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' {
			b.WriteRune(r)
		} else if r == '_' || r == ' ' {
			b.WriteByte('-')
		}
	}
	return strings.Trim(b.String(), "-")
}

// findOptionalBinary resolves an optional CLI tool from PATH or well-known system locations.
func findOptionalBinary(name string, extraPaths []string) string {
	if p, err := exec.LookPath(name); err == nil && p != "" {
		return p
	}
	for _, cand := range extraPaths {
		if cand == "" {
			continue
		}
		if info, err := os.Stat(filepath.Clean(cand)); err == nil && !info.IsDir() {
			return filepath.Clean(cand)
		}
	}
	return ""
}
