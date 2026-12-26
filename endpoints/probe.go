package endpoints

import (
	"context"
	"errors"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

const (
	// DefaultMaxCandidates bounds the number of attempts per call by default.
	DefaultMaxCandidates = 32
	// DefaultAttemptTimeout reserves time for queued paths in a probe wave.
	DefaultAttemptTimeout = 2 * time.Second
)

// ProbePolicy controls scheduling and ownership for ProbeParallelWithPolicy.
type ProbePolicy[T any] struct {
	// MaxConcurrent defaults to two and can be reduced to one.
	MaxConcurrent int
	// MaxCandidates defaults to DefaultMaxCandidates. Manual tiers take priority.
	MaxCandidates int
	// AttemptTimeout bounds each callback's context. By default queued waves
	// use DefaultAttemptTimeout and a single wave uses the overall deadline.
	AttemptTimeout time.Duration
	// Discard releases each unreturned value exactly once, including zero values
	// returned with errors. It must be quick, tolerate concurrent calls and may
	// run after return. Each attempt must supply independently owned resources.
	Discard func(T)
}

// ProbeParallel races up to two candidates at a time under one overall deadline.
// Use ProbeParallelWithPolicy for values that need explicit disposal.
func ProbeParallel[T any](ctx context.Context, cands []Candidate, opts ProbeOptions, probe ProbeFunc[T]) (ProbeOutcome[T], error) {
	return ProbeParallelWithPolicy(ctx, cands, opts, ProbePolicy[T]{}, probe)
}

// probeQueue selects by tier before truncation. Within a truncated tier, reserve
// one slot per network where possible, then restore the caller's ranked order.
func probeQueue(cands []Candidate, limit int) []Candidate {
	if limit <= 0 {
		limit = DefaultMaxCandidates
	}
	queue := make([]Candidate, 0, min(limit, len(cands)))
	for tier := TierLocalManual; tier <= TierAuto && len(queue) < limit; tier++ {
		start := len(queue)
		first := make(map[string]int)
		for i, raw := range cands {
			c := normalizeCandidateTier(raw)
			if c.Tier != tier {
				continue
			}
			if _, ok := first[c.NetworkID]; !ok {
				first[c.NetworkID] = i
			}
			if len(first) == limit-start {
				break
			}
		}
		extra := limit - start - len(first)
		for i, raw := range cands {
			c := normalizeCandidateTier(raw)
			if c.Tier != tier {
				continue
			}
			if idx, ok := first[c.NetworkID]; !ok || idx != i {
				if extra == 0 {
					continue
				}
				extra--
			}
			queue = append(queue, c)
			if len(queue) == limit {
				break
			}
		}
	}
	return queue
}

// probeResult transfers ownership from an attempt to the selection loop.
type probeResult[T any] struct {
	candidate Candidate
	value     T
	rtt       int
	err       error
}

// ProbeParallelWithPolicy selects the lowest-RTT success in the best tier
// within the grace windows. The caller owns the winner only on nil error.
// Parent cancellation and fatal errors invalidate any provisional winner.
// Probes must respect context cancellation. A stuck callback retains a slot
// until the overall deadline and may outlive the call without blocking return.
func ProbeParallelWithPolicy[T any](ctx context.Context, cands []Candidate, opts ProbeOptions, policy ProbePolicy[T], probe ProbeFunc[T]) (ProbeOutcome[T], error) {
	var out ProbeOutcome[T]
	if len(cands) == 0 {
		return out, ErrNoCandidates
	}
	if probe == nil {
		return out, errors.New("endpoints: nil probe function")
	}
	if err := ctx.Err(); err != nil {
		return out, err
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
	wave, cancel := context.WithTimeout(ctx, opts.Timeout)
	defer cancel()
	queue := probeQueue(cands, policy.MaxCandidates)
	slots := policy.MaxConcurrent
	if slots != 1 {
		slots = 2
	}
	budget := policy.AttemptTimeout
	if budget <= 0 {
		budget = opts.Timeout
		if len(queue) > slots {
			budget = min(budget, DefaultAttemptTimeout)
		}
	}
	discard := func(v T) {
		if policy.Discard != nil {
			policy.Discard(v)
		}
	}
	// An unbuffered send transfers ownership only when the selector receives.
	// After cancellation every uncollected value stays with its producer.
	results := make(chan probeResult[T])
	run := func(c Candidate) {
		attempt, stop := context.WithTimeout(wave, budget)
		defer stop()
		if wave.Err() != nil {
			return
		}
		value, rtt, err := probe(attempt, c)
		if err == nil {
			err = attempt.Err()
		}
		select {
		case results <- probeResult[T]{c, value, max(0, rtt), err}:
		case <-wave.Done():
			discard(value)
		}
	}
	var pending [TierAuto + 1]int
	var lastErr error
	var timer *time.Timer
	var grace <-chan time.Time
	const (
		crossTier = iota + 1
		intraTier
		tail
	)
	var mode int
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	active, next := 0, 0
	best := TierAuto + 1
	var bestValue T
	var bestCandidate Candidate
	var bestRTT int
loop:
	for wave.Err() == nil {
		for active < slots && next < len(queue) && queue[next].Tier <= best && wave.Err() == nil {
			c := queue[next]
			next++
			pending[c.Tier]++
			active++
			go run(c)
		}
		if active == 0 {
			break
		}
		if best <= TierAuto {
			desired, delay := tail, opts.TailGrace
			if pending[best] > 0 {
				desired, delay = intraTier, opts.IntraTierGrace
			}
			for tier := TierLocalManual; tier < best; tier++ {
				if pending[tier] > 0 {
					desired, delay = crossTier, opts.CrossTierGrace
					break
				}
			}
			if desired != mode {
				if timer != nil {
					timer.Stop()
				}
				timer = time.NewTimer(delay)
				grace, mode = timer.C, desired
			}
		}
		select {
		case <-wave.Done():
			break loop
		case <-grace:
			break loop
		case res := <-results:
			active--
			c := res.candidate
			pending[c.Tier]--
			ep := netaddr.Endpoint{Addr: c.Addr, Kind: c.Kind, Source: c.Source, NetworkID: c.NetworkID, LastVerifiedAt: time.Now().Unix()}
			if res.err != nil {
				discard(res.value)
				if opts.IsFatal != nil && opts.IsFatal(res.err) {
					cancel()
					if best <= TierAuto {
						discard(bestValue)
					}
					return ProbeOutcome[T]{}, res.err
				}
				lastErr = res.err
				if opts.IsMismatch != nil && opts.IsMismatch(res.err) {
					out.Mismatched = append(out.Mismatched, c.Addr)
					continue
				}
			} else {
				ep.Reachable, ep.RTTMs = true, res.rtt
				if c.Tier < best || (c.Tier == best && res.rtt < bestRTT) {
					if best <= TierAuto {
						discard(bestValue)
					}
					best, bestCandidate, bestValue, bestRTT = c.Tier, c, res.value, res.rtt
				} else {
					discard(res.value)
				}
			}
			out.Results = append(out.Results, ep)
		}
	}
	if err := ctx.Err(); err != nil {
		if best <= TierAuto {
			discard(bestValue)
		}
		return out, err
	}
	if best <= TierAuto {
		out.Winner, out.Value, out.RTTMs = bestCandidate, bestValue, bestRTT
		return out, nil
	}
	if err := wave.Err(); err != nil {
		return out, err
	}
	return out, lastErr
}
