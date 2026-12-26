package netaddr

import (
	"context"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

// mergeBridgeStatusWithContext merges authoritative hub status endpoints using
// ctx for bounded DNS recovery against st.DNSAddr (and optional fallbackDNS).
func mergeBridgeStatusWithContext(ctx context.Context, eps []AdvertisedEndpoint, port string, st *bridge.Status, fallbackDNS []string, recoverNames bool) []AdvertisedEndpoint {
	if st == nil || len(st.Networks) == 0 || strings.TrimSpace(port) == "" {
		return append([]AdvertisedEndpoint(nil), eps...)
	}
	if ctx == nil {
		ctx = context.Background()
	}
	out := make([]AdvertisedEndpoint, 0, len(eps)+len(st.Networks)*4)
	byAddr := map[[2]string]int{}
	upsert := func(ep AdvertisedEndpoint, overwrite bool) {
		norm := NormalizeAddress(ep.Addr, "")
		if norm == "" || IsBareOverlayZone(norm) || (!ep.Manual && IsInvalidProxyOrReservedAddress(norm)) {
			return
		}
		ep.Addr = norm
		key := [2]string{ep.NetworkID, strings.ToLower(norm)}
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
	if hubDNS := normalizeDNSServerAddr(st.DNSAddr); recoverNames && hubDNS != "" {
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

		if len(recoveryDNS) > 0 && selfV4 != "" && (scopedHost == "" && magicHost == "" || IsBareOverlayZone(n.MagicDNSDomain) || IsBareOverlayZone(n.ScopedDomain)) {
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
		if strings.EqualFold(out[i].Addr, out[j].Addr) {
			return out[i].NetworkID < out[j].NetworkID
		}
		return strings.ToLower(out[i].Addr) < strings.ToLower(out[j].Addr)
	})
	return limitNetworks(out, maxAdvertisedEndpoints, func(ep AdvertisedEndpoint) (string, bool) {
		return ep.NetworkID, ep.Manual
	})
}

// defaultLocalHostLabel supplies a local label for explicit overlay name recovery.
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
