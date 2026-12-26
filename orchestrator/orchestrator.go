// Package orchestrator reconciles app-owned standalone runners with caller-supplied arbitration.
package orchestrator

import (
	"context"
	"errors"
	"io"
	"net"
	"strings"
	"sync"

	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
)

// Intent combines application policy with one evaluation. Change Config when
// the runner's effective settings change. Keep credentials in the adapter.
type Intent struct {
	Evaluation         arbitrator.Evaluation
	Enabled, Suspended bool
	Config             uint64
}

// Instance identifies one local attempt. Generation is unique within a Manager.
type Instance struct {
	NetworkID, PublicNetID string
	Config, Generation     uint64
}

// Runner starts one instance. The context covers startup only. Return a handle
// whose Close waits for shutdown and can be retried on failure. A non-nil
// handle transfers ownership even on error. Calls may overlap across networks
// and may reenter Manager methods. Bound startup and teardown in the adapter.
type Runner func(context.Context, Instance) (io.Closer, error)

// Mode describes the desired policy independently of physical teardown.
type Mode string

const (
	Disabled    Mode = ""
	Suspended   Mode = "suspended"
	Delegated   Mode = "delegated"
	Waiting     Mode = "debounce"
	Standalone  Mode = "standalone"
	Duplicate   Mode = "duplicate"
	Unavailable Mode = "unavailable"
)

// Phase describes the local instance, including failed startup or teardown.
type Phase string

const (
	Idle       Phase = ""
	Starting   Phase = "starting"
	Running    Phase = "running"
	Stopping   Phase = "stopping"
	Failed     Phase = "failed"
	StopFailed Phase = "stop_failed"
)

// Status reports the current policy, local attempt and its dependent streams.
// An instance awaiting shutdown may still belong to a previous configuration.
type Status struct {
	Mode     Mode
	Phase    Phase
	Instance Instance
	Active   int
	Err      error
}

// target holds the semantic inputs to a local start.
type target struct {
	mode   Mode
	public string
	config uint64
}

// slot reserves a local ID throughout setup, use and teardown.
type slot struct {
	Status
	want    target
	cancel  context.CancelFunc
	handle  io.Closer
	failure error // runner failure retained across cleanup retries
}

// cancelStart invalidates an attempt permanently, including across a rapid wake.
func (s *slot) cancelStart() {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
}

// Manager serializes decisions for one application identity. Construct with New.
type Manager struct {
	mu                   sync.Mutex
	run                  Runner
	slots                map[string]*slot
	revision, generation uint64
	dns, routes          uint64
	changes              chan struct{}
}

// New creates an idle owner. A nil runner makes standalone service unavailable.
func New(run Runner) *Manager {
	return &Manager{run: run, slots: make(map[string]*slot), changes: make(chan struct{}, 1)}
}

// Changes signals a single consumer to reread status and path versions.
// Notifications coalesce. The manager has no persistent worker or polling loop.
func (m *Manager) Changes() <-chan struct{} { return m.changes }

// notify marks the current snapshot dirty without blocking a writer.
func (m *Manager) notify() {
	select {
	case m.changes <- struct{}{}:
	default:
	}
}

// UpdatePaths advances independent DNS and route versions without touching runners.
func (m *Manager) UpdatePaths(dns, routes uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if dns > m.dns || routes > m.routes {
		m.dns, m.routes = max(dns, m.dns), max(routes, m.routes)
		m.notify()
	}
}

// Paths returns the latest DNS and route versions.
func (m *Manager) Paths() (dns, routes uint64) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.dns, m.routes
}

// Status reads one local ID. Unknown IDs are disabled and idle.
func (m *Manager) Status(id string) Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	if s := m.slots[id]; s != nil {
		return s.Status
	}
	return Status{}
}

// policy preserves the arbitrator's capability and legacy broadcast decisions.
func policy(in Intent, public string, run Runner) Mode {
	switch {
	case !in.Enabled:
		return Disabled
	case in.Suspended:
		return Suspended
	case public == "":
		return Unavailable
	case in.Evaluation.DebouncePending:
		return Waiting
	case in.Evaluation.Decision == arbitrator.DelegatedToHub:
		return Delegated
	case in.Evaluation.Decision == arbitrator.RunStandalone && run != nil:
		return Standalone
	default:
		return Unavailable
	}
}

// Apply submits a complete snapshot with a strictly increasing positive revision.
// Missing networks stop. Pass nil to shut down all runners. False rejects stale
// snapshots or repeated local IDs atomically. Empty IDs use the public ID.
// Among standalone aliases the lexicographically first local ID owns the runner.
// Returns before I/O completes. Observe Changes and Status for completion.
func (m *Manager) Apply(revision uint64, intents []Intent) bool {
	next := make(map[string]target, len(intents))
	owners := make(map[string]string)
	for _, in := range intents {
		public := strings.ToLower(strings.TrimSpace(in.Evaluation.PublicNetID))
		id := in.Evaluation.NetworkID
		if id == "" {
			id = public
		}
		if _, exists := next[id]; exists || id == "" {
			return false
		}
		mode := policy(in, public, m.run)
		next[id] = target{mode, public, in.Config}
		if mode == Standalone && (owners[public] == "" || id < owners[public]) {
			owners[public] = id
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if revision <= m.revision {
		return false
	}
	m.revision = revision
	for id := range next {
		if m.slots[id] == nil {
			m.slots[id] = &slot{}
		}
	}
	changed := false
	for id, s := range m.slots {
		want := next[id]
		if want.mode == Standalone && owners[want.public] != id {
			want.mode = Duplicate
		}
		if want.mode == Disabled {
			want = target{}
		}
		if s.want == want {
			if s.Mode == Disabled && s.Phase == Idle {
				delete(m.slots, id)
			}
			continue
		}
		changed = true
		s.want, s.Mode = want, want.mode
		s.failure = nil
		m.notify()
		switch s.Phase {
		case Starting:
			s.cancelStart()
		case Stopping:
			s.Err = nil
		case Failed:
			s.Phase, s.Err, s.Instance = Idle, nil, Instance{}
		}
	}
	if changed {
		m.reconcile()
	}
	return true
}

// reconcile reserves both identities before dispatch. Called with mu held.
func (m *Manager) reconcile() {
	busy := make(map[string]bool)
	for id, s := range m.slots {
		if s.Phase == Idle && s.Mode == Disabled {
			delete(m.slots, id)
			continue
		}
		if s.Phase == Idle || s.Phase == Failed {
			continue
		}
		busy[s.Instance.PublicNetID] = true
		if s.Phase != Running {
			continue
		}
		if s.Instance.PublicNetID == s.want.public && s.Instance.Config == s.want.config {
			if s.Mode == Standalone {
				continue
			}
			if s.Active > 0 && (s.Mode == Delegated || s.Mode == Waiting || s.Mode == Duplicate) {
				continue
			}
		}
		m.stop(s)
	}
	for id, s := range m.slots {
		if s.Mode != Standalone || s.Phase != Idle || busy[s.want.public] {
			continue
		}
		m.generation++
		s.Instance = Instance{id, s.want.public, s.want.config, m.generation}
		ctx, cancel := context.WithCancel(context.Background())
		s.cancel, s.Phase = cancel, Starting
		m.notify()
		go m.start(ctx, s, s.Instance)
	}
}

// start commits only the reserved attempt and disposes of late handles.
func (m *Manager) start(ctx context.Context, s *slot, i Instance) {
	var h io.Closer
	err := ctx.Err()
	if err == nil {
		h, err = m.run(ctx, i)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	stale := ctx.Err() != nil
	s.cancelStart()
	s.handle = h
	if !stale && err == nil && h == nil {
		err = errors.New("orchestrator: runner returned no handle")
	}
	if !stale {
		s.failure = err
	}
	if !stale && err == nil {
		s.Phase = Running
	} else if h != nil {
		m.stop(s)
	} else {
		m.released(s)
	}
	m.notify()
}

// released retires the reservation and preserves any current runner failure.
func (m *Manager) released(s *slot) {
	s.handle, s.Active, s.Err = nil, 0, s.failure
	if s.Err != nil {
		s.Phase = Failed
	} else {
		s.Phase, s.Instance = Idle, Instance{}
	}
	m.reconcile()
}

// stop fences the handle until Close succeeds. Failed cleanup blocks replacement.
func (m *Manager) stop(s *slot) {
	s.Phase, s.Err = Stopping, s.failure
	m.notify()
	go func() {
		err := s.handle.Close()
		m.mu.Lock()
		defer m.mu.Unlock()
		if err != nil {
			s.Phase, s.Err = StopFailed, err
		} else {
			m.released(s)
		}
		m.notify()
	}()
}

// Fail reports an unexpected exit during startup or use. The manager still
// owns cleanup. Late reports and exits during intentional shutdown are ignored.
func (m *Manager) Fail(i Instance, err error) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.slots[i.NetworkID]
	if err == nil || s == nil || s.Instance != i || s.failure != nil {
		return false
	}
	switch s.Phase {
	case Running:
		if s.Mode == Standalone {
			s.failure = err
		}
		m.stop(s)
	case Starting:
		if s.cancel == nil {
			return false
		}
		s.failure = err
		s.cancelStart()
	default:
		return false
	}
	return true
}

// Retry retries a failed operation for exactly the observed instance.
func (m *Manager) Retry(i Instance) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.slots[i.NetworkID]
	if s == nil || s.Instance != i {
		return false
	}
	switch s.Phase {
	case Failed:
		s.Phase, s.Err, s.failure = Idle, nil, nil
		m.reconcile()
	case StopFailed:
		m.stop(s)
	default:
		return false
	}
	return true
}

// trackedConn releases one dependency after the underlying close completes.
type trackedConn struct {
	net.Conn
	closeOnce func() error
}

// Close returns the original close result even on repeated calls.
func (c *trackedConn) Close() error { return c.closeOnce() }

// Track pins a local path until the returned connection is closed, even if
// Close fails. On rejection it returns nil and the caller retains ownership.
func (m *Manager) Track(i Instance, conn net.Conn) net.Conn {
	if conn == nil {
		return nil
	}
	release := m.Acquire(i)
	if release == nil {
		return nil
	}
	return &trackedConn{conn, sync.OnceValue(func() error { defer release(); return conn.Close() })}
}

// Acquire pins a running instance for one dependent stream. Return nil if
// admission closed. Call the idempotent release on stream close or setup failure.
// Delegation drains streams. Disable, suspend and configuration replacement revoke them.
func (m *Manager) Acquire(i Instance) func() {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.slots[i.NetworkID]
	if s == nil || s.Instance != i || s.Mode != Standalone || s.Phase != Running {
		return nil
	}
	s.Active++
	m.notify()
	return sync.OnceFunc(func() {
		m.mu.Lock()
		defer m.mu.Unlock()
		if s.Instance == i && s.Active > 0 {
			s.Active--
			if s.Active == 0 && s.Phase == Running && s.Mode != Standalone {
				m.stop(s)
			}
			m.notify()
		}
	})
}
