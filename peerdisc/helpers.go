package peerdisc

import (
	"net"
	"strings"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// lanServiceMatches reports whether a landisc.Peer service name matches this Engine's Service/ServiceAliases.
func (e *Engine) lanServiceMatches(svc string) bool {
	if e.cfg.Service == "" && len(e.cfg.ServiceAliases) == 0 {
		return true
	}
	clean := strings.ToLower(strings.TrimSpace(svc))
	if clean == "" {
		return false
	}
	if strings.EqualFold(clean, e.cfg.Service) {
		return true
	}
	for _, alias := range e.cfg.ServiceAliases {
		if strings.EqualFold(clean, strings.TrimSpace(alias)) {
			return true
		}
	}
	return false
}

// hostnameServiceMatches reports whether a parsed hostname service tag belongs to this Engine's Service.
func (e *Engine) hostnameServiceMatches(parsedSvc string) bool {
	if len(e.serviceTokens) == 0 {
		return true
	}
	clean := strings.ToLower(strings.TrimSpace(parsedSvc))
	if clean == "" {
		return true
	}
	if _, ok := e.serviceTokens[clean]; ok {
		return true
	}
	if pref := sanitizeMeshServicePrefix(clean); pref != "" {
		if _, ok := e.serviceTokens[pref]; ok {
			return true
		}
	}
	return false
}

// portsWithMeshHost prefers a current service advertisement over saved ports.
func (e *Engine) portsWithMeshHost(hi HostIdentity, fallback []uint16) []uint16 {
	if hi.Port > 0 && e.hostnameServiceMatches(hi.Service) {
		return []uint16{hi.Port}
	}
	return fallback
}

// registrationPaths keeps each advertised port paired with its own service metadata.
// A record without registrations remains available for legacy hostname discovery.
func registrationPaths(peers []bridge.PeerRecord) func(func(bridge.PeerRecord) bool) {
	return func(yield func(bridge.PeerRecord) bool) {
		for _, p := range bridge.SplitPeerPaths(peers) {
			if len(p.Services) <= 1 {
				if !yield(p) {
					return
				}
				continue
			}
			all := p.Services
			for i := range all {
				p.Services = all[i : i+1 : i+1]
				if !yield(p) {
					return
				}
			}
		}
	}
}

// matchBridgeServices selects bridge services matching Config.Service and (optionally) Config.FilterService.
// Returns matched services and whether any service matched Config.Service prior to FilterService.
func (e *Engine) matchBridgeServices(svcs []bridge.ServiceRegistration, applyFilter bool) ([]bridge.ServiceRegistration, bool) {
	var out []bridge.ServiceRegistration
	sawNamed := false
	for _, s := range svcs {
		if e.cfg.Service != "" && !strings.EqualFold(strings.TrimSpace(s.Service), e.cfg.Service) {
			continue
		}
		sawNamed = true
		if applyFilter && e.cfg.FilterService != nil && !e.cfg.FilterService(s) {
			continue
		}
		out = append(out, s)
	}
	return out, sawNamed
}

// parsePeerHostname parses raw hostname (falling back to displayName if hostname is empty)
// using ParseMeshHostname and optional Config.ParseCustomHostname.
func (e *Engine) parsePeerHostname(hostname, displayName string) (HostIdentity, bool) {
	primary := strings.TrimSpace(hostname)
	if primary == "" {
		primary = strings.TrimSpace(displayName)
	}
	if primary == "" {
		return HostIdentity{}, false
	}
	hi, ok := ParseMeshHostname(primary)
	if e.cfg.ParseCustomHostname != nil {
		if custom, cok := e.cfg.ParseCustomHostname(primary); cok {
			if !ok {
				return custom, true
			}
			if hi.NodeID.IsZero() && !custom.NodeID.IsZero() {
				hi.NodeID = custom.NodeID
			}
			if hi.Port == 0 && custom.Port > 0 {
				hi.Port = custom.Port
			}
			if hi.LegacyID == "" && custom.LegacyID != "" {
				hi.LegacyID = custom.LegacyID
			}
			if hi.DisplayName == "" && custom.DisplayName != "" {
				hi.DisplayName = custom.DisplayName
			}
			if hi.Service == "" && custom.Service != "" {
				hi.Service = custom.Service
			}
			if hi.Kind == "" && custom.Kind != "" {
				hi.Kind = custom.Kind
			}
		}
	}
	return hi, ok
}

// candidatePortsForNode uses legacy fallback ports only without an advertised port.
func (e *Engine) candidatePortsForNode(id nodeid.NodeID, explicit []uint16) []uint16 {
	if ports := dedupPorts(explicit); len(ports) > 0 {
		return ports
	}
	var dynamic []uint16
	if !id.IsZero() && e.cfg.PortsForNodeID != nil {
		dynamic = e.cfg.PortsForNodeID(id)
	}
	return dedupPorts(explicit, dynamic, e.cfg.DefaultPorts)
}

// selfNodeID returns the local NodeID from Config.SelfNodeID or zero if unset.
func (e *Engine) selfNodeID() nodeid.NodeID {
	if e.cfg.SelfNodeID == nil {
		return nodeid.NodeID{}
	}
	return e.cfg.SelfNodeID()
}

// indexHubNetworks indexes HubStatus.Networks by ID.
func indexHubNetworks(st *bridge.Status) map[string]hubNetInfo {
	out := map[string]hubNetInfo{}
	if st == nil {
		return out
	}
	for _, n := range st.Networks {
		if n.ID == "" {
			continue
		}
		out[n.ID] = hubNetInfo{
			id:          n.ID,
			name:        n.Name,
			kind:        n.Kind,
			publicNetID: n.PublicNetID,
		}
	}
	return out
}

// collectSelfIPs returns normalized self overlay IP strings from HubStatus.
func collectSelfIPs(st *bridge.Status) map[string]bool {
	out := map[string]bool{}
	if st == nil {
		return out
	}
	for _, n := range st.Networks {
		if ip := net.ParseIP(strings.TrimSpace(n.SelfIPv4)); ip != nil {
			out[ip.String()] = true
		}
		if ip := net.ParseIP(strings.TrimSpace(n.SelfIPv6)); ip != nil {
			out[ip.String()] = true
		}
	}
	return out
}

// cleanPeerIPs returns sanitized, deduplicated IPv4-first overlay IP strings excluding self,
// loopback, Fake-IP, link-local, and EasyTier Fusion sentinel addresses.
func cleanPeerIPs(ipv4s, ipv6s []string, selfIPs map[string]bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if idx := strings.IndexByte(s, '/'); idx > 0 {
			s = s[:idx]
		}
		ip := net.ParseIP(s)
		if ip == nil || ip.IsLoopback() || netaddr.IsInvalidProxyOrReservedIP(ip) {
			return
		}
		norm := ip.String()
		if selfIPs[norm] || seen[norm] {
			return
		}
		seen[norm] = true
		out = append(out, norm)
	}
	for _, s := range ipv4s {
		add(s)
	}
	for _, s := range ipv6s {
		add(s)
	}
	return out
}

// cleanScopedDomain normalizes a scoped overlay FQDN while rejecting bare zone suffixes.
func cleanScopedDomain(raw string) string {
	s := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if s == "" || netaddr.IsBareOverlayZone(s) {
		return ""
	}
	return s
}

// servicePorts extracts deduplicated non-zero ports from ServiceRegistrations.
func servicePorts(svcs []bridge.ServiceRegistration) []uint16 {
	seen := map[uint16]bool{}
	var out []uint16
	for _, s := range svcs {
		if s.Port > 0 && !seen[s.Port] {
			seen[s.Port] = true
			out = append(out, s.Port)
		}
	}
	return out
}

// dedupPorts concatenates and deduplicates non-zero port slices preserving order.
func dedupPorts(groups ...[]uint16) []uint16 {
	seen := map[uint16]bool{}
	var out []uint16
	for _, g := range groups {
		for _, p := range g {
			if p > 0 && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// dedupStrings preserves the first occurrence of each trimmed nonempty value.
func dedupStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		t := strings.TrimSpace(s)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

// nonEmptyStrings normalizes network identifiers for presentation.
func nonEmptyStrings(in []string) []string {
	return dedupStrings(in)
}

// nonEmptySlice turns an optional address into a list.
func nonEmptySlice(s string) []string {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil
	}
	return []string{t}
}

// firstNonEmpty selects the first nonblank value.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

// firstPositive selects the first available positive measurement.
func firstPositive(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

// firstNonZeroPort selects the preferred port when available.
func firstNonZeroPort(a, b uint16) uint16 {
	if a > 0 {
		return a
	}
	return b
}

// cloneStringMap isolates mutable metadata from cached state.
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

// cloneService copies one service registration and its metadata.
func cloneService(s bridge.ServiceRegistration) bridge.ServiceRegistration {
	cp := s
	if len(s.Protos) > 0 {
		cp.Protos = append([]string(nil), s.Protos...)
	}
	cp.Meta = cloneStringMap(s.Meta)
	return cp
}

// cloneServices copies all registrations into an independent list.
func cloneServices(in []bridge.ServiceRegistration) []bridge.ServiceRegistration {
	if len(in) == 0 {
		return nil
	}
	out := make([]bridge.ServiceRegistration, len(in))
	for i, s := range in {
		out[i] = cloneService(s)
	}
	return out
}

// cloneProbedIdentity copies a callback result before caching or sharing it.
func cloneProbedIdentity(in ProbedIdentity) ProbedIdentity {
	cp := in
	cp.Meta = cloneStringMap(in.Meta)
	return cp
}

// cloneDiscoveredPeer copies peer data including nested collections.
func cloneDiscoveredPeer(p DiscoveredPeer) DiscoveredPeer {
	cp := p
	if len(p.Channels) > 0 {
		cp.Channels = append([]Channel(nil), p.Channels...)
	}
	if len(p.NetworkIDs) > 0 {
		cp.NetworkIDs = append([]string(nil), p.NetworkIDs...)
	}
	if len(p.PublicNetIDs) > 0 {
		cp.PublicNetIDs = append([]string(nil), p.PublicNetIDs...)
	}
	if len(p.Endpoints) > 0 {
		cp.Endpoints = append([]DiscoveredEndpoint(nil), p.Endpoints...)
		for i := range cp.Endpoints {
			cp.Endpoints[i].Meta = cloneStringMap(cp.Endpoints[i].Meta)
		}
	}
	cp.Services = cloneServices(p.Services)
	cp.Meta = cloneStringMap(p.Meta)
	return cp
}

// cloneSnapshot copies the full peer list and all network views.
func cloneSnapshot(s Snapshot) Snapshot {
	out := Snapshot{
		Peers:       make([]DiscoveredPeer, len(s.Peers)),
		ByNetwork:   make(map[string][]DiscoveredPeer, len(s.ByNetwork)),
		GeneratedAt: s.GeneratedAt,
		ValidUntil:  s.ValidUntil,
	}
	for i, p := range s.Peers {
		out.Peers[i] = cloneDiscoveredPeer(p)
	}
	for k, list := range s.ByNetwork {
		cp := make([]DiscoveredPeer, len(list))
		for i, p := range list {
			cp[i] = cloneDiscoveredPeer(p)
		}
		out.ByNetwork[k] = cp
	}
	return out
}
