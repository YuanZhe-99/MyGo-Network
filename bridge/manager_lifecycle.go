package bridge

import (
	"context"
	"sync"
	"time"
)

// normalizeBackgroundPolicy maps unset or unknown policies safely to BackgroundSuspend.
func normalizeBackgroundPolicy(p BackgroundPolicy) BackgroundPolicy {
	if p == BackgroundPassiveInbound {
		return BackgroundPassiveInbound
	}
	return BackgroundSuspend
}

// wantsWatchLocked reports whether Manager needs an active OpWatch stream without IdleGrace.
func (m *Manager) wantsWatchLocked() bool {
	return m.enabled && (m.foreground || len(m.activeLeases) > 0)
}

// wantsPassiveInboundLocked reports whether BackgroundPassiveInbound applies when backgrounded and idle.
func (m *Manager) wantsPassiveInboundLocked() bool {
	return m.enabled && m.bgPolicy == BackgroundPassiveInbound && m.service != nil
}

// ensureSessionLocked starts the shared session epoch (reconcileLoop) if not already running.
func (m *Manager) ensureSessionLocked(emitWake bool) (uint64, chan struct{}) {
	if m.sessionRunning {
		return m.epoch, m.sessionReady
	}
	wasSuspended := m.suspended
	m.epoch++
	epoch := m.epoch
	prevTeardown := m.teardownDone
	m.sessionRunning = true
	m.suspended = false
	m.lastErr = nil
	sCtx, sCancel := context.WithCancel(m.parentCtx)
	wg := &sync.WaitGroup{}
	recCh := make(chan struct{}, 1)
	m.sessionCtx = sCtx
	m.sessionCancel = sCancel
	m.sessionWG = wg
	m.reconcileCh = recCh

	ready := make(chan struct{})
	m.sessionReady = ready
	m.starting = true
	wg.Add(2)
	go func() {
		defer wg.Done()
		defer close(ready)
		if prevTeardown != nil {
			<-prevTeardown
		}
		m.mu.Lock()
		if sCtx.Err() != nil || m.epoch != epoch || !m.sessionRunning {
			m.mu.Unlock()
			return
		}
		if emitWake && wasSuspended && m.cfg.OnWake != nil {
			m.runHookLocked(m.cfg.OnWake)
		}
		if m.epoch == epoch && m.sessionRunning {
			m.starting = false
		}
		m.mu.Unlock()
		m.drainNotifications()
	}()
	go m.reconcileLoop(sCtx, epoch, ready, recCh, wg)
	return epoch, ready
}

// ensureActiveWatchLocked ensures both the session epoch and the single OpWatch stream are running.
func (m *Manager) ensureActiveWatchLocked(emitWake bool) {
	if m.closed || !m.enabled {
		return
	}
	epoch, prevTeardown := m.ensureSessionLocked(emitWake)
	if m.watchRunning {
		return
	}
	m.watchEpoch++
	wEpoch := m.watchEpoch
	prevWatchDone := m.watchDone
	wCtx, wCancel := context.WithCancel(m.sessionCtx)
	wakeCh := make(chan struct{}, 1)
	wDone := make(chan struct{})
	m.resetResourceLocked(capabilityResource)
	m.resetResourceLocked(statusResource)
	m.watchRetrying = false
	m.watchRunning = true
	m.watchCancel = wCancel
	m.watchDone = wDone
	m.wakeRetryCh = wakeCh
	// Keep the passive status for route comparison only. Even an identical
	// first status must release waiters on this new subscription.
	m.connected = false
	m.state = ManagerStateConnecting
	m.bumpStateLocked(false)

	wg := m.sessionWG
	wg.Add(1)
	go m.watchLoop(wCtx, epoch, wEpoch, prevTeardown, prevWatchDone, wakeCh, wDone, wg)
}

// ensurePassiveInboundLocked starts the session epoch directly in BackgroundPassiveInbound mode
// without opening OpWatch, registering ServiceRegistration (and ListenInbound only if required).
func (m *Manager) ensurePassiveInboundLocked(emitWake bool) {
	if m.closed || !m.enabled || m.service == nil {
		return
	}
	m.ensureSessionLocked(emitWake)
	m.state = ManagerStatePassiveInbound
	m.bumpStateLocked(false)
	m.signalReconcileLocked()
}

// stopWatchOnlyLocked closes OpWatch while preserving ServiceRegistration and ListenInbound
// for BackgroundPassiveInbound mode (zero periodic timers, zero peer/detail hub polling).
func (m *Manager) stopWatchOnlyLocked() {
	if m.watchCancel != nil {
		m.watchCancel()
		m.watchCancel = nil
	}
	m.watchRunning = false
	m.wakeRetryCh = nil
	m.peers = nil
	m.state = ManagerStatePassiveInbound
	m.bumpStateLocked(false)
	m.signalReconcileLocked()
}

// beginFullTeardownLocked stops OpWatch plus all sessions/listeners and waits for sockets
// to close cleanly before optionally invoking OnIdleSuspend (only if no newer epoch started).
func (m *Manager) beginFullTeardownLocked(nextState ManagerState, invokeIdleSuspend bool) chan struct{} {
	if !m.sessionRunning {
		m.suspended = true
		m.watchRunning = false
		m.state = nextState
		if m.status != nil || len(m.peers) > 0 || m.connected {
			m.status = nil
			m.peers = nil
			m.connected = false
			m.bumpStateLocked(true)
		} else {
			m.bumpStateLocked(false)
		}
		return m.teardownDone
	}

	myEpoch := m.epoch
	// Revoke admission before releasing the lock, even if a wake hook is
	// just returning and its workers are about to pass the ready barrier.
	m.sessionCancel()
	wg := m.sessionWG
	svcSess := m.svcSession
	leaseSess := m.leaseSession
	for i := range m.resources {
		m.resetResourceLocked(i)
	}
	m.starting = false
	m.inboundDesired = false
	m.inboundConfirmed = false

	m.sessionRunning = false
	m.watchRunning = false
	m.suspended = true
	m.connected = false
	m.state = nextState
	m.status = nil
	m.peers = nil
	m.watchCancel = nil
	m.watchDone = nil
	m.sessionCtx = nil
	m.sessionCancel = nil
	m.sessionWG = nil
	m.wakeRetryCh = nil
	m.reconcileCh = nil
	m.svcSession = nil
	m.leaseSession = nil

	m.serviceHeldOnHub = false
	m.leaseHeldOnHub = false
	m.inboundActive = false
	m.bumpStateLocked(true)

	done := make(chan struct{})
	m.teardownDone = done

	go func() {
		defer close(done)
		if leaseSess != nil {
			_ = leaseSess.Close()
		}
		if svcSess != nil {
			_ = svcSess.Close()
		}

		if wg != nil {
			wg.Wait()
		}

		// Invoke OnIdleSuspend only after every bridge socketpair/Unix connection has closed,
		// and only if no new wake epoch started in the meantime.
		if invokeIdleSuspend && m.cfg.OnIdleSuspend != nil {
			m.mu.Lock()
			if !m.closed && !m.sessionRunning && m.epoch == myEpoch {
				m.runHookLocked(m.cfg.OnIdleSuspend)
			}
			m.mu.Unlock()
		}
	}()
	return done
}

// armIdleTimerLocked schedules one-shot idle transition after IdleGrace.
func (m *Manager) armIdleTimerLocked() {
	m.stopIdleTimerLocked()
	myEpoch := m.epoch
	seq := m.idleSeq
	delay := m.idleGrace
	if delay == 0 {
		go m.applyIdlePolicy(myEpoch, seq)
		return
	}
	m.idleTimer = time.AfterFunc(delay, func() {
		m.applyIdlePolicy(myEpoch, seq)
	})
}

// applyIdlePolicy executes the configured BackgroundPolicy if Manager is still idle.
func (m *Manager) applyIdlePolicy(expectedEpoch, seq uint64) {
	m.mu.Lock()
	if m.closed || !m.enabled || !m.sessionRunning || m.idleSeq != seq || m.epoch != expectedEpoch || m.wantsWatchLocked() {
		m.mu.Unlock()
		return
	}
	m.stopIdleTimerLocked()
	if m.wantsPassiveInboundLocked() {
		// Role-aware PassiveInbound: close OpWatch immediately so the hub stops pushing
		// peer/detail snapshots while keeping ServiceRegistration (+ ListenInbound if userspace)
		// open with zero timers and zero AcquireLease.
		m.stopWatchOnlyLocked()
	} else {
		// Role-aware Suspend: close everything cleanly and invoke OnIdleSuspend (unbindService).
		m.beginFullTeardownLocked(ManagerStateSuspended, true)
	}
	m.attemptCond.Broadcast()
	m.mu.Unlock()
	m.drainNotifications()
}

// stopIdleTimerLocked cancels any armed IdleGrace timer.
func (m *Manager) stopIdleTimerLocked() {
	m.idleSeq++
	if m.idleTimer != nil {
		m.idleTimer.Stop()
		m.idleTimer = nil
	}
}

// stopArbTimerLocked cancels any armed disconnect-debounce arbitration re-check timer.
func (m *Manager) stopArbTimerLocked() {
	if m.arbTimer != nil {
		m.arbTimer.Stop()
		m.arbTimer = nil
	}
}

// signalWakeRetryLocked wakes an active watchLoop that is waiting in reconnect backoff.
func (m *Manager) signalWakeRetryLocked() {
	if !m.watchRetrying || m.wakeRetryCh == nil {
		return
	}
	select {
	case m.wakeRetryCh <- struct{}{}:
	default:
	}
}

// signalReconcileLocked wakes the active session/listener reconciler goroutine.
func (m *Manager) signalReconcileLocked() {
	if m.reconcileCh == nil {
		return
	}
	select {
	case m.reconcileCh <- struct{}{}:
	default:
	}
}
