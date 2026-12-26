package bridge

import (
	"strconv"
	"strings"
)

// WithLoopbackTCP derives an arbitration view for one registered listener known
// to accept IPv4 loopback connections. Pass the original hub snapshot each time.
// The read-only result leaves virtual accept and system routing capabilities unchanged.
func WithLoopbackTCP(st *Status, port uint16) *Status {
	if st == nil || port == 0 {
		return st
	}
	out := st
	want := strconv.Itoa(int(port))
	for i, n := range st.Networks {
		if !n.Connected || !n.CapabilitiesKnown || !n.ScopedSOCKS5 || n.InboundTCP || n.LoopbackTCPPorts == "" {
			continue
		}
		for p := range strings.SplitSeq(n.LoopbackTCPPorts, ",") {
			if p != want {
				continue
			}
			if out == st {
				out = cloneStatusPtr(st)
			}
			out.Networks[i].InboundTCP = true
			break
		}
	}
	return out
}

// PeerPath binds service advertisements to a single network and its actual addresses.
// It is optional on v1. A path without services never inherits a sibling path's port.
type PeerPath struct {
	NetworkID    string                `json:"network_id"`
	PublicNetID  string                `json:"public_net_id,omitempty"`
	Hostname     string                `json:"hostname,omitempty"`
	IPv4         string                `json:"ipv4,omitempty"`
	IPv6         string                `json:"ipv6,omitempty"`
	ScopedDomain string                `json:"scoped_domain,omitempty"`
	RTTMs        int                   `json:"rtt_ms,omitempty"`
	Services     []ServiceRegistration `json:"services,omitempty"`
}

// SplitPeerPaths returns read-only records suitable for legacy consumers.
// Without path evidence a flat multi-network record has unknown ownership.
func SplitPeerPaths(peers []PeerRecord) []PeerRecord {
	out := make([]PeerRecord, 0, len(peers))
	for _, p := range peers {
		if len(p.Paths) == 0 {
			if len(p.NetworkIDs) > 1 || len(p.PublicNetIDs) > 1 {
				p.NetworkIDs = nil
				p.PublicNetIDs = nil
			}
			out = append(out, p)
			continue
		}
		for _, path := range p.Paths {
			if path.NetworkID == "" {
				continue
			}
			item := p
			item.Paths = nil
			item.NetworkIDs = []string{path.NetworkID}
			item.PublicNetIDs = nil
			if path.PublicNetID != "" {
				item.PublicNetIDs = []string{path.PublicNetID}
			}
			item.IPv4s = nil
			item.IPv6s = nil
			if path.IPv4 != "" {
				item.IPv4s = []string{path.IPv4}
			}
			if path.IPv6 != "" {
				item.IPv6s = []string{path.IPv6}
			}
			item.ScopedDomain = path.ScopedDomain
			item.Hostname = path.Hostname
			item.Services = path.Services
			item.RTTMs = path.RTTMs
			out = append(out, item)
		}
	}
	return out
}

// SupportsInboundTCP reports whether the hub has a virtual TCP acceptor for this caller.
func SupportsInboundTCP(st Status) bool {
	return DataplaneNeedsInboundForward(st) && hasCapability(st, CapabilityListenTCP)
}
