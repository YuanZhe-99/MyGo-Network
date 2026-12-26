package landisc

import (
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// lease keeps addresses and their expiry separate from the instance lifetime.
type lease struct {
	Peer
	scope string
	until map[string]time.Time
}

// refresh removes expired addresses and promotes the next usable endpoint.
func (l *lease) refresh(now time.Time) bool {
	if !now.Before(l.ExpiresAt) {
		return false
	}
	expired := func(ip string) bool { return !now.Before(l.until[ip]) }
	l.IPv4s = slices.DeleteFunc(l.IPv4s, expired)
	l.IPv6s = slices.DeleteFunc(l.IPv6s, expired)
	switch {
	case len(l.IPv4s) > 0:
		l.Host = l.IPv4s[0]
	case len(l.IPv6s) > 0:
		l.Host = l.IPv6s[0]
	default:
		return false
	}
	l.Addr = net.JoinHostPort(l.Host, strconv.Itoa(int(l.Port)))
	return true
}

// ClearCache removes all cached LAN peers in memory.
func (s *Service) ClearCache() {
	s.cacheMu.Lock()
	clear(s.peers)
	s.cacheMu.Unlock()
}

// pruneLinks retires unreachable leases after a network change.
func (s *Service) pruneLinks(links []LANInterface) {
	byScope := map[string][]LANInterface{}
	for _, link := range links {
		byScope[link.scope()] = append(byScope[link.scope()], link)
	}
	changed := false
	now := s.now()
	s.cacheMu.Lock()
	for key, l := range s.peers {
		local := byScope[l.scope]
		for address := range l.until {
			if len(local) == 0 || !onLink(net.ParseIP(address), local) {
				delete(l.until, address)
				changed = true
			}
		}
		if !l.refresh(now) {
			delete(s.peers, key)
		} else {
			s.peers[key] = l
		}
	}
	s.cacheMu.Unlock()
	if changed {
		s.notifyPeerChange()
	}
}

// Peers returns a snapshot of currently cached, non-expired LAN peers in O(N)
// with zero network I/O. Passing an empty serviceFilter returns all services.
func (s *Service) Peers(serviceFilter string) []Peer {
	now := s.now()
	filter := strings.TrimSpace(serviceFilter)

	s.cacheMu.Lock()
	best := make(map[string]lease)
	for k, p := range s.peers {
		if !p.refresh(now) {
			delete(s.peers, k)
			continue
		}
		s.peers[k] = p
		key := peerCacheKey(p.Service, p.NodeID)
		if prev, ok := best[key]; !ok || p.SeenAt.After(prev.SeenAt) || p.SeenAt.Equal(prev.SeenAt) && p.scope < prev.scope {
			best[key] = p
		}
	}
	out := make([]Peer, 0, len(best))
	for _, p := range best {
		if filter != "" && !strings.EqualFold(p.Service, filter) {
			continue
		}
		out = append(out, clonePeer(p.Peer))
	}
	s.cacheMu.Unlock()

	sortPeers(out)
	return out
}

// ingestResponse parses a DNS/mDNS response message, applying TTL=0 goodbye evictions
// and updating the in-memory LAN peer cache with proxy-clean validated peers.
func (s *Service) ingestResponse(msg Message, srcIP net.IP, localIfaces []LANInterface) ([]Peer, bool) {
	recs := msg.AllRecords()
	if len(recs) == 0 {
		return nil, false
	}

	// instanceAcc joins records for one DNS-SD instance within this packet.
	type instanceAcc struct {
		srv       *ResourceRecord
		txt       *ResourceRecord
		goodbye   bool
		minPosTTL uint32
	}

	byInst := map[string]*instanceAcc{}
	getInst := func(raw string) *instanceAcc {
		norm := normalizeDNSName(raw)
		if !strings.HasSuffix(norm, "."+ServiceDomain) {
			return nil
		}
		acc, ok := byInst[norm]
		if !ok {
			acc = &instanceAcc{}
			byInst[norm] = acc
		}
		return acc
	}

	addresses := map[string][]ResourceRecord{}
	for _, rr := range recs {
		if (rr.Class & 0x7fff) != ClassIN {
			continue
		}
		name := normalizeDNSName(rr.Name)
		switch rr.Type {
		case TypePTR:
			if name != ServiceDomain {
				continue
			}
			if acc := getInst(rr.Target); acc != nil {
				if rr.TTL == 0 {
					acc.goodbye = true
				} else if acc.minPosTTL == 0 || rr.TTL < acc.minPosTTL {
					acc.minPosTTL = rr.TTL
				}
			}
		case TypeSRV:
			if acc := getInst(name); acc != nil {
				cp := rr
				acc.srv = &cp
				if rr.TTL == 0 {
					acc.goodbye = true
				} else if acc.minPosTTL == 0 || rr.TTL < acc.minPosTTL {
					acc.minPosTTL = rr.TTL
				}
			}
		case TypeTXT:
			if acc := getInst(name); acc != nil {
				cp := rr
				acc.txt = &cp
				if rr.TTL == 0 {
					acc.goodbye = true
				} else if acc.minPosTTL == 0 || rr.TTL < acc.minPosTTL {
					acc.minPosTTL = rr.TTL
				}
			}
		case TypeA, TypeAAAA:
			addresses[name] = append(addresses[name], rr)
		}
	}

	scope := ""
	if len(localIfaces) > 0 {
		scope = localIfaces[0].scope()
	}
	if len(byInst) == 0 {
		for host := range addresses {
			if _, _, ok := ParseInstanceName(strings.TrimSuffix(host, ".local.") + "." + ServiceDomain); !ok {
				delete(addresses, host)
			}
		}
		if len(addresses) == 0 {
			return nil, false
		}
		return s.updateAddresses(scope, addresses, localIfaces)
	}
	selfID := s.selfNodeID()
	now := s.now()
	var updated []Peer
	changed := false

	s.cacheMu.Lock()
	for instName, acc := range byInst {
		if acc.goodbye {
			for k, existing := range s.peers {
				if existing.scope == scope && strings.EqualFold(existing.Instance, instName) && (acc.srv == nil || acc.srv.Port == existing.Port) {
					delete(s.peers, k)
					changed = true
				}
			}
			continue
		}
		if acc.srv == nil || acc.txt == nil || acc.srv.Port == 0 {
			continue
		}
		parsed, ok := parseTXTRecords(acc.txt.TXT)
		if !ok {
			continue
		}
		// Cross-check instance NodeID if instance follows "<svc>-<16hex>._mygo._tcp.local."
		if _, instID, hasInstID := ParseInstanceName(instName); hasInstID && instID != parsed.NodeID {
			continue
		}
		if !selfID.IsZero() && parsed.NodeID == selfID {
			continue
		}

		targetName := normalizeDNSName(acc.srv.Target)
		var rawIPs []net.IP
		until := map[string]time.Time{}
		for _, rr := range addresses[targetName] {
			if rr.TTL == 0 {
				rawIPs = append(rawIPs, nil)
				continue
			}
			ip := recordIP(rr)
			rawIPs = append(rawIPs, ip)
			until[ip.String()] = now.Add(time.Duration(rr.TTL) * time.Second)
		}
		selectedIPs := selectPeerIPs(rawIPs, srcIP, localIfaces, s.cfg.AllowLoopback)
		if len(selectedIPs) == 0 {
			continue
		}

		ttlSec := acc.minPosTTL
		if ttlSec == 0 {
			ttlSec = DefaultTTLSeconds
		}
		ttlDur := time.Duration(ttlSec) * time.Second
		if s.cacheTTL > 0 && ttlDur > s.cacheTTL {
			ttlDur = s.cacheTTL
		}

		var ipv4Strs, ipv6Strs []string
		for _, ip := range selectedIPs {
			if ip.To4() != nil {
				ipv4Strs = append(ipv4Strs, ip.String())
			} else {
				ipv6Strs = append(ipv6Strs, ip.String())
			}
			if len(rawIPs) == 0 {
				until[ip.String()] = now.Add(ttlDur)
			}
		}
		peer := Peer{
			NodeID:      parsed.NodeID,
			Service:     parsed.Service,
			AppID:       parsed.AppID,
			DisplayName: parsed.DisplayName,
			Platform:    parsed.Platform,
			IPv4s:       ipv4Strs,
			IPv6s:       ipv6Strs,
			Port:        acc.srv.Port,
			TargetHost:  targetName,
			Instance:    instName,
			Meta:        cloneStringMap(parsed.Meta),
			TTLSeconds:  ttlSec,
			SeenAt:      now,
			ExpiresAt:   now.Add(ttlDur),
		}

		key := peerCacheKey(peer.Service, peer.NodeID) + "|" + scope
		prev, existed := s.peers[key]
		// A and AAAA are independent RRsets and can arrive in separate packets.
		if existed && prev.TargetHost == peer.TargetHost && prev.Port == peer.Port && now.Before(prev.ExpiresAt) {
			for _, addr := range append(slices.Clone(prev.IPv4s), prev.IPv6s...) {
				ip := net.ParseIP(addr)
				v4 := ip.To4() != nil
				if !now.Before(prev.until[addr]) || !onLink(ip, localIfaces) || slices.ContainsFunc(addresses[targetName], func(rr ResourceRecord) bool { return (rr.Type == TypeA) == v4 }) {
					continue
				}
				until[addr] = prev.until[addr]
				if v4 && !slices.Contains(peer.IPv4s, addr) {
					peer.IPv4s = append(peer.IPv4s, addr)
				} else if !v4 && !slices.Contains(peer.IPv6s, addr) {
					peer.IPv6s = append(peer.IPv6s, addr)
				}
			}
		}
		next := lease{Peer: peer, scope: scope, until: until}
		if !next.refresh(now) {
			continue
		}
		peer = next.Peer
		s.peers[key] = next
		if !existed || !peersEqualSemantically(prev.Peer, peer) {
			changed = true
		}
		updated = append(updated, clonePeer(peer))
	}
	s.cacheMu.Unlock()

	return updated, changed
}

// updateAddresses applies standalone cache-flush and goodbye records to known targets.
func (s *Service) updateAddresses(scope string, addresses map[string][]ResourceRecord, links []LANInterface) ([]Peer, bool) {
	now := s.now()
	var updated []Peer
	changed := false
	s.cacheMu.Lock()
	defer s.cacheMu.Unlock()
	for key, l := range s.peers {
		rs := addresses[l.TargetHost]
		if l.scope != scope || len(rs) == 0 {
			continue
		}
		before := clonePeer(l.Peer)
		for _, rr := range rs {
			if rr.TTL > 0 && rr.CacheFlush && validLANIP(recordIP(rr), s.cfg.AllowLoopback) && onLink(recordIP(rr), links) {
				if rr.Type == TypeA {
					for _, ip := range l.IPv4s {
						delete(l.until, ip)
					}
					l.IPv4s = nil
				} else {
					for _, ip := range l.IPv6s {
						delete(l.until, ip)
					}
					l.IPv6s = nil
				}
			}
		}
		for _, rr := range rs {
			ip := recordIP(rr)
			addr := ip.String()
			if rr.TTL == 0 {
				delete(l.until, addr)
				continue
			}
			if !validLANIP(ip, s.cfg.AllowLoopback) || !onLink(ip, links) {
				continue
			}
			list := &l.IPv4s
			if rr.Type == TypeAAAA {
				list = &l.IPv6s
			}
			if !slices.Contains(*list, addr) {
				*list = append(*list, addr)
			}
			l.until[addr] = now.Add(time.Duration(rr.TTL) * time.Second)
		}
		if !l.refresh(now) {
			delete(s.peers, key)
			changed = true
			continue
		}
		s.peers[key] = l
		if !peersEqualSemantically(before, l.Peer) {
			changed = true
			updated = append(updated, clonePeer(l.Peer))
		}
	}
	return updated, changed
}

// recordIP extracts an address from an A or AAAA record.
func recordIP(rr ResourceRecord) net.IP {
	if rr.Type == TypeAAAA {
		return rr.IPv6
	}
	return rr.IPv4
}

// peerCacheKey separates services advertised by the same node.
func peerCacheKey(service string, id nodeid.NodeID) string {
	return strings.ToLower(strings.TrimSpace(service)) + "|" + id.Hex()
}

// peersEqualSemantically ignores lease renewal timestamps.
func peersEqualSemantically(a, b Peer) bool {
	if a.NodeID != b.NodeID || a.Service != b.Service || a.AppID != b.AppID ||
		a.DisplayName != b.DisplayName || a.Platform != b.Platform ||
		a.Host != b.Host || a.Port != b.Port || len(a.IPv4s) != len(b.IPv4s) ||
		!slices.Equal(a.IPv6s, b.IPv6s) || a.TargetHost != b.TargetHost || len(a.Meta) != len(b.Meta) {
		return false
	}
	for i := range a.IPv4s {
		if a.IPv4s[i] != b.IPv4s[i] {
			return false
		}
	}
	for k, v := range a.Meta {
		if b.Meta[k] != v {
			return false
		}
	}
	return true
}

// sortPeers produces stable display ordering.
func sortPeers(peers []Peer) {
	sort.SliceStable(peers, func(i, j int) bool {
		a, b := peers[i], peers[j]
		aName := strings.ToLower(firstNonEmptyStr(a.DisplayName, a.Service, a.NodeID.Hex()))
		bName := strings.ToLower(firstNonEmptyStr(b.DisplayName, b.Service, b.NodeID.Hex()))
		if aName != bName {
			return aName < bName
		}
		if a.Service != b.Service {
			return a.Service < b.Service
		}
		return a.NodeID.Hex() < b.NodeID.Hex()
	})
}

// firstNonEmptyStr returns the first nonblank display field.
func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// cloneAdvertisement isolates the caller's metadata.
func cloneAdvertisement(ad Advertisement) Advertisement {
	cp := ad
	cp.Meta = cloneStringMap(ad.Meta)
	return cp
}

// clonePeer isolates cached addresses and metadata.
func clonePeer(p Peer) Peer {
	cp := p
	cp.IPv6s = slices.Clone(p.IPv6s)
	if len(p.IPv4s) > 0 {
		cp.IPv4s = append([]string(nil), p.IPv4s...)
	}
	cp.Meta = cloneStringMap(p.Meta)
	return cp
}

// cloneStringMap copies metadata with canonical empty representation.
func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
