package peerdisc

import (
	"net"
	"sort"
	"strconv"
	"strings"
)

// pathKey isolates distinct network scopes even when their addresses overlap.
func pathKey(ch Channel, network, public, addr string) string {
	return string(ch) + "|" + strconv.Quote(network) + "|" + strconv.Quote(public) + "|" + addr
}

// endpointKey identifies one discovered path.
func endpointKey(ep DiscoveredEndpoint) string {
	return pathKey(ep.Channel, ep.NetworkID, ep.PublicNetID, ep.Addr)
}

// channelPriorityRank prefers local discovery at the same verification level.
func channelPriorityRank(c Channel) int {
	switch c {
	case ChannelLAN:
		return 0
	case ChannelBridge:
		return 1
	case ChannelStandalone:
		return 2
	default:
		return 3
	}
}

// routeLess applies the same total ordering to display paths and dial candidates.
func routeLess(verifiedA, verifiedB bool, chA, chB Channel, hostA, hostB string, rttA, rttB int, keyA, keyB string) bool {
	if verifiedA != verifiedB {
		return verifiedA
	}
	if a, b := channelPriorityRank(chA), channelPriorityRank(chB); a != b {
		return a < b
	}
	if a, b := net.ParseIP(hostA) != nil, net.ParseIP(hostB) != nil; a != b {
		return a
	}
	if (rttA > 0) != (rttB > 0) {
		return rttA > 0
	}
	if rttA > 0 && rttA != rttB {
		return rttA < rttB
	}
	return keyA < keyB
}

// sortDiscoveredEndpoints orders discovery results for display.
func sortDiscoveredEndpoints(eps []DiscoveredEndpoint) {
	sort.SliceStable(eps, func(i, j int) bool {
		a, b := eps[i], eps[j]
		return routeLess(a.Verified, b.Verified, a.Channel, b.Channel, a.Host, b.Host, a.RTTMs, b.RTTMs, endpointKey(a), endpointKey(b))
	})
}

// peerHasVerifiedEndpoint checks only evidence on the displayed paths.
func peerHasVerifiedEndpoint(p DiscoveredPeer) bool {
	for _, ep := range p.Endpoints {
		if ep.Verified {
			return true
		}
	}
	return false
}

// sortDiscoveredPeers groups peers by service verification and name.
func sortDiscoveredPeers(peers []DiscoveredPeer) {
	sort.SliceStable(peers, func(i, j int) bool {
		a, b := peers[i], peers[j]
		aVer := peerHasVerifiedEndpoint(a)
		bVer := peerHasVerifiedEndpoint(b)
		if aVer != bVer {
			return aVer
		}
		aName := strings.ToLower(firstNonEmpty(a.DisplayName, a.Hostname, a.NodeID.Hex()))
		bName := strings.ToLower(firstNonEmpty(b.DisplayName, b.Hostname, b.NodeID.Hex()))
		if aName != bName {
			return aName < bName
		}
		return a.NodeID.Hex() < b.NodeID.Hex()
	})
}

// finalizeResolved deduplicates paths and ranks candidates for dialing.
func finalizeResolved(in []ResolvedEndpoint) []ResolvedEndpoint {
	if len(in) == 0 {
		return nil
	}
	byKey := map[string]ResolvedEndpoint{}
	for _, ep := range in {
		k := pathKey(ep.Channel, ep.NetworkID, ep.PublicNetID, ep.Addr)
		if cur, ok := byKey[k]; ok {
			if ep.Evidence > cur.Evidence {
				byKey[k] = ep
			} else if ep.Evidence == cur.Evidence && ep.RTTMs > 0 && (cur.RTTMs <= 0 || ep.RTTMs < cur.RTTMs) {
				byKey[k] = ep
			}
			continue
		}
		byKey[k] = ep
	}
	out := make([]ResolvedEndpoint, 0, len(byKey))
	for _, ep := range byKey {
		out = append(out, ep)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return routeLess(a.Verified, b.Verified, a.Channel, b.Channel, a.Host, b.Host, a.RTTMs, b.RTTMs, pathKey(a.Channel, a.NetworkID, a.PublicNetID, a.Addr), pathKey(b.Channel, b.NetworkID, b.PublicNetID, b.Addr))
	})
	return out
}
