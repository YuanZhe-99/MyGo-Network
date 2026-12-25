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

// Ranked returns all deduplicated valid candidates strictly ordered by
// Tier 1 (LocalManual) > Tier 2 (PeerManual) > Tier 3 (Auto), and within each
// tier by verified reachability, lower RTT, and local-before-overlay kind rank.
func (p PeerEndpoints) Ranked() []Candidate {
	seen := map[string]bool{}
	var out []Candidate
	appendUnique := func(c Candidate) {
		norm := netaddr.NormalizeAddress(c.Addr, p.DefaultPort)
		if norm == "" {
			return
		}
		if c.Tier > TierLocalManual && (netaddr.IsInvalidProxyOrReservedAddress(norm) || netaddr.IsBareOverlayZone(norm)) {
			return
		}
		key := strings.ToLower(norm)
		if seen[key] {
			return
		}
		seen[key] = true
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

	// Preserve a valid ActiveAddr fallback if not already represented.
	if active := netaddr.NormalizeAddress(p.ActiveAddr, p.DefaultPort); active != "" && !netaddr.IsInvalidProxyOrReservedAddress(active) && !netaddr.IsBareOverlayZone(active) {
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
// true and ActiveAddr matches a ranked candidate, ActiveAddr is moved to index 0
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
	for i, c := range ranked {
		if strings.EqualFold(c.Addr, active) {
			if i == 0 {
				return ranked
			}
			out := make([]Candidate, 0, len(ranked))
			out = append(out, c)
			out = append(out, ranked[:i]...)
			out = append(out, ranked[i+1:]...)
			return out
		}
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

// ProbeParallel probes all cands concurrently, enforcing strict tier precedence
// (Tier 1 > Tier 2 > Tier 3) with a 1500ms cross-tier grace window and a 150ms
// intra-tier RTT tie-break window.
// Inputs: ctx, candidate list, optional ProbeOptions, and probe callback.
// Returns: ProbeOutcome with the winning candidate and collected endpoint stats, or the last/fatal error.
func ProbeParallel[T any](ctx context.Context, cands []Candidate, opts ProbeOptions, probe ProbeFunc[T]) (ProbeOutcome[T], error) {
	if len(cands) == 0 {
		return ProbeOutcome[T]{}, ErrNoCandidates
	}
	if probe == nil {
		return ProbeOutcome[T]{}, errors.New("endpoints: nil probe function")
	}
	if opts.Timeout <= 0 {
		opts.Timeout = DefaultProbeTimeout
	}
	if opts.CrossTierGrace <= 0 {
		opts.CrossTierGrace = DefaultCrossTierGrace
	}
	if opts.IntraTierGrace <= 0 {
		opts.IntraTierGrace = DefaultIntraTierGrace
	}
	if opts.TailGrace <= 0 {
		opts.TailGrace = DefaultTailGrace
	}

	nowUnix := time.Now().UTC().Unix()
	if len(cands) == 1 {
		c := normalizeCandidateTier(cands[0])
		val, rtt, err := probe(ctx, c)
		if err != nil {
			out := ProbeOutcome[T]{}
			if opts.IsMismatch != nil && opts.IsMismatch(err) {
				out.Mismatched = []string{c.Addr}
			} else if opts.IsFatal == nil || !opts.IsFatal(err) {
				out.Results = []netaddr.Endpoint{{
					Addr:           c.Addr,
					Kind:           c.Kind,
					Source:         c.Source,
					NetworkID:      c.NetworkID,
					Reachable:      false,
					LastVerifiedAt: nowUnix,
				}}
			}
			return out, err
		}
		if rtt < 0 {
			rtt = 0
		}
		return ProbeOutcome[T]{
			Winner: c,
			Value:  val,
			RTTMs:  rtt,
			Results: []netaddr.Endpoint{{
				Addr:           c.Addr,
				Kind:           c.Kind,
				Source:         c.Source,
				NetworkID:      c.NetworkID,
				Reachable:      true,
				RTTMs:          rtt,
				LastVerifiedAt: nowUnix,
			}},
		}, nil
	}

	probeCtx, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()

	type result struct {
		cand Candidate
		val  T
		rtt  int
		err  error
	}
	ch := make(chan result, len(cands))
	pendingByTier := [4]int{}
	for _, raw := range cands {
		c := normalizeCandidateTier(raw)
		pendingByTier[c.Tier]++
		go func(cand Candidate) {
			val, rtt, err := probe(probeCtx, cand)
			if rtt < 0 {
				rtt = 0
			}
			ch <- result{cand: cand, val: val, rtt: rtt, err: err}
		}(c)
	}

	var (
		hasBest      bool
		bestTier     = 4
		bestRTT      int
		bestCand     Candidate
		bestVal      T
		lastErr      error
		probeResults = make([]netaddr.Endpoint, 0, len(cands))
		mismatches   []string
		graceTimer   *time.Timer
		graceCh      <-chan time.Time
		graceMode    int // 0=none, 1=cross-tier, 2=intra-tier, 3=tail
	)
	stopGrace := func() {
		if graceTimer != nil {
			graceTimer.Stop()
			graceTimer = nil
			graceCh = nil
			graceMode = 0
		}
	}
	defer stopGrace()

	hasPendingHigherTier := func(tier int) bool {
		for t := TierLocalManual; t < tier; t++ {
			if pendingByTier[t] > 0 {
				return true
			}
		}
		return false
	}

	remaining := len(cands)
	for remaining > 0 {
		select {
		case res := <-ch:
			remaining--
			pendingByTier[res.cand.Tier]--
			if res.err == nil {
				probeResults = append(probeResults, netaddr.Endpoint{
					Addr:           res.cand.Addr,
					Kind:           res.cand.Kind,
					Source:         res.cand.Source,
					NetworkID:      res.cand.NetworkID,
					Reachable:      true,
					RTTMs:          res.rtt,
					LastVerifiedAt: nowUnix,
				})
				if !hasBest || res.cand.Tier < bestTier || (res.cand.Tier == bestTier && res.rtt < bestRTT) {
					hasBest = true
					bestTier = res.cand.Tier
					bestRTT = res.rtt
					bestCand = res.cand
					bestVal = res.val
				}
			} else {
				if opts.IsFatal != nil && opts.IsFatal(res.err) {
					cancel()
					return ProbeOutcome[T]{}, res.err
				}
				if opts.IsMismatch != nil && opts.IsMismatch(res.err) {
					mismatches = append(mismatches, res.cand.Addr)
				} else {
					probeResults = append(probeResults, netaddr.Endpoint{
						Addr:           res.cand.Addr,
						Kind:           res.cand.Kind,
						Source:         res.cand.Source,
						NetworkID:      res.cand.NetworkID,
						Reachable:      false,
						LastVerifiedAt: nowUnix,
					})
				}
				lastErr = res.err
			}

			if hasBest && remaining > 0 {
				if hasPendingHigherTier(bestTier) {
					if graceMode != 1 {
						stopGrace()
						graceTimer = time.NewTimer(opts.CrossTierGrace)
						graceCh = graceTimer.C
						graceMode = 1
					}
				} else if pendingByTier[bestTier] > 0 {
					if graceMode != 2 {
						stopGrace()
						graceTimer = time.NewTimer(opts.IntraTierGrace)
						graceCh = graceTimer.C
						graceMode = 2
					}
				} else {
					if graceMode != 3 {
						stopGrace()
						graceTimer = time.NewTimer(opts.TailGrace)
						graceCh = graceTimer.C
						graceMode = 3
					}
				}
			}
		case <-graceCh:
			cancel()
			remaining = 0
		}
	}

	if hasBest {
		return ProbeOutcome[T]{
			Winner:     bestCand,
			Value:      bestVal,
			RTTMs:      bestRTT,
			Results:    probeResults,
			Mismatched: mismatches,
		}, nil
	}
	if lastErr == nil {
		lastErr = ctx.Err()
	}
	return ProbeOutcome[T]{
		Results:    probeResults,
		Mismatched: mismatches,
	}, lastErr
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
		if a.Reachable && b.Reachable && a.RTTMs != b.RTTMs && a.RTTMs > 0 && b.RTTMs > 0 {
			return a.RTTMs < b.RTTMs
		}
		ra, rb := netaddr.EndpointKindRank(a.Kind), netaddr.EndpointKindRank(b.Kind)
		if ra != rb {
			return ra < rb
		}
		return strings.ToLower(a.Addr) < strings.ToLower(b.Addr)
	})
}
