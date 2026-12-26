// Package netaddr normalizes, classifies, filters, and enriches local and
// remote peer network endpoints across LAN, verified mDNS (.local), Tailscale,
// EasyTier, and generic mesh networks while excluding proxy TUNs, Fake-IPs,
// container/VM bridges, and Easytier-MyGo internal Fusion sentinels.
package netaddr

import (
	"net"
	"net/netip"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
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
	Index     int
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
	systemLookupIPFn      = LookupSystemIP
	tailscaleCLIProbeFn   = probeTailscaleCLI
	easyTierCLIProbeFn    = probeEasyTierCLI
	localMDNSHostnameFn   = detectLocalMDNSHostname
	localHostLabelFn      = defaultLocalHostLabel
	bridgeStatusProbeFn   = defaultBridgeStatusProbe
	interfaceProviderFn   func() ([]InterfaceSnapshot, error)
	localInterfacesSnapFn = snapshotOSInterfaces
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

// NormalizeEndpoints filters and merges all sources before applying the remote path cap.
// Uncrowded lists retain their input order. At capacity, manual choices take priority
// and each remaining network gets a representative before extra paths are admitted.
func NormalizeEndpoints(in []Endpoint) []Endpoint {
	byKey := map[[2]string]int{}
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
		key := [2]string{ep.NetworkID, strings.ToLower(norm)}
		if idx, exists := byKey[key]; exists {
			prev := out[idx]
			if EndpointSourceRank(ep.Source) < EndpointSourceRank(prev.Source) {
				if !ep.Reachable && prev.Reachable && ep.LastVerifiedAt == 0 {
					ep.Reachable = prev.Reachable
					ep.RTTMs = prev.RTTMs
					ep.LastVerifiedAt = prev.LastVerifiedAt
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
				out[idx] = prev
			}
			continue
		}
		byKey[key] = len(out)
		out = append(out, ep)
	}
	if len(out) <= maxPeerEndpoints {
		return out
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		ra, rb := EndpointSourceRank(a.Source), EndpointSourceRank(b.Source)
		if ra != rb && min(ra, rb) <= 1 {
			return ra < rb
		}
		if a.Reachable != b.Reachable {
			return a.Reachable
		}
		if !a.Reachable && (a.LastVerifiedAt == 0) != (b.LastVerifiedAt == 0) {
			return a.LastVerifiedAt == 0
		}
		if a.Reachable && a.RTTMs != b.RTTMs {
			if a.RTTMs == 0 || b.RTTMs == 0 {
				return a.RTTMs > 0
			}
			return a.RTTMs < b.RTTMs
		}
		if a.LastVerifiedAt != b.LastVerifiedAt {
			return a.LastVerifiedAt > b.LastVerifiedAt
		}
		if ra != rb {
			return ra < rb
		}
		if ka, kb := EndpointKindRank(a.Kind), EndpointKindRank(b.Kind); ka != kb {
			return ka < kb
		}
		if a.NetworkID != b.NetworkID {
			return a.NetworkID < b.NetworkID
		}
		return strings.ToLower(a.Addr) < strings.ToLower(b.Addr)
	})
	return limitNetworks(out, maxPeerEndpoints, func(ep Endpoint) (string, bool) {
		return ep.NetworkID, ep.Source == SourceLocalManual || ep.Source == SourcePeerManual
	})
}

// limitNetworks retains the ranked order and reserves the best path of each network
// after the leading manual choices. Empty scope represents the direct path group.
func limitNetworks[T any](ranked []T, limit int, classify func(T) (string, bool)) []T {
	if len(ranked) <= limit {
		return ranked
	}
	seen := make(map[string]bool, limit)
	keep := make(map[int]bool, limit)
	for i, item := range ranked {
		id, manual := classify(item)
		if manual || !seen[id] {
			seen[id], keep[i] = true, true
			if len(keep) == limit {
				break
			}
		}
	}
	spare := limit - len(keep)
	out := make([]T, 0, limit)
	for i, item := range ranked {
		if !keep[i] {
			if spare == 0 {
				continue
			}
			spare--
		}
		out = append(out, item)
		if len(out) == limit {
			break
		}
	}
	return out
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

// appendUniqueString appends val to list if not already present (case-insensitively).
func appendUniqueString(list []string, val string) []string {
	for _, x := range list {
		if strings.EqualFold(x, val) {
			return list
		}
	}
	return append(list, val)
}
