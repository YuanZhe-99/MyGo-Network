package netaddr

import (
	"context"
	"net"
	"strings"
)

// isOverlayKind permits recovery only for an explicitly classified overlay address.
func isOverlayKind(kind string) bool {
	return kind == KindMesh || kind == KindTailscale || kind == KindEasyTier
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
	eligible := false
	for _, ep := range eps {
		if isOverlayKind(ep.Kind) {
			eligible = true
			break
		}
	}
	if !eligible {
		return append([]Endpoint(nil), eps...)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	probeMu.RLock()
	tsDNS := tailscaleDNSServer
	etDNS := easyTierDNSServer
	fusionDNS := append([]string(nil), fusionDNSServers...)
	override := dnsOverrideActive
	probeMu.RUnlock()

	var cleanedExtra []string
	for _, d := range extraDNS {
		if s := normalizeDNSServerAddr(d); s != "" {
			cleanedExtra = appendUniqueString(cleanedExtra, s)
		}
	}

	hasTS, hasET, hasFusion := override, override, false
	if !override && len(cleanedExtra) == 0 {
		if ifaces, err := cachedInterfaces(ctx); err == nil {
			if hasFusionTUNInterface(ifaces) {
				hasFusion = true
			}
			for _, iface := range ifaces {
				if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
					continue
				}
				lower := strings.ToLower(strings.TrimSpace(iface.Name))
				if isFusionDevice(lower) || IsProxyTUNName(lower) || IsLocalVirtualBridgeName(lower) || isCellularInterface(iface, lower) {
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
		if ip == nil || !isOverlayKind(ep.Kind) {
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
		if hasTS && ep.Kind != KindEasyTier && IsCGNATIP(v4) {
			if tryPTR(tsDNS, KindTailscale, func(d string) bool { return strings.HasSuffix(d, ".ts.net") }) {
				continue
			}
		}
		if hasET && ep.Kind != KindTailscale && (v4.IsPrivate() || IsCGNATIP(v4)) {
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
