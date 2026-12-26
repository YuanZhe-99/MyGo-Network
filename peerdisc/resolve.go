package peerdisc

import (
	"context"
	"net"
	"strconv"
	"strings"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/landisc"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// endpointEvidence keeps network observations separate from application assertions.
func endpointEvidence(network, verified bool, id *ProbedIdentity) Evidence {
	if verified && id != nil {
		if id.AppAuthenticated {
			return EvidenceApplication
		}
		return EvidenceService
	}
	if network {
		return EvidenceNetwork
	}
	return EvidenceHint
}

// ResolveNodeID explicitly requests the current target. Only AllowProbeSweep permits
// probing unknown peers. PassiveOnly or a nil context limits the call to current input and live cache.
func (e *Engine) ResolveNodeID(ctx context.Context, target nodeid.NodeID, client *bridge.Client, in Input) ([]ResolvedEndpoint, error) {
	return e.resolve(ctx, target, client, in, nil)
}

// ResolveAfterFailure performs one targeted refresh without a broad scan or a
// second bridge query. Pass every tried endpoint and the latest input. Call once
// per connection attempt. The result excludes all previously tried paths.
func (e *Engine) ResolveAfterFailure(ctx context.Context, target nodeid.NodeID, client *bridge.Client, in Input, failed []ResolvedEndpoint) ([]ResolvedEndpoint, error) {
	if len(failed) == 0 {
		return nil, ErrPeerNotFound
	}
	in.AllowProbeSweep = false
	return e.resolve(ctx, target, client, in, failed)
}

// resolve replaces superseded observations before ranking current candidates.
func (e *Engine) resolve(parent context.Context, target nodeid.NodeID, client *bridge.Client, in Input, failed []ResolvedEndpoint) ([]ResolvedEndpoint, error) {
	if target.IsZero() {
		return nil, nodeid.ErrZeroNodeID
	}
	if target == e.selfNodeID() {
		return nil, ErrPeerNotFound
	}
	ctx, cancel, gen, _ := e.begin(parent, false)
	defer cancel()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	retry := len(failed) > 0
	excluded := make(map[string]bool)
	for _, ep := range failed {
		if !ep.NodeID.IsZero() && ep.NodeID != target {
			continue
		}
		excluded[pathKey(ep.Channel, ep.NetworkID, ep.PublicNetID, ep.Addr)] = true
	}
	if retry {
		e.rejectPaths(gen, target, excluded, failed)
	}
	if client == nil {
		client = e.cfg.BridgeClient
	}
	active := func() bool { return parent != nil && !in.PassiveOnly && e.active(ctx, gen) }
	if in.DisableBridge {
		client = nil
		in.BridgePeers = nil
	}
	var lanDone chan []landisc.Peer
	if e.lan != nil && in.LANPeers == nil && active() {
		lanDone = make(chan []landisc.Peer, 1)
		go func() {
			lanDone <- e.queryLAN(ctx, gen, target)
		}()
	}
	var results []ResolvedEndpoint
	var fresh []bridge.PeerRecord
	answered := false
	if client != nil && active() {
		queries := []bridge.ResolveQuery{{NodeID: target, Service: e.cfg.Service, Refresh: true}}
		if !retry && e.cfg.Service != "" {
			queries = append(queries, bridge.ResolveQuery{NodeID: target, Refresh: true})
		}
		for i, q := range queries {
			if !active() {
				break
			}
			peers, err := client.Resolve(ctx, q)
			if err != nil {
				continue
			}
			answered = true
			source := "bridge_resolve"
			if i > 0 {
				source = "bridge_resolve_any_service"
			}
			networks, selfIPs := indexHubNetworks(in.HubStatus), collectSelfIPs(in.HubStatus)
			for p := range registrationPaths(peers) {
				if !p.NodeID.IsZero() && p.NodeID != target {
					continue
				}
				eps := e.resolvedFromBridgePeer(p, target, e.candidatePortsForNode(target, nil), networks, selfIPs, source)
				if len(eps) == 0 {
					continue
				}
				fresh = append(fresh, p)
				results = append(results, eps...)
			}
			if len(fresh) > 0 {
				break
			}
		}
	}
	if len(fresh) > 0 {
		in.BridgePeers = fresh
	} else if answered {
		// An authoritative empty result retires stale target registrations.
		// Unknown peers remain eligible only for a caller-authorized sweep.
		for _, p := range in.BridgePeers {
			hi, _ := e.parsePeerHostname(p.Hostname, p.DisplayName)
			if in.AllowProbeSweep && p.NodeID.IsZero() && hi.NodeID.IsZero() {
				fresh = append(fresh, p)
			}
		}
		in.BridgePeers = fresh
	}
	if lanDone != nil {
		select {
		case peers := <-lanDone:
			in.LANPeers = append([]landisc.Peer{}, peers...)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	snap := e.buildSnapshotInternal(in, false)
	for _, p := range snap.Peers {
		if p.NodeID != target {
			continue
		}
		for _, ep := range p.Endpoints {
			if ep.Port == 0 || ep.Channel == ChannelBridge && answered {
				continue
			}
			source := "cache"
			if ep.Channel == ChannelLAN {
				source = "lan_mdns"
			}
			results = append(results, ResolvedEndpoint{
				Addr: ep.Addr, Host: ep.Host, Port: ep.Port, Channel: ep.Channel,
				NetworkID: ep.NetworkID, NetworkName: ep.NetworkName, PublicNetID: ep.PublicNetID,
				NodeID: target, DisplayName: p.DisplayName, Platform: p.Platform, Source: source,
				Verified: ep.Verified, Evidence: ep.Evidence, RTTMs: ep.RTTMs, Meta: cloneStringMap(ep.Meta),
			})
		}
	}
	allowed := func(ch Channel, network, public, addr string) bool {
		return !excluded[pathKey(ch, network, public, addr)]
	}
	if e.cfg.ProbeEndpoint != nil && active() {
		tasks := e.collectTasks(in, target, client)
		keep := tasks[:0]
		for _, t := range tasks {
			if allowed(t.channel, t.networkID, t.publicNetID, t.addr) {
				keep = append(keep, t)
			}
		}
		for _, h := range e.runProbeTasks(ctx, gen, keep, target) {
			t, id := h.task, h.identity
			results = append(results, ResolvedEndpoint{
				Addr: t.addr, Host: t.host, Port: t.port, Channel: t.channel,
				NetworkID: t.networkID, NetworkName: t.networkName, PublicNetID: t.publicNetID,
				NodeID: target, DisplayName: firstNonEmpty(id.DisplayName, t.displayName),
				Platform: firstNonEmpty(id.Platform, t.platform), Source: "probe",
				Verified: true, Evidence: endpointEvidence(false, true, &id),
				RTTMs: firstPositive(id.RTTMs, t.rttMs), Meta: cloneStringMap(id.Meta),
			})
		}
	}
	keep := results[:0]
	for _, ep := range results {
		if allowed(ep.Channel, ep.NetworkID, ep.PublicNetID, ep.Addr) && !e.rejected(ep) {
			keep = append(keep, ep)
		}
	}
	final := finalizeResolved(keep)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if gen.Err() != nil {
		return nil, gen.Err()
	}
	if len(final) == 0 {
		return nil, ErrPeerNotFound
	}
	return final, nil
}

// resolvedFromBridgePeer converts a bridge.PeerRecord into ResolvedEndpoint entries.
func (e *Engine) resolvedFromBridgePeer(
	p bridge.PeerRecord,
	target nodeid.NodeID,
	fallbackPorts []uint16,
	netMap map[string]hubNetInfo,
	selfIPs map[string]bool,
	source string,
) []ResolvedEndpoint {
	ips := cleanPeerIPs(p.IPv4s, p.IPv6s, selfIPs)
	scoped := cleanScopedDomain(p.ScopedDomain)

	// Explicitly targeted NodeID resolution NEVER discards a service via FilterService.
	matchedSvcs, _ := e.matchBridgeServices(p.Services, false)
	hi, hasHost := e.parsePeerHostname(p.Hostname, p.DisplayName)
	if !hi.NodeID.IsZero() && hi.NodeID != target {
		return nil
	}
	if p.NodeID.IsZero() && hi.NodeID != target {
		return nil
	}
	if len(matchedSvcs) == 0 && (len(p.Services) > 0 || hasHost && !e.hostnameServiceMatches(hi.Service)) {
		return nil
	}
	ports := servicePorts(matchedSvcs)
	if len(ports) == 0 {
		if hasHost && hi.Port != 0 {
			ports = []uint16{hi.Port}
		} else if source == "bridge_resolve_any_service" {
			return nil
		} else {
			ports = fallbackPorts
		}
	}
	if len(ports) == 0 {
		return nil
	}

	meta := map[string]string{}
	for _, s := range matchedSvcs {
		for k, v := range s.Meta {
			meta[k] = v
		}
	}
	netID, pubID := bridgeScope(p, netMap)
	info := netMap[netID]

	var out []ResolvedEndpoint
	for _, port := range ports {
		for _, ip := range ips {
			out = append(out, ResolvedEndpoint{
				Addr:        net.JoinHostPort(ip, strconv.Itoa(int(port))),
				Host:        ip,
				Port:        port,
				Channel:     ChannelBridge,
				NetworkID:   netID,
				NetworkName: info.name,
				PublicNetID: pubID,
				NodeID:      target,
				DisplayName: firstNonEmpty(p.DisplayName, p.Hostname),
				Platform:    p.Platform,
				Source:      source,
				Evidence:    endpointEvidence(p.SameHostVerified, false, nil),
				RTTMs:       p.RTTMs,
				Meta:        cloneStringMap(meta),
			})
		}
		if scoped != "" {
			out = append(out, ResolvedEndpoint{
				Addr:        net.JoinHostPort(scoped, strconv.Itoa(int(port))),
				Host:        scoped,
				Port:        port,
				Channel:     ChannelBridge,
				NetworkID:   netID,
				NetworkName: info.name,
				PublicNetID: pubID,
				NodeID:      target,
				DisplayName: firstNonEmpty(p.DisplayName, p.Hostname),
				Platform:    p.Platform,
				Source:      source,
				Evidence:    endpointEvidence(p.SameHostVerified, false, nil),
				RTTMs:       p.RTTMs,
				Meta:        cloneStringMap(meta),
			})
		}
	}
	return out
}

// cleanLANPeerIPs extracts valid, deduplicated LAN addresses from both families.
func cleanLANPeerIPs(lp landisc.Peer, selfIPs map[string]bool, allowLoopback bool) []string {
	raw := append(append([]string(nil), lp.IPv4s...), lp.IPv6s...)
	if len(raw) == 0 && strings.TrimSpace(lp.Host) != "" {
		raw = []string{lp.Host}
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range raw {
		ip := net.ParseIP(strings.TrimSpace(s))
		if ip == nil || !(landisc.IsValidLANIPv4(ip, allowLoopback) || landisc.IsValidLANIPv6(ip, allowLoopback)) {
			continue
		}
		norm := ip.String()
		if selfIPs[norm] || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}
