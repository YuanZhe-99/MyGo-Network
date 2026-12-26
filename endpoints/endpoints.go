// Package endpoints implements MyGo's 3-tier peer endpoint ranking
// (Tier 1 LocalManual > Tier 2 PeerManual > Tier 3 Auto) and parallel
// grace-window RTT probing.
package endpoints

import (
	"context"
	"errors"
	"sort"
	"strings"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

const (
	// TierLocalManual is the highest-priority tier: user-configured overrides on this device.
	TierLocalManual = 1
	// TierPeerManual is the second-priority tier: manual addresses advertised by the remote peer.
	TierPeerManual = 2
	// TierAuto is the third-priority tier: auto-discovered LAN, mDNS, overlay, and bridge endpoints.
	TierAuto = 3

	// DefaultCrossTierGrace waits up to 1500ms after a lower-tier success so
	// pending Tier 1 or Tier 2 probes can still claim priority.
	DefaultCrossTierGrace = 1500 * time.Millisecond
	// DefaultIntraTierGrace waits up to 150ms after a same-tier success to
	// pick the lowest-RTT endpoint within the winning tier.
	DefaultIntraTierGrace = 150 * time.Millisecond
	// DefaultTailGrace briefly collects finishing probe metadata after the winning tier completes.
	DefaultTailGrace = 80 * time.Millisecond
	// DefaultProbeTimeout bounds a parallel probe wave when no shorter context deadline exists.
	DefaultProbeTimeout = 5 * time.Second
)

// ErrNoCandidates reports that a peer has no valid candidate addresses to probe.
var ErrNoCandidates = errors.New("endpoints: no candidate addresses")

// Candidate represents one ranked peer endpoint ready for sequential or parallel dialing.
type Candidate struct {
	Addr           string `json:"addr"`
	Tier           int    `json:"tier"`
	Kind           string `json:"kind,omitempty"`
	Source         string `json:"source,omitempty"`
	NetworkID      string `json:"network_id,omitempty"`
	Reachable      bool   `json:"reachable,omitempty"`
	RTTMs          int    `json:"rtt_ms,omitempty"`
	LastVerifiedAt int64  `json:"last_verified_at,omitempty"`
}

// PeerEndpoints holds a peer's 3-tier address inputs and last known active state.
type PeerEndpoints struct {
	ActiveAddr  string
	Online      bool
	ManualAddrs []string
	Remote      []netaddr.Endpoint
	DefaultPort string
}

// Tier returns the highest priority tier (1, 2, or 3) assigned to addr on p.
func (p PeerEndpoints) Tier(addr string) int {
	norm := netaddr.NormalizeAddress(addr, p.DefaultPort)
	if norm == "" {
		return TierAuto
	}
	for _, m := range p.ManualAddrs {
		if strings.EqualFold(netaddr.NormalizeAddress(m, p.DefaultPort), norm) {
			return TierLocalManual
		}
	}
	for _, ep := range p.Remote {
		if strings.EqualFold(netaddr.NormalizeAddress(ep.Addr, p.DefaultPort), norm) {
			if netaddr.NormalizeEndpointSource(ep.Source) == netaddr.SourcePeerManual {
				return TierPeerManual
			}
		}
	}
	return TierAuto
}

// Ranked deduplicates by normalized address and NetworkID, ordered by
// Tier 1 (LocalManual) > Tier 2 (PeerManual) > Tier 3 (Auto), and within each
// tier by verified reachability, lower RTT, and local-before-overlay kind rank.
func (p PeerEndpoints) Ranked() []Candidate {
	seen := map[[2]string]bool{}
	active := netaddr.NormalizeAddress(p.ActiveAddr, p.DefaultPort)
	represented := false
	var out []Candidate
	appendUnique := func(c Candidate) {
		norm := netaddr.NormalizeAddress(c.Addr, p.DefaultPort)
		if norm == "" {
			return
		}
		if c.Tier > TierLocalManual && (netaddr.IsInvalidProxyOrReservedAddress(norm) || netaddr.IsBareOverlayZone(norm)) {
			return
		}
		key := [2]string{c.NetworkID, strings.ToLower(norm)}
		if seen[key] {
			return
		}
		seen[key] = true
		represented = represented || strings.EqualFold(norm, active)
		c.Addr = norm
		out = append(out, c)
	}

	// Tier 1: local manual overrides preserve caller order.
	for _, raw := range p.ManualAddrs {
		norm := netaddr.NormalizeAddress(raw, p.DefaultPort)
		if norm == "" {
			continue
		}
		appendUnique(Candidate{
			Addr:   norm,
			Tier:   TierLocalManual,
			Kind:   netaddr.InferEndpointKind(norm),
			Source: netaddr.SourceLocalManual,
		})
	}

	// Partition normalized remote endpoints into Tier 2 and Tier 3.
	remoteNorm := make([]netaddr.Endpoint, 0, len(p.Remote))
	for _, ep := range p.Remote {
		ep.Addr = netaddr.NormalizeAddress(ep.Addr, p.DefaultPort)
		if ep.Addr != "" {
			remoteNorm = append(remoteNorm, ep)
		}
	}
	var t2, t3 []netaddr.Endpoint
	for _, ep := range netaddr.NormalizeEndpoints(remoteNorm) {
		if ep.Source == netaddr.SourcePeerManual {
			t2 = append(t2, ep)
		} else {
			t3 = append(t3, ep)
		}
	}
	sortRemoteTier(t2)
	sortRemoteTier(t3)

	for _, ep := range t2 {
		appendUnique(Candidate{
			Addr:           ep.Addr,
			Tier:           TierPeerManual,
			Kind:           ep.Kind,
			Source:         ep.Source,
			NetworkID:      ep.NetworkID,
			Reachable:      ep.Reachable,
			RTTMs:          ep.RTTMs,
			LastVerifiedAt: ep.LastVerifiedAt,
		})
	}
	for _, ep := range t3 {
		appendUnique(Candidate{
			Addr:           ep.Addr,
			Tier:           TierAuto,
			Kind:           ep.Kind,
			Source:         ep.Source,
			NetworkID:      ep.NetworkID,
			Reachable:      ep.Reachable,
			RTTMs:          ep.RTTMs,
			LastVerifiedAt: ep.LastVerifiedAt,
		})
	}

	// An omitted scoped address cannot become a direct fallback by overflowing the cap.
	if active != "" && !represented {
		for _, ep := range remoteNorm {
			if strings.EqualFold(ep.Addr, active) {
				return out
			}
		}
	}
	// Preserve a valid ActiveAddr fallback if not already represented.
	if active != "" && !represented {
		appendUnique(Candidate{
			Addr:   active,
			Tier:   TierAuto,
			Kind:   netaddr.InferEndpointKind(active),
			Source: netaddr.SourcePeerAuto,
		})
	}
	return out
}

// Effective returns candidates for sequential failover dialing. When p.Online is
// true and ActiveAddr uniquely matches a candidate, it is moved to index 0
// to avoid stalling sequential RPCs on unreachable higher-tier addresses between probes.
func (p PeerEndpoints) Effective() []Candidate {
	ranked := p.Ranked()
	if len(ranked) <= 1 || !p.Online {
		return ranked
	}
	active := netaddr.NormalizeAddress(p.ActiveAddr, p.DefaultPort)
	if active == "" {
		return ranked
	}
	match := -1
	for i, c := range ranked {
		if strings.EqualFold(c.Addr, active) {
			if match >= 0 {
				return ranked
			}
			match = i
		}
	}
	if match > 0 {
		c := ranked[match]
		copy(ranked[1:], ranked[:match])
		ranked[0] = c
	}
	return ranked
}

// ProbeFunc evaluates one candidate endpoint, returning its application payload,
// measured round-trip time in milliseconds, or an error.
type ProbeFunc[T any] func(ctx context.Context, cand Candidate) (T, int, error)

// ProbeOptions configures ProbeParallel grace windows and error classification.
type ProbeOptions struct {
	Timeout        time.Duration
	CrossTierGrace time.Duration
	IntraTierGrace time.Duration
	TailGrace      time.Duration
	// IsFatal returns true when an error should immediately abort all remaining probes (e.g. access revoked).
	IsFatal func(error) bool
	// IsMismatch returns true when an error indicates peer identity/cert mismatch on that candidate.
	IsMismatch func(error) bool
}

// ProbeOutcome captures the winning candidate and collected per-endpoint reachability results.
type ProbeOutcome[T any] struct {
	Winner     Candidate
	Value      T
	RTTMs      int
	Results    []netaddr.Endpoint
	Mismatched []string
}

// normalizeCandidateTier clamps a candidate's Tier into [TierLocalManual, TierAuto].
func normalizeCandidateTier(c Candidate) Candidate {
	if c.Tier < TierLocalManual || c.Tier > TierAuto {
		c.Tier = TierAuto
	}
	return c
}

// sortRemoteTier orders remote endpoints within a single priority tier:
// verified reachable first, unprobed second, verified unreachable last, then lower RTT and kind rank.
func sortRemoteTier(list []netaddr.Endpoint) {
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		score := func(e netaddr.Endpoint) int {
			if e.Reachable {
				return 0
			}
			if e.LastVerifiedAt == 0 {
				return 1
			}
			return 2
		}
		sa, sb := score(a), score(b)
		if sa != sb {
			return sa < sb
		}
		if a.Reachable && b.Reachable && a.RTTMs != b.RTTMs {
			if a.RTTMs <= 0 || b.RTTMs <= 0 {
				return a.RTTMs > 0
			}
			return a.RTTMs < b.RTTMs
		}
		ra, rb := netaddr.EndpointKindRank(a.Kind), netaddr.EndpointKindRank(b.Kind)
		if ra != rb {
			return ra < rb
		}
		if x, y := strings.ToLower(a.Addr), strings.ToLower(b.Addr); x != y {
			return x < y
		}
		return a.NetworkID < b.NetworkID
	})
}
