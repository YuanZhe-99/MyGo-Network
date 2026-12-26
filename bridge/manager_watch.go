package bridge

import (
	"context"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"
)

// networkRole separates a listener's route from the first outbound candidate.
type networkRole struct {
	publicID   string
	inbound    bool
	loopbackID string
}

// effectiveNetworks mirrors the connected public-to-local network mapping used by arbitration.
func effectiveNetworks(st *Status) map[networkRole]NetworkStatus {
	var out map[networkRole]NetworkStatus
	if st != nil {
		legacyInbound := st.CallerRouted || SupportsInboundTCP(*st)
		for _, n := range st.Networks {
			if id := strings.ToLower(strings.TrimSpace(n.PublicNetID)); n.Connected && id != "" {
				if out == nil {
					out = make(map[networkRole]NetworkStatus)
				}
				key := networkRole{publicID: id}
				candidate := NetworkStatus{ID: n.ID, CapabilitiesKnown: n.CapabilitiesKnown, InboundTCP: n.InboundTCP, ScopedSOCKS5: n.ScopedSOCKS5}
				if n.LoopbackTCPPorts != "" && n.ID != "" && n.CapabilitiesKnown && n.ScopedSOCKS5 {
					// Any duplicate may be the first route eligible for a particular port.
					out[networkRole{publicID: id, loopbackID: n.ID}] = NetworkStatus{LoopbackTCPPorts: n.LoopbackTCPPorts}
				}
				if _, exists := out[key]; !exists {
					out[key] = candidate
				}
				key.inbound = true
				if _, exists := out[key]; !exists && (n.InboundTCP || !n.CapabilitiesKnown && legacyInbound) {
					out[key] = candidate
				}
			}
		}
	}
	return out
}

// samePeerRoutes ignores RTT samples while preserving changes to peer identities and services.
func samePeerRoutes(a, b []PeerRecord) bool {
	if (a == nil) != (b == nil) {
		return false
	}
	return slices.EqualFunc(a, b, func(x, y PeerRecord) bool {
		if !slices.EqualFunc(x.Paths, y.Paths, func(u, v PeerPath) bool { u.RTTMs = 0; v.RTTMs = 0; return reflect.DeepEqual(u, v) }) {
			return false
		}
		x.Paths, y.Paths = nil, nil
		x.RTTMs, y.RTTMs = 0, 0
		return reflect.DeepEqual(x, y)
	})
}

// applyStatusLocked retains diagnostic snapshots while suppressing routing work for telemetry alone.
func (m *Manager) applyStatusLocked(st Status) (changed, arbitrate bool) {
	old := m.status
	if reflect.DeepEqual(old, &st) {
		return false, false
	}
	if old != nil {
		a, b := *old, st
		a.ConnectedApps = nil
		b.ConnectedApps = nil
		a.Networks = nil
		b.Networks = nil
		if reflect.DeepEqual(a, b) && slices.EqualFunc(old.Networks, st.Networks, func(x, y NetworkStatus) bool { x.PeerCount = 0; y.PeerCount = 0; return reflect.DeepEqual(x, y) }) {
			old.ConnectedApps = st.ConnectedApps
			old.Networks = st.Networks
			return false, false
		}
		if old.Dataplane != st.Dataplane || old.CallerRouted != st.CallerRouted || !slices.Equal(old.Capabilities, st.Capabilities) || old.HelperEnabled != st.HelperEnabled {
			for _, kind := range []int{serviceResource, leaseResource, inboundResource, capabilityResource} {
				if permanentFailure(m.resources[kind].err) {
					m.resetResourceLocked(kind)
				}
			}
		}
	}
	m.status = &st
	return true, old == nil || old.CallerRouted != st.CallerRouted || SupportsInboundTCP(*old) != SupportsInboundTCP(st) || !maps.Equal(effectiveNetworks(old), effectiveNetworks(&st))
}

// watchLoop reconnects only while active and preserves backoff across short-lived streams.
func (m *Manager) watchLoop(ctx context.Context, epoch, watchEpoch uint64, ready, prevWatchDone chan struct{}, wake <-chan struct{}, done chan struct{}, wg *sync.WaitGroup) {
	defer wg.Done()
	defer close(done)
	// Preserve ordering even if this watch is itself cancelled before it starts.
	if prevWatchDone != nil {
		<-prevWatchDone
	}
	select {
	case <-ready:
	case <-ctx.Done():
		return
	}
	delay := m.reconnectInitial
	for ctx.Err() == nil {
		var online time.Time
		stream, cancel := context.WithCancel(ctx)
		err := m.client.Watch(stream, func(ev WatchEvent) {
			m.mu.Lock()
			if ctx.Err() != nil || m.epoch != epoch || m.watchEpoch != watchEpoch || !m.watchRunning {
				m.mu.Unlock()
				return
			}
			first := online.IsZero()
			if first {
				online = time.Now()
			}
			transport := !m.connected && ev.Status != nil
			statusChanged, arb := false, false
			if ev.Status != nil {
				statusChanged, arb = m.applyStatusLocked(*ev.Status)
				m.connected = true
				m.state = ManagerStateConnected
				m.lastErr = nil
			}
			peersChanged := false
			if ev.Peers != nil {
				m.peerSeq++
				peersChanged = !samePeerRoutes(m.peers, ev.Peers)
				m.peers = ev.Peers
			} else if first && ev.Status != nil {
				wg.Add(1)
				go m.fetchInitialPeersOnce(stream, m.peerSeq, wg)
			}
			if transport || statusChanged || peersChanged {
				m.updatedAt = time.Now()
				m.bumpStateLocked(arb)
			}
			if transport || statusChanged {
				m.signalReconcileLocked()
				m.attemptCond.Broadcast()
			}
			m.mu.Unlock()
			m.drainNotifications()
		})
		cancel()
		m.mu.Lock()
		if ctx.Err() != nil || m.epoch != epoch || m.watchEpoch != watchEpoch || !m.watchRunning {
			m.mu.Unlock()
			return
		}
		wasConnected := m.status != nil
		m.connected = false
		m.status = nil
		m.peers = nil
		m.lastErr = err
		m.state = ManagerStateDisconnected
		m.attemptSeq++
		m.peerSeq++
		for i := range m.resources {
			m.resetResourceLocked(i)
		}
		m.svcSession = nil
		m.leaseSession = nil
		m.serviceHeldOnHub = false
		m.leaseHeldOnHub = false
		m.inboundDesired = false
		m.inboundActive = false
		m.inboundConfirmed = false
		m.watchRetrying = true
		m.bumpStateLocked(wasConnected)
		m.attemptCond.Broadcast()
		m.mu.Unlock()
		m.drainNotifications()
		if !online.IsZero() && time.Since(online) >= m.reconnectMax {
			delay = m.reconnectInitial
		}
		var timeout <-chan time.Time
		var timer *time.Timer
		if !permanentFailure(err) {
			timer = time.NewTimer(delay)
			timeout = timer.C
		}
		select {
		case <-ctx.Done():
		case <-wake:
			delay = m.reconnectInitial
		case <-timeout:
			delay = m.nextDelay(delay)
		}
		if timer != nil {
			timer.Stop()
		}
		m.mu.Lock()
		if m.epoch == epoch && m.watchEpoch == watchEpoch {
			m.watchRetrying = false
			select {
			case <-wake:
			default:
			}
		}
		m.mu.Unlock()
	}
}

// fetchInitialPeersOnce seeds a legacy status-only stream unless a newer peer set arrived.
func (m *Manager) fetchInitialPeersOnce(ctx context.Context, seq uint64, wg *sync.WaitGroup) {
	defer wg.Done()
	attempt, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	peers, err := m.client.Peers(attempt)
	if err != nil {
		return
	}
	// A successful legacy list RPC is complete even when the empty field was omitted.
	if peers == nil {
		peers = []PeerRecord{}
	}
	m.mu.Lock()
	if ctx.Err() != nil || m.peerSeq != seq || !m.watchRunning || !m.connected || reflect.DeepEqual(m.peers, peers) {
		m.mu.Unlock()
		return
	}
	m.peers = peers
	m.updatedAt = time.Now()
	m.bumpStateLocked(false)
	m.mu.Unlock()
	m.drainNotifications()
}
