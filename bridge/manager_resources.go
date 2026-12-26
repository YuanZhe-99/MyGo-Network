package bridge

import (
	"context"
	"errors"
	"io"
	"net"
	"slices"
	"sync"
	"time"
)

const (
	statusResource = iota
	capabilityResource
	serviceResource
	leaseResource
	inboundResource
	resourceCount
)

// resourceState owns one operation, including any outstanding retry delay.
// The session mutex protects every field. Cancellation invalidates late results.
type resourceState struct {
	cancel context.CancelFunc
	done   chan struct{}
	err    error
	delay  time.Duration
	timer  *time.Timer
}

// permanentFailure classifies explicit policy and protocol refusals separately from transport failures.
func permanentFailure(err error) bool {
	var api *APIError
	if errors.As(err, &api) {
		switch api.Code {
		case CodeForbidden, CodeInvalid, CodeUnsupported, CodeDisabled, CodeNotFound:
			return true
		}
	}
	return errors.Is(err, ErrInvalidRequest) || errors.Is(err, errors.ErrUnsupported)
}

// nextDelay doubles a bounded retry interval without overflowing time.Duration.
func (m *Manager) nextDelay(d time.Duration) time.Duration {
	if d <= 0 {
		return m.reconnectInitial
	}
	if d >= m.reconnectMax/2 {
		return m.reconnectMax
	}
	return d * 2
}

// resetResourceLocked revokes an operation and clears its retry history.
func (m *Manager) resetResourceLocked(kind int) {
	r := &m.resources[kind]
	if r.cancel != nil {
		r.cancel()
	}
	if r.timer != nil {
		r.timer.Stop()
	}
	*r = resourceState{done: r.done}
}

// stopInboundLocked invalidates the current waiter and its confirmation.
func (m *Manager) stopInboundLocked() {
	m.resetResourceLocked(inboundResource)
	m.inboundDesired = false
	m.inboundActive = false
	m.inboundConfirmed = false
}

// launchLocked starts at most one worker of each kind. Its context doubles as a generation token.
func (m *Manager) launchLocked(kind int, run func(context.Context) error) {
	r := &m.resources[kind]
	if r.cancel != nil || r.timer != nil || permanentFailure(r.err) {
		return
	}
	ctx, cancel := context.WithCancel(m.sessionCtx)
	r.cancel = cancel
	previous := r.done
	done := make(chan struct{})
	r.done = done
	wg := m.sessionWG
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer cancel()
		defer close(done)
		if previous != nil {
			<-previous
		}
		if ctx.Err() != nil {
			return
		}
		err := run(ctx)
		m.mu.Lock()
		if ctx.Err() != nil {
			m.mu.Unlock()
			return
		}
		r.cancel = nil
		r.err = err
		if err != nil {
			switch kind {
			case statusResource:
				m.lastErr = err
			case inboundResource:
				m.inboundActive = false
				m.inboundConfirmed = false
			case serviceResource:
				wasHeld := m.serviceHeldOnHub
				m.svcSession = nil
				m.serviceHeldOnHub = false
				m.stopInboundLocked()
				if wasHeld && !m.watchRunning {
					m.resetResourceLocked(capabilityResource)
					m.connected = false
					m.status = nil
					m.bumpStateLocked(true)
				}
			case leaseResource:
				m.leaseSession = nil
				m.leaseHeldOnHub = false
			}
			if !permanentFailure(err) {
				r.delay = m.nextDelay(r.delay)
				var timer *time.Timer
				timer = time.AfterFunc(r.delay, func() {
					m.mu.Lock()
					defer m.mu.Unlock()
					if r.timer == timer {
						r.timer = nil
						m.signalReconcileLocked()
					}
				})
				r.timer = timer
			}
		} else {
			r.delay = 0
		}
		m.bumpStateLocked(false)
		m.signalReconcileLocked()
		m.mu.Unlock()
		m.drainNotifications()
	}()
}

// reconcileLoop serializes desired-state decisions. Each blocking resource has its own worker.
func (m *Manager) reconcileLoop(ctx context.Context, epoch uint64, ready, reconcile <-chan struct{}, wg *sync.WaitGroup) {
	defer wg.Done()
	select {
	case <-ctx.Done():
		return
	case <-ready:
	}
	for {
		select {
		case <-ctx.Done():
			return
		case <-reconcile:
		}
		m.mu.Lock()
		if m.epoch != epoch || !m.sessionRunning || ctx.Err() != nil {
			m.mu.Unlock()
			return
		}
		if !m.connected || m.status == nil {
			if !m.watchRunning && m.wantsPassiveInboundLocked() {
				m.launchLocked(statusResource, m.loadPassiveStatus)
			}
			m.mu.Unlock()
			continue
		}
		if !m.watchRunning && m.wantsPassiveInboundLocked() && hasCapability(*m.status, CapabilityWatchCapabilities) {
			m.launchLocked(capabilityResource, m.watchPassiveStatus)
		}
		if m.service != nil && !m.serviceHeldOnHub {
			reg := cloneServiceRegistration(*m.service)
			m.launchLocked(serviceResource, func(ctx context.Context) error { return m.holdSession(ctx, &reg, LeaseRequest{}) })
		}
		if len(m.activeLeases) > 0 && m.cfg.AppID != "" && !m.leaseHeldOnHub {
			req := LeaseRequest{AppID: m.cfg.AppID, AppName: m.cfg.AppName, Reason: m.joinedLeaseReasonsLocked()}
			m.launchLocked(leaseResource, func(ctx context.Context) error { return m.holdSession(ctx, nil, req) })
		}
		st, gen := m.status, m.serviceGen
		want := m.serviceHeldOnHub && m.service != nil && m.cfg.OnInbound != nil && slices.Contains(m.service.Protos, "tcp") && SupportsInboundTCP(*st)
		if want {
			copyStatus := cloneStatus(*st)
			m.runHookLocked(func() { want = m.listenFilter(copyStatus) })
			if m.epoch != epoch || !m.sessionRunning || !m.connected || m.status != st || m.serviceGen != gen || !m.serviceHeldOnHub {
				m.mu.Unlock()
				continue
			}
		}
		if want != m.inboundDesired {
			if want {
				m.inboundDesired = true
			} else {
				m.stopInboundLocked()
			}
			m.bumpStateLocked(false)
		}
		if want {
			req := ListenRequest{AppID: m.service.AppID, Service: m.service.Service, Port: m.service.Port, Proto: "tcp"}
			m.launchLocked(inboundResource, func(ctx context.Context) error { return m.acceptInbound(ctx, req) })
		}
		m.mu.Unlock()
		m.drainNotifications()
	}
}

// holdSession confirms registration or lease acquisition and observes connection loss.
func (m *Manager) holdSession(ctx context.Context, reg *ServiceRegistration, req LeaseRequest) error {
	attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
	var sess *Session
	var err error
	kind := leaseResource
	if reg != nil {
		kind = serviceResource
		sess, err = m.client.RegisterServiceSession(attempt, *reg)
	} else {
		sess, err = m.client.AcquireLease(attempt, req)
	}
	cancel()
	if err != nil {
		return err
	}
	defer sess.Close()
	m.mu.Lock()
	if ctx.Err() != nil {
		m.mu.Unlock()
		return ctx.Err()
	}
	if reg != nil {
		m.svcSession = sess
		m.serviceHeldOnHub = true
	} else {
		m.leaseSession = sess
		m.leaseHeldOnHub = true
	}
	m.resources[kind].err = nil
	m.bumpStateLocked(false)
	m.signalReconcileLocked()
	m.mu.Unlock()
	m.drainNotifications()
	since := time.Now()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-sess.Done():
	}
	m.resetStableDelay(ctx, kind, since)
	return io.EOF
}

// resetStableDelay preserves backoff for sessions that repeatedly drop just after acknowledgment.
func (m *Manager) resetStableDelay(ctx context.Context, kind int, since time.Time) {
	if time.Since(since) < m.reconnectMax {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if ctx.Err() == nil {
		m.resources[kind].delay = 0
	}
}

// acceptInbound tracks a pending accept separately from a successful stream handoff.
func (m *Manager) acceptInbound(ctx context.Context, req ListenRequest) error {
	ln := m.client.listenInbound(ctx, req, func() {
		m.mu.Lock()
		if ctx.Err() == nil && !m.inboundActive {
			m.inboundActive = true
			m.bumpStateLocked(false)
		}
		m.mu.Unlock()
		m.drainNotifications()
	})
	defer ln.Close()
	for {
		conn, err := ln.Accept()
		if err != nil {
			return err
		}
		// Keep this worker in the session barrier until the callback goroutine
		// has either taken ownership or closed the unclaimed connection.
		ready := make(chan struct{})
		go m.handoffInbound(ctx, conn, ready)
		<-ready
		if err := ctx.Err(); err != nil {
			return err
		}
		m.drainNotifications()
	}
}

// handoffInbound commits ownership under the same lock used to revoke the
// listener. The listener context is unique to this registration and attempt.
func (m *Manager) handoffInbound(ctx context.Context, conn net.Conn, ready chan<- struct{}) {
	m.mu.Lock()
	if ctx.Err() != nil || m.closed || !m.sessionRunning || !m.connected || !m.inboundDesired ||
		!m.serviceHeldOnHub || m.status == nil || !SupportsInboundTCP(*m.status) {
		m.mu.Unlock()
		_ = conn.Close()
		close(ready)
		return
	}
	r := &m.resources[inboundResource]
	r.err = nil
	r.delay = 0
	if !m.inboundConfirmed {
		m.inboundConfirmed = true
		m.bumpStateLocked(false)
	}
	handler := m.cfg.OnInbound
	close(ready)
	m.mu.Unlock()
	handler(conn)
}

// loadPassiveStatus bootstraps a passive session without opening a topology subscription.
func (m *Manager) loadPassiveStatus(ctx context.Context) error {
	attempt, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	st, err := m.client.Status(attempt)
	if err != nil {
		return err
	}
	m.applyPassiveStatus(ctx, st)
	return nil
}

// watchPassiveStatus subscribes only when the hub advertises event-driven capability updates.
func (m *Manager) watchPassiveStatus(ctx context.Context) error {
	since := time.Now()
	err := m.client.WatchCapabilities(ctx, func(st Status) { m.applyPassiveStatus(ctx, st) })
	m.resetStableDelay(ctx, capabilityResource, since)
	return err
}

// applyPassiveStatus rejects delayed status frames after foreground resume or teardown.
func (m *Manager) applyPassiveStatus(ctx context.Context, st Status) {
	m.mu.Lock()
	if ctx.Err() != nil || m.watchRunning {
		m.mu.Unlock()
		return
	}
	changed, arb := m.applyStatusLocked(st)
	if changed || !m.connected || m.resources[capabilityResource].err != nil {
		m.resources[capabilityResource].err = nil
		m.connected = true
		m.lastErr = nil
		m.updatedAt = time.Now()
		m.bumpStateLocked(arb)
		m.signalReconcileLocked()
	}
	m.mu.Unlock()
	m.drainNotifications()
}
