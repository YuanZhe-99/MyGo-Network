package peerdisc

import (
	"context"
	"strings"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/landisc"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// probeKey scopes TCP probes to one engine's fixed service, callback and generation.
// Each generation owns its own cache and flight table under Engine.mu.
type probeKey struct {
	channel               Channel
	network, public, addr string
	target                nodeid.NodeID
}

// bridgeScope uses only an unambiguous path from SplitPeerPaths.
func bridgeScope(p bridge.PeerRecord, networks map[string]hubNetInfo) (string, string) {
	var network string
	if len(p.NetworkIDs) == 1 {
		network = strings.TrimSpace(p.NetworkIDs[0])
	}
	public := networks[network].publicNetID
	if public == "" && len(p.PublicNetIDs) == 1 {
		public = strings.TrimSpace(p.PublicNetIDs[0])
	}
	return network, public
}

// InvalidateCache starts a new network or service generation. Call it on network
// changes, withdrawal or identity conflict before supplying replacement input.
func (e *Engine) InvalidateCache() {
	e.transition.Lock()
	defer e.transition.Unlock()
	e.resetGeneration(true)
}

// InvalidateOverlay retires probe results and routes after an overlay-only change.
// LAN leases remain valid until their own expiry, suspension or a physical link change.
func (e *Engine) InvalidateOverlay() {
	e.transition.Lock()
	defer e.transition.Unlock()
	e.resetGeneration(false)
}

// resetGeneration revokes all old work before publishing empty state.
func (e *Engine) resetGeneration(clearLAN bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.cancelGeneration()
	for _, f := range e.flights {
		f.cancel()
	}
	clear(e.flights)
	clear(e.probeCache)
	e.lastSnap = Snapshot{}
	if clearLAN && e.lan != nil && (!e.closed || e.ownLAN) {
		e.lanDraining = e.lanQueries > 0
		e.lan.ClearCache()
	}
	e.generation, e.cancelGeneration = context.WithCancel(context.Background())
}

// queryLAN isolates late datagrams from cancelled queries. A stale query may
// still update landisc between decoding its final packet and observing cancellation.
func (e *Engine) queryLAN(ctx, gen context.Context, target nodeid.NodeID) []landisc.Peer {
	if !e.active(ctx, gen) {
		return nil
	}
	e.mu.Lock()
	if e.lanDraining || e.generation != gen {
		e.mu.Unlock()
		return nil
	}
	e.lanQueries++
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		defer e.mu.Unlock()
		e.lanQueries--
		if e.lanDraining && e.lanQueries == 0 {
			e.lan.ClearCache()
			e.lanDraining = false
		}
	}()
	peers, _ := e.lan.QueryWithOptions(ctx, landisc.QueryOptions{TargetNodeID: target, ServiceMatcher: e.lanServiceMatches})
	return peers
}

// cachedLAN excludes the shared cache while obsolete queries are draining.
func (e *Engine) cachedLAN() []landisc.Peer {
	e.mu.RLock()
	draining := e.lanDraining
	e.mu.RUnlock()
	if draining || e.IsSuspended() {
		return nil
	}
	return e.lan.Peers("")
}

// begin binds activity to both the request and the network generation.
func (e *Engine) begin(parent context.Context, publish bool) (context.Context, context.CancelFunc, context.Context, uint64) {
	if parent == nil {
		parent = context.Background()
	}
	e.mu.Lock()
	gen := e.generation
	if publish {
		e.snapshotSeq++
	}
	seq := e.snapshotSeq
	e.mu.Unlock()
	ctx, cancel := context.WithCancel(parent)
	stop := context.AfterFunc(gen, cancel)
	return ctx, func() { stop(); cancel() }, gen, seq
}

// active checks admission again at the point of dispatch.
func (e *Engine) active(ctx, gen context.Context) bool {
	return ctx.Err() == nil && gen.Err() == nil && !e.IsSuspended() && (e.cfg.AllowActive == nil || e.cfg.AllowActive())
}

// LastSnapshot returns a defensive copy for display until the positive TTL elapses.
// Resolution always uses current input instead of falling back to this view.
func (e *Engine) LastSnapshot() Snapshot {
	now := e.now()
	e.mu.RLock()
	defer e.mu.RUnlock()
	if now.Before(e.lastSnap.GeneratedAt) || !now.Before(e.lastSnap.ValidUntil) {
		return Snapshot{ByNetwork: map[string][]DiscoveredPeer{}}
	}
	return cloneSnapshot(e.lastSnap)
}

// BuildSnapshot publishes a passive view of the current input and live cache.
func (e *Engine) BuildSnapshot(input Input) Snapshot {
	ctx, cancel, gen, seq := e.begin(context.Background(), true)
	defer cancel()
	return e.publish(ctx, gen, seq, input)
}

// publish prevents a slower old refresh from overwriting a newer snapshot.
func (e *Engine) publish(ctx, gen context.Context, seq uint64, input Input) Snapshot {
	snap := e.buildSnapshotInternal(input, true)
	e.mu.Lock()
	defer e.mu.Unlock()
	if gen != e.generation || ctx.Err() != nil {
		return Snapshot{ByNetwork: map[string][]DiscoveredPeer{}}
	}
	if seq == e.snapshotSeq {
		e.lastSnap = cloneSnapshot(snap)
	}
	return snap
}

// rejectPaths retires failed endpoints and cancels only their outstanding probes.
func (e *Engine) rejectPaths(gen context.Context, target nodeid.NodeID, excluded map[string]bool, failed []ResolvedEndpoint) {
	expires := e.now().Add(e.negTTL)
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.generation != gen {
		return
	}
	matches := func(k probeKey) bool {
		return (k.target.IsZero() || k.target == target) && excluded[pathKey(k.channel, k.network, k.public, k.addr)]
	}
	for k, f := range e.flights {
		if matches(k) {
			delete(e.flights, k)
			f.cancel()
		}
	}
	for k := range e.probeCache {
		if matches(k) {
			delete(e.probeCache, k)
		}
	}
	for _, ep := range failed {
		if ep.Addr != "" && (ep.NodeID.IsZero() || ep.NodeID == target) {
			e.storeCacheLocked(probeKey{ep.Channel, ep.NetworkID, ep.PublicNetID, ep.Addr, target}, probeCacheEntry{expiresAt: expires})
		}
	}
	e.snapshotSeq++
	e.lastSnap = Snapshot{}
}

// rejected prevents a failed or conflicting probe from becoming a dial hint.
func (e *Engine) rejected(ep ResolvedEndpoint) bool {
	now := e.now()
	e.mu.RLock()
	defer e.mu.RUnlock()
	entry := e.probeCache[probeKey{ep.Channel, ep.NetworkID, ep.PublicNetID, ep.Addr, ep.NodeID}]
	return !entry.positive && now.Before(entry.expiresAt)
}

// cachedProbe returns unexpired probe evidence only for the requested path.
func (e *Engine) cachedProbe(k probeKey, now time.Time, validUntil *time.Time) (ProbedIdentity, bool) {
	e.mu.RLock()
	entry := e.probeCache[k]
	e.mu.RUnlock()
	if !entry.positive || !now.Before(entry.expiresAt) {
		return ProbedIdentity{}, false
	}
	if entry.expiresAt.Before(*validUntil) {
		*validUntil = entry.expiresAt
	}
	return cloneProbedIdentity(entry.identity), true
}

// storeCacheLocked evicts the earliest expiry at capacity, even if all entries are live.
func (e *Engine) storeCacheLocked(k probeKey, entry probeCacheEntry) {
	if _, ok := e.probeCache[k]; !ok && len(e.probeCache) >= 512 {
		var victim probeKey
		var earliest time.Time
		for key, v := range e.probeCache {
			if earliest.IsZero() || v.expiresAt.Before(earliest) {
				victim, earliest = key, v.expiresAt
			}
		}
		delete(e.probeCache, victim)
	}
	e.probeCache[k] = entry
}
