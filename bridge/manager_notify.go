package bridge

import (
	"sort"
	"strings"
	"time"
)

// drainNotifications schedules one serialized dispatcher outside resource wait groups.
func (m *Manager) drainNotifications() {
	if m.cfg.Arbitrate == nil && m.cfg.OnUpdate == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.notifyActive || m.starting || m.closed || (m.lastNotified == m.stateSeq && m.lastArbSeq == m.arbSeq) {
		return
	}
	m.notifyActive = true
	m.notifyWG.Go(m.notifyLoop)
}

// notifyLoop coalesces updates while a callback is running.
func (m *Manager) notifyLoop() {
	for {
		m.mu.Lock()
		if m.closed || m.starting || m.stateSeq == m.lastNotified && m.arbSeq == m.lastArbSeq {
			m.notifyActive = false
			m.mu.Unlock()
			return
		}
		needArb := m.cfg.Arbitrate != nil && m.arbSeq != m.lastArbSeq
		needUpd := m.cfg.OnUpdate != nil && m.stateSeq != m.lastNotified
		var snap ManagerSnapshot
		if needUpd {
			snap = m.snapshotLocked()
		} else if needArb {
			snap.Status = m.liveStatusLocked()
		}
		m.lastArbSeq = m.arbSeq
		m.lastNotified = m.stateSeq
		arbFn := m.cfg.Arbitrate
		updFn := m.cfg.OnUpdate
		if needArb {
			st := snap.Status
			if needUpd {
				st = cloneStatusPtr(st)
			}
			var pending bool
			m.runHookLocked(func() { pending = arbFn(st) })
			if !m.closed && !m.starting && m.lastArbSeq == m.arbSeq {
				m.handleArbitratePendingLocked(pending)
			}
		}
		// Arbitration may have closed the manager or replaced this snapshot.
		if needUpd && !m.closed && !m.starting && m.lastNotified == m.stateSeq {
			m.runHookLocked(func() { updFn(snap) })
		}
		m.mu.Unlock()
	}
}

// handleArbitratePendingLocked maintains one timer for the current arbitration result.
func (m *Manager) handleArbitratePendingLocked(pending bool) {
	if !pending || m.closed {
		m.stopArbTimerLocked()
		return
	}
	if m.arbTimer != nil {
		return
	}
	delay := m.arbitrateDebounce + 25*time.Millisecond
	var timer *time.Timer
	timer = time.AfterFunc(delay, func() {
		m.mu.Lock()
		if m.closed || m.arbTimer != timer {
			m.mu.Unlock()
			return
		}
		m.arbTimer = nil
		m.arbSeq++
		m.stateSeq++
		m.mu.Unlock()
		m.drainNotifications()
	})
	m.arbTimer = timer
}

// bumpStateLocked increments state notification sequence counters under m.mu.
func (m *Manager) bumpStateLocked(arbitrate bool) {
	m.stateSeq++
	if arbitrate {
		m.arbSeq++
	}
}

// snapshotLocked creates a deep copy of Manager state while m.mu is held.
func (m *Manager) snapshotLocked() ManagerSnapshot {
	var port uint16
	if m.serviceHeldOnHub && m.service != nil {
		port = m.service.Port
	}
	reasons := m.leaseReasonsLocked()
	state := m.state
	if m.starting {
		state = ManagerStateSuspended
	}
	return ManagerSnapshot{
		State:                 state,
		BackgroundPolicy:      m.bgPolicy,
		Enabled:               m.enabled,
		Foreground:            m.foreground,
		Suspended:             m.suspended || m.starting,
		WatchActive:           m.watchRunning && !m.starting,
		Connected:             m.connected,
		ActiveLeases:          len(m.activeLeases),
		LeaseReasons:          reasons,
		LeaseHeldOnHub:        m.leaseHeldOnHub,
		ServiceRegistered:     m.serviceHeldOnHub,
		RegisteredServicePort: port,
		ServiceDesired:        m.service != nil && m.sessionRunning,
		LeaseDesired:          len(m.activeLeases) > 0 && m.enabled,
		InboundDesired:        m.inboundDesired,
		InboundConfirmed:      m.inboundConfirmed,
		ServiceError:          m.resources[serviceResource].err,
		LeaseError:            m.resources[leaseResource].err,
		InboundError:          m.resources[inboundResource].err,
		CapabilityError:       m.resources[capabilityResource].err,
		InboundListening:      m.inboundActive,
		Status:                m.liveStatusLocked(),
		Peers:                 clonePeerRecords(m.peers),
		LastError:             m.lastErr,
		UpdatedAt:             m.updatedAt,
	}
}

// leaseReasonsLocked returns a deduplicated, sorted list of active activity lease reasons.
func (m *Manager) leaseReasonsLocked() []string {
	if len(m.activeLeases) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(m.activeLeases))
	out := make([]string, 0, len(m.activeLeases))
	for _, r := range m.activeLeases {
		if _, dup := seen[r]; !dup {
			seen[r] = struct{}{}
			out = append(out, r)
		}
	}
	sort.Strings(out)
	return out
}

// joinedLeaseReasonsLocked formats active lease reasons within bridge metadata limits.
func (m *Manager) joinedLeaseReasonsLocked() string {
	reasons := m.leaseReasonsLocked()
	joined := strings.Join(reasons, ",")
	if len(joined) > maxMetaValLen {
		joined = joined[:maxMetaValLen]
	}
	return joined
}

// cloneServiceRegistration returns a deep copy of reg.
func cloneServiceRegistration(reg ServiceRegistration) ServiceRegistration {
	cp := reg
	if len(reg.Protos) > 0 {
		cp.Protos = append([]string(nil), reg.Protos...)
	}
	if reg.Meta != nil {
		cp.Meta = make(map[string]string, len(reg.Meta))
		for k, v := range reg.Meta {
			cp.Meta[k] = v
		}
	}
	return cp
}

// cloneStatus returns a deep copy of st.
func cloneStatus(st Status) Status {
	cp := st
	if len(st.ConnectedApps) > 0 {
		cp.ConnectedApps = make([]ConnectedApp, len(st.ConnectedApps))
		for i, a := range st.ConnectedApps {
			ca := a
			if len(a.Services) > 0 {
				ca.Services = make([]ServiceRegistration, len(a.Services))
				for j, s := range a.Services {
					ca.Services[j] = cloneServiceRegistration(s)
				}
			}
			cp.ConnectedApps[i] = ca
		}
	}
	if len(st.Networks) > 0 {
		cp.Networks = append([]NetworkStatus(nil), st.Networks...)
	}
	if len(st.Capabilities) > 0 {
		cp.Capabilities = append([]string(nil), st.Capabilities...)
	}
	return cp
}

// cloneStatusPtr returns a deep copy of st or nil.
func cloneStatusPtr(st *Status) *Status {
	if st == nil {
		return nil
	}
	cp := cloneStatus(*st)
	return &cp
}

// clonePeerRecords returns a deep copy of peers.
func clonePeerRecords(peers []PeerRecord) []PeerRecord {
	if peers == nil {
		return nil
	}
	out := make([]PeerRecord, len(peers))
	for i, p := range peers {
		cp := p
		if p.Paths != nil {
			cp.Paths = make([]PeerPath, len(p.Paths))
			for j, path := range p.Paths {
				cp.Paths[j] = path
				if path.Services != nil {
					cp.Paths[j].Services = make([]ServiceRegistration, len(path.Services))
					for k, s := range path.Services {
						cp.Paths[j].Services[k] = cloneServiceRegistration(s)
					}
				}
			}
		}
		if len(p.IPv4s) > 0 {
			cp.IPv4s = append([]string(nil), p.IPv4s...)
		}
		if len(p.IPv6s) > 0 {
			cp.IPv6s = append([]string(nil), p.IPv6s...)
		}
		if len(p.NetworkIDs) > 0 {
			cp.NetworkIDs = append([]string(nil), p.NetworkIDs...)
		}
		if len(p.PublicNetIDs) > 0 {
			cp.PublicNetIDs = append([]string(nil), p.PublicNetIDs...)
		}
		if len(p.Services) > 0 {
			cp.Services = make([]ServiceRegistration, len(p.Services))
			for j, s := range p.Services {
				cp.Services[j] = cloneServiceRegistration(s)
			}
		}
		out[i] = cp
	}
	return out
}
