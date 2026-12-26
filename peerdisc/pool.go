package peerdisc

import (
	"context"
	"net"
	"sync"

	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// Admission bounds queued and running jobs even if callbacks ignore cancellation.
var (
	probeAdmission = make(chan struct{}, 64)
	processSlots   = make(chan struct{}, DefaultMaxConcurrency)
)

// probeFlight owns one exchange shared by independently cancellable callers.
type probeFlight struct {
	cancel  context.CancelFunc
	done    chan struct{}
	waiters map[context.Context]struct{}
	result  probeCacheEntry
}

// probe joins a compatible exchange before considering queue admission.
func (e *Engine) probe(ctx, gen context.Context, t probeTask) probeCacheEntry {
	now := e.now()
	e.mu.Lock()
	if ctx.Err() != nil || gen != e.generation {
		e.mu.Unlock()
		return probeCacheEntry{}
	}
	k := t.cacheKey
	if entry, ok := e.probeCache[k]; ok && now.Before(entry.expiresAt) {
		e.mu.Unlock()
		return entry
	}
	f := e.flights[k]
	if f == nil {
		select {
		case probeAdmission <- struct{}{}:
		default:
			e.mu.Unlock()
			return probeCacheEntry{}
		}
		work, cancel := context.WithCancel(context.WithoutCancel(ctx))
		f = &probeFlight{cancel: cancel, done: make(chan struct{}), waiters: make(map[context.Context]struct{})}
		e.flights[k] = f
		go e.executeProbe(work, gen, t, f)
	}
	f.waiters[ctx] = struct{}{}
	e.mu.Unlock()
	select {
	case <-f.done:
		return f.result
	case <-ctx.Done():
	case <-gen.Done():
	}
	e.mu.Lock()
	delete(f.waiters, ctx)
	if len(f.waiters) == 0 && e.flights[k] == f {
		delete(e.flights, k)
		f.cancel()
	}
	e.mu.Unlock()
	return probeCacheEntry{}
}

// executeProbe commits only while an interested caller and its generation remain live.
func (e *Engine) executeProbe(ctx, gen context.Context, t probeTask, f *probeFlight) {
	defer func() { <-probeAdmission }()
	defer f.cancel()
	entry := e.exchange(ctx, gen, t)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.flights[t.cacheKey] == f {
		delete(e.flights, t.cacheKey)
		if !entry.expiresAt.IsZero() && gen == e.generation && ctx.Err() == nil {
			for waiter := range f.waiters {
				if waiter.Err() == nil {
					e.storeCacheLocked(t.cacheKey, entry)
					f.result = entry
					break
				}
			}
		}
	}
	close(f.done)
}

// exchange reserves local and global capacity before starting the individual timeout.
func (e *Engine) exchange(ctx, gen context.Context, t probeTask) probeCacheEntry {
	select {
	case e.slots <- struct{}{}:
		defer func() { <-e.slots }()
	case <-ctx.Done():
		return probeCacheEntry{}
	}
	select {
	case processSlots <- struct{}{}:
		defer func() { <-processSlots }()
	case <-ctx.Done():
		return probeCacheEntry{}
	}
	if !e.active(ctx, gen) {
		return probeCacheEntry{}
	}
	probeCtx, cancel := context.WithTimeout(ctx, e.probeTimeout)
	defer cancel()
	// A callback may retain the dialer or supply its own context. Both must
	// respect the original activity lifetime, including bridge proxy setup.
	dial := func(parent context.Context, network, addr string) (net.Conn, error) {
		if !e.active(probeCtx, gen) {
			return nil, context.Canceled
		}
		dialCtx, stopDial := context.WithCancel(parent)
		defer stopDial()
		stop := context.AfterFunc(probeCtx, stopDial)
		defer stop()
		return t.dial(dialCtx, network, addr)
	}
	start := e.now()
	id, err := e.cfg.ProbeEndpoint(probeCtx, dial, t.addr)
	now := e.now()
	if !e.active(ctx, gen) {
		return probeCacheEntry{}
	}
	if err != nil || probeCtx.Err() != nil || id.NodeID.IsZero() || id.NodeID == e.selfNodeID() ||
		(!t.cacheKey.target.IsZero() && id.NodeID != t.cacheKey.target) ||
		(id.Service != "" && !e.lanServiceMatches(id.Service)) || (id.Port != 0 && id.Port != t.port) {
		return probeCacheEntry{expiresAt: now.Add(e.negTTL)}
	}
	id.Port = t.port
	if id.RTTMs <= 0 {
		id.RTTMs = int(now.Sub(start).Milliseconds())
	}
	return probeCacheEntry{positive: true, identity: cloneProbedIdentity(id), expiresAt: now.Add(e.posTTL)}
}

// runProbeTasks dispatches a bounded batch, stopping targeted work at the first hit.
func (e *Engine) runProbeTasks(parent, gen context.Context, tasks []probeTask, target nodeid.NodeID) []probeHit {
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	var mu sync.Mutex
	var hits []probeHit
	var next int
	var wg sync.WaitGroup
	for range min(len(tasks), e.maxConcurrency) {
		wg.Go(func() {
			for ctx.Err() == nil && gen.Err() == nil {
				mu.Lock()
				if next >= len(tasks) {
					mu.Unlock()
					return
				}
				task := tasks[next]
				next++
				mu.Unlock()
				entry := e.probe(ctx, gen, task)
				if !entry.positive || (!target.IsZero() && entry.identity.NodeID != target) {
					continue
				}
				mu.Lock()
				hits = append(hits, probeHit{task: task, identity: entry.identity})
				mu.Unlock()
				if !target.IsZero() {
					cancel()
					return
				}
			}
		})
	}
	wg.Wait()
	return hits
}
