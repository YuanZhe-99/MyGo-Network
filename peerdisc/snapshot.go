package peerdisc

import (
	"net"
	"strconv"
	"strings"

	"github.com/YuanZhe-99/MyGo-Network/landisc"
)

// hubNetInfo holds quick lookup metadata for one Channel 1 bridge network.
type hubNetInfo struct {
	id          string
	name        string
	kind        string
	publicNetID string
}

// buildSnapshotInternal aggregates all permitted channels purely in memory.
func (e *Engine) buildSnapshotInternal(input Input, applyFilter bool) Snapshot {
	if input.DisableBridge {
		input.BridgePeers = nil
	}
	now := e.now()
	validUntil := now.Add(e.posTTL)
	selfID := e.selfNodeID()
	netMap := indexHubNetworks(input.HubStatus)
	selfIPs := collectSelfIPs(input.HubStatus)

	byKey := map[string]*DiscoveredPeer{}
	var order []string

	mergePeer := func(cand DiscoveredPeer) {
		for i := range cand.Endpoints {
			cand.Endpoints[i].Meta = cloneStringMap(cand.Meta)
		}
		if !selfID.IsZero() && cand.NodeID == selfID {
			return
		}
		key := peerDedupKey(cand)
		if key == "" {
			return
		}
		existing, ok := byKey[key]
		if !ok {
			cp := cloneDiscoveredPeer(cand)
			if cp.NodeIDFormatted == "" && !cp.NodeID.IsZero() {
				cp.NodeIDFormatted = cp.NodeID.Format()
			}
			byKey[key] = &cp
			order = append(order, key)
			return
		}
		mergeDiscoveredPeer(existing, cand)
	}

	// Channel 1: bridge.PeerRecord entries.
	for p := range registrationPaths(input.BridgePeers) {
		if !selfID.IsZero() && p.NodeID == selfID {
			continue
		}
		ips := cleanPeerIPs(p.IPv4s, p.IPv6s, selfIPs)
		scopedDomain := cleanScopedDomain(p.ScopedDomain)
		if len(ips) == 0 && scopedDomain == "" {
			continue
		}

		matchedSvcs, hasAnyNamedSvc := e.matchBridgeServices(p.Services, applyFilter)
		hi, hasHostID := e.parsePeerHostname(p.Hostname, p.DisplayName)
		hostServiceMatches := hasHostID && e.hostnameServiceMatches(hi.Service)
		if len(matchedSvcs) == 0 && (len(p.Services) > 0 || hasHostID && !hostServiceMatches) {
			continue
		}
		if !p.NodeID.IsZero() && !hi.NodeID.IsZero() && hi.NodeID != p.NodeID {
			continue
		}
		var hostPort []uint16
		if hostServiceMatches && hi.Port > 0 {
			hostPort = []uint16{hi.Port}
		}

		nodeID := p.NodeID
		if nodeID.IsZero() && hasHostID {
			nodeID = hi.NodeID
		}
		if !selfID.IsZero() && nodeID == selfID {
			continue
		}

		legacyID := hi.LegacyID
		meta := map[string]string{}
		for _, s := range matchedSvcs {
			for k, v := range s.Meta {
				meta[k] = v
			}
			if legacyID == "" {
				legacyID = firstNonEmpty(s.Meta["kyokai_legacy_id"], s.Meta["legacy_id"])
			}
		}

		// Inspect positive probe cache for any candidate ip:port of this peer.
		var probed *ProbedIdentity
		var probedHost string
		var probedPort uint16
		probeNet, probePublic := bridgeScope(p, netMap)
		probePorts := servicePorts(matchedSvcs)
		if len(probePorts) == 0 {
			probePorts = e.candidatePortsForNode(nodeID, hostPort)
		}
		for _, ip := range ips {
			for _, port := range probePorts {
				if id, ok := e.cachedProbe(probeKey{ChannelBridge, probeNet, probePublic, net.JoinHostPort(ip, strconv.Itoa(int(port))), nodeID}, now, &validUntil); ok {
					if !selfID.IsZero() && id.NodeID == selfID {
						continue
					}
					if e.cfg.Service != "" && id.Service != "" && !e.hostnameServiceMatches(id.Service) {
						continue
					}
					cp := id
					probed = &cp
					probedHost = ip
					probedPort = firstNonZeroPort(id.Port, port)
					break
				}
			}
			if probed != nil {
				break
			}
		}

		probedVerified := probed != nil
		if probed != nil {
			if nodeID.IsZero() && !probed.NodeID.IsZero() {
				nodeID = probed.NodeID
			}
			if legacyID == "" {
				legacyID = probed.LegacyID
			}
			for k, v := range probed.Meta {
				meta[k] = v
			}
		}
		if !selfID.IsZero() && nodeID == selfID {
			continue
		}

		serviceMatched := len(matchedSvcs) > 0 || probedVerified || (hostServiceMatches && hi.Port > 0)
		// Decide whether this Channel 1 peer belongs in the discovery snapshot.
		include := serviceMatched
		if !include && e.cfg.Service == "" && (!nodeID.IsZero() || legacyID != "") {
			include = true
		}
		if !include && !applyFilter && !nodeID.IsZero() {
			include = true
		}
		if !include && !hasAnyNamedSvc && hasHostID {
			// Canonical or legacy hostname match on an unverified official Tailscale/EasyTier peer.
			if hostServiceMatches || hi.Service == "" || (hi.Port == 0 && e.cfg.ProbeEndpoint == nil) {
				include = true
			}
		}
		if !include {
			continue
		}

		displayName := firstNonEmpty(
			func() string {
				if probed != nil {
					return probed.DisplayName
				}
				return ""
			}(),
			p.DisplayName,
			hi.DisplayName,
			p.Hostname,
		)
		platform := firstNonEmpty(
			func() string {
				if probed != nil {
					return probed.Platform
				}
				return ""
			}(),
			p.Platform,
		)

		epPorts := servicePorts(matchedSvcs)
		if len(epPorts) == 0 && probedPort > 0 {
			epPorts = []uint16{probedPort}
		}
		if len(epPorts) == 0 && len(hostPort) > 0 {
			epPorts = hostPort
		}
		if len(epPorts) == 0 {
			epPorts = e.candidatePortsForNode(nodeID, nil)
		}
		primaryPort := uint16(0)
		if len(epPorts) > 0 {
			primaryPort = epPorts[0]
		}

		netIDs := dedupStrings(p.NetworkIDs)
		pubIDs := dedupStrings(p.PublicNetIDs)
		if len(netIDs) == 0 {
			netIDs = []string{""}
		}
		var eps []DiscoveredEndpoint
		for _, netID := range netIDs {
			info := netMap[netID]
			pubID := info.publicNetID
			if pubID == "" && len(pubIDs) == 1 {
				pubID = pubIDs[0]
			}
			for _, ip := range ips {
				port := primaryPort
				verified := ip == probedHost && probedPort > 0 && probeNet == netID && probePublic == pubID
				if verified {
					port = probedPort
				}
				addr := ip
				if port > 0 {
					addr = net.JoinHostPort(ip, strconv.Itoa(int(port)))
				}
				eps = append(eps, DiscoveredEndpoint{
					Addr:         addr,
					Host:         ip,
					Port:         port,
					Channel:      ChannelBridge,
					NetworkID:    netID,
					NetworkName:  info.name,
					NetworkKind:  info.kind,
					PublicNetID:  pubID,
					RTTMs:        p.RTTMs,
					Verified:     verified,
					Evidence:     endpointEvidence(p.SameHostVerified, verified, probed),
					ScopedDomain: scopedDomain,
				})
			}
			if scopedDomain != "" {
				addr := scopedDomain
				if primaryPort > 0 {
					addr = net.JoinHostPort(scopedDomain, strconv.Itoa(int(primaryPort)))
				}
				eps = append(eps, DiscoveredEndpoint{
					Addr:         addr,
					Host:         scopedDomain,
					Port:         primaryPort,
					Channel:      ChannelBridge,
					NetworkID:    netID,
					NetworkName:  info.name,
					NetworkKind:  info.kind,
					PublicNetID:  pubID,
					RTTMs:        p.RTTMs,
					Evidence:     endpointEvidence(p.SameHostVerified, false, nil),
					ScopedDomain: scopedDomain,
				})
			}
		}

		rtt := p.RTTMs
		if probed != nil && probed.RTTMs > 0 && (rtt <= 0 || probed.RTTMs < rtt) {
			rtt = probed.RTTMs
		}

		mergePeer(DiscoveredPeer{
			NodeID:           nodeID,
			LegacyID:         legacyID,
			DisplayName:      displayName,
			Hostname:         strings.TrimSpace(p.Hostname),
			Platform:         strings.TrimSpace(platform),
			SameHostVerified: p.SameHostVerified,
			ProbedVerified:   probedVerified,
			ServiceMatched:   serviceMatched,
			Channels:         []Channel{ChannelBridge},
			NetworkIDs:       nonEmptyStrings(p.NetworkIDs),
			PublicNetIDs:     pubIDs,
			Endpoints:        eps,
			Services:         cloneServices(matchedSvcs),
			Meta:             meta,
			RTTMs:            rtt,
		})
	}

	// Channel 2: StandalonePeer entries from app's built-in no_tun EasyTier networks.
	for _, sp := range input.StandalonePeers {
		ips := cleanPeerIPs(nonEmptySlice(sp.IPv4), nonEmptySlice(sp.IPv6), selfIPs)
		if len(ips) == 0 {
			continue
		}
		hi, hasHostID := e.parsePeerHostname(sp.Hostname, sp.DisplayName)
		nodeID := hi.NodeID
		if !selfID.IsZero() && nodeID == selfID {
			continue
		}
		hostServiceMatches := hasHostID && e.hostnameServiceMatches(hi.Service)
		// If a peer on a shared standalone network explicitly advertises a DIFFERENT
		// service + port via FormatMeshHostname, skip it when filtering for our service.
		if hasHostID && hi.Service != "" && !hostServiceMatches {
			continue
		}

		legacyID := hi.LegacyID
		meta := map[string]string{}

		candPorts := e.candidatePortsForNode(nodeID, e.portsWithMeshHost(hi, sp.Ports))
		var probed *ProbedIdentity
		var probedHost string
		var probedPort uint16
		for _, ip := range ips {
			for _, port := range candPorts {
				if id, ok := e.cachedProbe(probeKey{ChannelStandalone, strings.TrimSpace(sp.NetworkID), strings.TrimSpace(sp.PublicNetID), net.JoinHostPort(ip, strconv.Itoa(int(port))), nodeID}, now, &validUntil); ok {
					if !selfID.IsZero() && id.NodeID == selfID {
						continue
					}
					if e.cfg.Service != "" && id.Service != "" && !e.hostnameServiceMatches(id.Service) {
						continue
					}
					cp := id
					probed = &cp
					probedHost = ip
					probedPort = firstNonZeroPort(id.Port, port)
					break
				}
			}
			if probed != nil {
				break
			}
		}

		probedVerified := probed != nil
		if probed != nil {
			if nodeID.IsZero() && !probed.NodeID.IsZero() {
				nodeID = probed.NodeID
			}
			if legacyID == "" {
				legacyID = probed.LegacyID
			}
			for k, v := range probed.Meta {
				meta[k] = v
			}
		}
		if !selfID.IsZero() && nodeID == selfID {
			continue
		}

		// Channel 2 networks belong to this app, so peers with parsed hostname identity,
		// positive probe, or any peer when no ProbeEndpoint is configured are included.
		if !hasHostID && !probedVerified && e.cfg.ProbeEndpoint != nil && applyFilter {
			continue
		}

		primaryPort := uint16(0)
		if probedPort > 0 {
			primaryPort = probedPort
		} else if len(candPorts) > 0 {
			primaryPort = candPorts[0]
		}

		var eps []DiscoveredEndpoint
		for _, ip := range ips {
			port := primaryPort
			if ip == probedHost && probedPort > 0 {
				port = probedPort
			}
			addr := ip
			if port > 0 {
				addr = net.JoinHostPort(ip, strconv.Itoa(int(port)))
			}
			eps = append(eps, DiscoveredEndpoint{
				Addr:        addr,
				Host:        ip,
				Port:        port,
				Channel:     ChannelStandalone,
				NetworkID:   strings.TrimSpace(sp.NetworkID),
				NetworkName: strings.TrimSpace(sp.NetworkName),
				NetworkKind: "easytier",
				PublicNetID: strings.TrimSpace(sp.PublicNetID),
				Direct:      sp.Direct,
				RTTMs:       sp.RTTMs,
				Verified:    probedVerified && ip == probedHost,
				Evidence:    endpointEvidence(false, probedVerified && ip == probedHost, probed),
			})
		}

		displayName := firstNonEmpty(
			func() string {
				if probed != nil {
					return probed.DisplayName
				}
				return ""
			}(),
			sp.DisplayName,
			hi.DisplayName,
			sp.Hostname,
		)
		platform := firstNonEmpty(
			func() string {
				if probed != nil {
					return probed.Platform
				}
				return ""
			}(),
			sp.Platform,
		)
		rtt := sp.RTTMs
		if probed != nil && probed.RTTMs > 0 && (rtt <= 0 || probed.RTTMs < rtt) {
			rtt = probed.RTTMs
		}

		mergePeer(DiscoveredPeer{
			NodeID:         nodeID,
			LegacyID:       legacyID,
			DisplayName:    displayName,
			Hostname:       strings.TrimSpace(sp.Hostname),
			Platform:       strings.TrimSpace(platform),
			ProbedVerified: probedVerified,
			ServiceMatched: probedVerified || hostServiceMatches || (hasHostID && hi.Service == ""),
			Channels:       []Channel{ChannelStandalone},
			NetworkIDs:     nonEmptySlice(sp.NetworkID),
			PublicNetIDs:   nonEmptySlice(sp.PublicNetID),
			Endpoints:      eps,
			Meta:           meta,
			RTTMs:          rtt,
		})
	}

	// Channel 3: LAN mDNS / DNS-SD peers from managed landisc.Service cache and Input.LANPeers.
	var lanPeers []landisc.Peer
	if e.lan != nil && input.LANPeers == nil {
		lanPeers = append(lanPeers, e.cachedLAN()...)
	}
	if len(input.LANPeers) > 0 {
		lanPeers = append(lanPeers, input.LANPeers...)
	}
	allowLoopback := e.lan != nil && e.lan.AllowLoopback()
	for _, lp := range lanPeers {
		if lp.NodeID.IsZero() || lp.Port == 0 {
			continue
		}
		if !selfID.IsZero() && lp.NodeID == selfID {
			continue
		}
		svcMatch := e.lanServiceMatches(lp.Service)
		if !svcMatch || !lp.ExpiresAt.IsZero() && !now.Before(lp.ExpiresAt) {
			continue
		}
		if applyFilter {
			if e.cfg.FilterLANPeer != nil && !e.cfg.FilterLANPeer(lp) {
				continue
			}
		}
		ips := cleanLANPeerIPs(lp, selfIPs, allowLoopback)
		if !lp.ExpiresAt.IsZero() && lp.ExpiresAt.Before(validUntil) {
			validUntil = lp.ExpiresAt
		}
		if len(ips) == 0 {
			continue
		}
		eps := make([]DiscoveredEndpoint, 0, len(ips))
		for _, ip := range ips {
			eps = append(eps, DiscoveredEndpoint{
				Addr:        net.JoinHostPort(ip, strconv.Itoa(int(lp.Port))),
				Host:        ip,
				Port:        lp.Port,
				Channel:     ChannelLAN,
				NetworkID:   LANNetworkID,
				NetworkName: LANNetworkName,
				NetworkKind: "lan",
				Direct:      true,
				Evidence:    EvidenceHint,
			})
		}
		mergePeer(DiscoveredPeer{
			NodeID:         lp.NodeID,
			DisplayName:    firstNonEmpty(lp.DisplayName, lp.Service),
			Hostname:       strings.TrimSpace(lp.TargetHost),
			Platform:       strings.TrimSpace(lp.Platform),
			ServiceMatched: svcMatch,
			Channels:       []Channel{ChannelLAN},
			NetworkIDs:     []string{LANNetworkID},
			Endpoints:      eps,
			Meta:           cloneStringMap(lp.Meta),
		})
	}

	peers := make([]DiscoveredPeer, 0, len(order))
	for _, k := range order {
		p := byKey[k]
		sortDiscoveredEndpoints(p.Endpoints)
		peers = append(peers, *p)
	}
	sortDiscoveredPeers(peers)

	byNetwork := map[string][]DiscoveredPeer{}
	for _, p := range peers {
		seenNets := map[string]bool{}
		for _, ep := range p.Endpoints {
			if ep.NetworkID == "" {
				continue
			}
			seenNets[ep.NetworkID] = true
		}
		for _, netID := range p.NetworkIDs {
			if netID != "" {
				seenNets[netID] = true
			}
		}
		for netID := range seenNets {
			scoped := cloneDiscoveredPeer(p)
			var netEps []DiscoveredEndpoint
			bestRTT := 0
			for _, ep := range scoped.Endpoints {
				if ep.NetworkID == netID {
					netEps = append(netEps, ep)
					if ep.RTTMs > 0 && (bestRTT == 0 || ep.RTTMs < bestRTT) {
						bestRTT = ep.RTTMs
					}
				}
			}
			if len(netEps) > 0 {
				sortDiscoveredEndpoints(netEps)
				scoped.Endpoints = netEps
				scoped.Meta = cloneStringMap(netEps[0].Meta)
			}
			if bestRTT > 0 {
				scoped.RTTMs = bestRTT
			}
			byNetwork[netID] = append(byNetwork[netID], scoped)
		}
	}
	for netID := range byNetwork {
		sortDiscoveredPeers(byNetwork[netID])
	}

	return Snapshot{
		Peers:       peers,
		ByNetwork:   byNetwork,
		GeneratedAt: now,
		ValidUntil:  validUntil,
	}
}

// peerDedupKey computes the canonical deduplication key for a DiscoveredPeer.
func peerDedupKey(p DiscoveredPeer) string {
	if !p.NodeID.IsZero() {
		return "n:" + p.NodeID.Hex()
	}
	if p.LegacyID != "" {
		return "l:" + p.LegacyID
	}
	if len(p.Endpoints) > 0 && p.Endpoints[0].Host != "" {
		return "e:" + p.Endpoints[0].Host
	}
	return ""
}

// mergeDiscoveredPeer merges src into dst in place while preserving deduplication.
func mergeDiscoveredPeer(dst *DiscoveredPeer, src DiscoveredPeer) {
	if dst.NodeID.IsZero() && !src.NodeID.IsZero() {
		dst.NodeID = src.NodeID
		dst.NodeIDFormatted = src.NodeID.Format()
	}
	if dst.LegacyID == "" {
		dst.LegacyID = src.LegacyID
	}
	if dst.DisplayName == "" || (src.ProbedVerified && src.DisplayName != "") {
		dst.DisplayName = firstNonEmpty(src.DisplayName, dst.DisplayName)
	}
	if dst.Hostname == "" {
		dst.Hostname = src.Hostname
	}
	if dst.Platform == "" {
		dst.Platform = src.Platform
	}
	dst.SameHostVerified = dst.SameHostVerified || src.SameHostVerified
	dst.ProbedVerified = dst.ProbedVerified || src.ProbedVerified
	dst.ServiceMatched = dst.ServiceMatched || src.ServiceMatched
	if src.RTTMs > 0 && (dst.RTTMs <= 0 || src.RTTMs < dst.RTTMs) {
		dst.RTTMs = src.RTTMs
	}

	chanSet := map[Channel]bool{}
	for _, c := range dst.Channels {
		chanSet[c] = true
	}
	for _, c := range src.Channels {
		chanSet[c] = true
	}
	dst.Channels = dst.Channels[:0]
	if chanSet[ChannelBridge] {
		dst.Channels = append(dst.Channels, ChannelBridge)
	}
	if chanSet[ChannelStandalone] {
		dst.Channels = append(dst.Channels, ChannelStandalone)
	}
	if chanSet[ChannelLAN] {
		dst.Channels = append(dst.Channels, ChannelLAN)
	}

	dst.NetworkIDs = dedupStrings(append(dst.NetworkIDs, src.NetworkIDs...))
	dst.PublicNetIDs = dedupStrings(append(dst.PublicNetIDs, src.PublicNetIDs...))

	epSeen := map[string]int{}
	for i, ep := range dst.Endpoints {
		epSeen[endpointKey(ep)] = i
	}
	for _, ep := range src.Endpoints {
		k := endpointKey(ep)
		if idx, exists := epSeen[k]; exists {
			dst.Endpoints[idx].Evidence = max(dst.Endpoints[idx].Evidence, ep.Evidence)
			if ep.Verified {
				dst.Endpoints[idx].Verified = true
			}
			if ep.Direct {
				dst.Endpoints[idx].Direct = true
			}
			if ep.RTTMs > 0 && (dst.Endpoints[idx].RTTMs <= 0 || ep.RTTMs < dst.Endpoints[idx].RTTMs) {
				dst.Endpoints[idx].RTTMs = ep.RTTMs
			}
			continue
		}
		epSeen[k] = len(dst.Endpoints)
		dst.Endpoints = append(dst.Endpoints, ep)
	}

	svcSeen := map[string]bool{}
	for _, s := range dst.Services {
		svcSeen[s.AppID+"|"+s.Service+"|"+strconv.Itoa(int(s.Port))] = true
	}
	for _, s := range src.Services {
		k := s.AppID + "|" + s.Service + "|" + strconv.Itoa(int(s.Port))
		if !svcSeen[k] {
			svcSeen[k] = true
			dst.Services = append(dst.Services, cloneService(s))
		}
	}

	if len(src.Meta) > 0 {
		if dst.Meta == nil {
			dst.Meta = map[string]string{}
		}
		for k, v := range src.Meta {
			if _, exists := dst.Meta[k]; !exists || src.ProbedVerified {
				dst.Meta[k] = v
			}
		}
	}
}
