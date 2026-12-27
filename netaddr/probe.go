package netaddr

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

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
		if isFusionDevice(lower) || IsProxyTUNName(lower) || IsLocalVirtualBridgeName(lower) || isCellularInterface(iface, lower) {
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
	if hasFusionTUN && len(mygoDNSAddrs) == 0 {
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
				if domain, ips := cachedCLI(ctx, KindTailscale, tsCLI); domain != "" || len(ips) > 0 {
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
				if domain, ips := cachedCLI(ctx, KindEasyTier, etCLI); domain != "" || len(ips) > 0 {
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
