package bridge

import (
	"context"
	"errors"
	"net"
	"sort"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultIdleGrace is the default delay after an app leaves foreground with zero
	// active activity leases before transitioning to its BackgroundPolicy state
	// (BackgroundSuspend or BackgroundPassiveInbound).
	DefaultIdleGrace = 15 * time.Second
	// defaultReconnectInitial is the initial retry delay when Watch or PassiveInbound reconnects.
	defaultReconnectInitial = 1 * time.Second
	// defaultReconnectMax caps exponential reconnection backoff.
	defaultReconnectMax = 30 * time.Second
	// defaultArbitrateDebounce matches arbitrator.DefaultDisconnectDebounce for one-shot re-evaluation.
	defaultArbitrateDebounce = 3 * time.Second
)

// BackgroundPolicy controls how Manager behaves after IdleGrace when the app is
// backgrounded (Foreground == false) with zero active activity leases (ActiveLeases == 0).
type BackgroundPolicy string

const (
	// BackgroundSuspend (default) is for client-role apps (especially on Android):
	// after IdleGrace with Foreground == false && ActiveLeases == 0, Manager tears
	// down OpWatch, ServiceRegistration, AcquireLease, and ListenInbound, notifies
	// Arbitrate(nil), and calls OnIdleSuspend (e.g. MyGoBridgeClient.close() -> unbindService)
	// so Android's Cached-App Freezer freezes the app at 0% CPU and Easytier-MyGo enters StateStandby.
	BackgroundSuspend BackgroundPolicy = "suspend"

	// BackgroundPassiveInbound is for server-role apps that accept unsolicited
	// background inbound connections (e.g. a phone companion waiting for a PC connection):
	// after IdleGrace with Foreground == false && ActiveLeases == 0, Manager CLOSES OpWatch
	// (so the hub performs zero periodic peer/detail snapshots while UI is hidden) and holds
	// NO hub AcquireLease, while keeping ServiceRegistration (and ListenInbound ONLY when
	// Dataplane requires userspace inbound forwarding, e.g. DataplaneAndroidUserspace)
	// open with zero periodic timers (epoll_wait only). Re-entering foreground or calling
	// AcquireActivity immediately re-opens OpWatch (and AcquireLease while activeRefs > 0).
	BackgroundPassiveInbound BackgroundPolicy = "passive_inbound"
)

// ManagerState summarizes the current lifecycle and connectivity state of a Manager.
type ManagerState string

const (
	// ManagerStateSuspended indicates the manager is fully idle-suspended with zero
	// active hub streams, zero sessions, and zero background timers.
	ManagerStateSuspended ManagerState = "suspended"
	// ManagerStatePassiveInbound indicates BackgroundPassiveInbound is active:
	// OpWatch is closed, no hub AcquireLease is held, and ServiceRegistration (plus
	// ListenInbound only when required by Dataplane) stays open with zero timers.
	ManagerStatePassiveInbound ManagerState = "passive_inbound"
	// ManagerStateConnecting indicates the manager is active and opening or reconnecting OpWatch.
	ManagerStateConnecting ManagerState = "connecting"
	// ManagerStateConnected indicates an active OpWatch stream is receiving hub updates.
	ManagerStateConnected ManagerState = "connected"
	// ManagerStateDisconnected indicates the manager is active but the hub is currently unreachable.
	ManagerStateDisconnected ManagerState = "disconnected"
	// ManagerStateDisabled indicates the manager has been explicitly disabled or closed.
	ManagerStateDisabled ManagerState = "disabled"
)

// ManagerConfig configures a role-aware, zero-polling bridge.Manager.
type ManagerConfig struct {
	// Client talks to the local App Network Assistant hub. Defaults to NewDefaultClient().
	Client *Client
	// AppID identifies this sibling app for standby keep-awake leases.
	// Falls back to Service.AppID when omitted.
	AppID string
	// AppName is the human-readable sibling app name sent in lease requests.
	// Falls back to Service.AppName when omitted.
	AppName string
	// Service is an optional local service registration maintained while connected or
	// in BackgroundPassiveInbound mode.
	Service *ServiceRegistration

	// InitialForeground starts the manager in the foreground state when true.
	InitialForeground bool
	// BackgroundPolicy controls background idle behavior (default BackgroundSuspend).
	BackgroundPolicy BackgroundPolicy
	// Disabled starts the manager disabled until SetEnabled(true) is called.
	Disabled bool

	// IdleGrace is the delay after leaving foreground with zero active leases before
	// transitioning to BackgroundPolicy. Zero uses DefaultIdleGrace (15s); negative
	// transitions immediately.
	IdleGrace time.Duration
	// ReconnectInitial is the first retry delay when hub is unreachable (default 1s).
	ReconnectInitial time.Duration
	// ReconnectMax caps retry backoff when hub is unreachable (default 30s).
	ReconnectMax time.Duration
	// ArbitrateDebounce sets the one-shot delay used when Arbitrate reports a pending
	// hub-disconnect debounce (default 3s, matching arbitrator.DefaultDisconnectDebounce).
	ArbitrateDebounce time.Duration

	// ListenFilter decides whether Manager should maintain Client.ListenInbound for the
	// registered Service on a given hub Status. Defaults to DataplaneNeedsInboundForward.
	ListenFilter func(Status) bool
	// OnInbound handles accepted inbound virtual streams when ListenInbound is active.
	OnInbound func(net.Conn)

	// Arbitrate is an optional callback (such as arbitrator.Arbitrator.ManagerHook) invoked
	// on every hub Status update, disconnect, suspend, or TriggerArbitrate call. Returning
	// true indicates a pending disconnect debounce and arms one bounded re-evaluation timer.
	Arbitrate func(hub *Status) (debouncePending bool)
	// OnUpdate is invoked outside internal locks whenever Manager state, Status, or Peers change.
	OnUpdate func(ManagerSnapshot)
	// OnIdleSuspend is invoked outside internal locks after all bridge sockets/sessions have
	// been torn down on full idle suspend (for example, calling MyGoBridgeClient.close() on Android).
	OnIdleSuspend func()
	// OnWake is invoked outside internal locks when Manager resumes from full suspended state.
	OnWake func()
}

// ManagerSnapshot is an immutable point-in-time view of a Manager's state.
type ManagerSnapshot struct {
	State             ManagerState     `json:"state"`
	BackgroundPolicy  BackgroundPolicy `json:"background_policy"`
	Enabled           bool             `json:"enabled"`
	Foreground        bool             `json:"foreground"`
	Suspended         bool             `json:"suspended"`
	WatchActive       bool             `json:"watch_active"`
	Connected         bool             `json:"connected"`
	ActiveLeases      int              `json:"active_leases"`
	LeaseReasons      []string         `json:"lease_reasons,omitempty"`
	LeaseHeldOnHub    bool             `json:"lease_held_on_hub"`
	ServiceRegistered bool             `json:"service_registered"`
	InboundListening  bool             `json:"inbound_listening"`
	Status            *Status          `json:"status,omitempty"`
	Peers             []PeerRecord     `json:"peers,omitempty"`
	LastError         error            `json:"-"`
	UpdatedAt         time.Time        `json:"updated_at,omitempty"`
}

// Manager coordinates role-aware, zero-polling App Network Assistant connectivity
// across foreground/background lifecycle transitions and reference-counted activity leases.
//
// Invariants:
//   - Zero periodic polling tickers.
//   - OpWatch runs ONLY while active (Foreground || ActiveLeases > 0 || EnsureAwake grace)
//     and is closed automatically after IdleGrace even in BackgroundPassiveInbound mode.
//   - Client.AcquireLease is held STRICTLY while AcquireActivity references remain open
//     (activeRefs > 0) and released immediately when activeRefs drops to 0.
//   - BackgroundSuspend tears down all streams/sessions and calls OnIdleSuspend after IdleGrace.
//   - BackgroundPassiveInbound keeps ServiceRegistration (and ListenInbound only if required
//     by Dataplane) open with zero timers so the hub enters zero-timer passive listen mode.
type Manager struct {
	cfg               ManagerConfig
	client            *Client
	idleGrace         time.Duration
	reconnectInitial  time.Duration
	reconnectMax      time.Duration
	arbitrateDebounce time.Duration
	listenFilter      func(Status) bool

	mu               sync.Mutex
	enabled          bool
	foreground       bool
	bgPolicy         BackgroundPolicy
	suspended        bool
	closed           bool
	sessionRunning   bool
	watchRunning     bool
	connected        bool
	state            ManagerState
	status           *Status
	peers            []PeerRecord
	lastErr          error
	updatedAt        time.Time
	service          *ServiceRegistration
	serviceGen       uint64
	leaseCounter     uint64
	activeLeases     map[uint64]string
	leaseHeldOnHub   bool
	serviceHeldOnHub bool
	inboundActive    bool

	epoch            uint64
	watchEpoch       uint64
	attemptSeq       uint64
	sessionCtx       context.Context
	sessionCancel    context.CancelFunc
	sessionWG        *sync.WaitGroup
	watchCancel      context.CancelFunc
	watchDone        chan struct{}
	teardownDone     chan struct{}
	wakeRetryCh      chan struct{}
	reconcileCh      chan struct{}
	svcSession       *Session
	leaseSession     *Session
	inboundListeners []net.Listener

	idleTimer *time.Timer
	arbTimer  *time.Timer

	parentCtx    context.Context
	parentStop   func() bool
	attemptCond  *sync.Cond
	stateSeq     uint64
	lastNotified uint64
	arbSeq       uint64
	lastArbSeq   uint64
	notifyActive bool
}

// DataplaneNeedsInboundForward reports whether a hub reporting st requires sibling
// apps to accept inbound virtual connections via Client.ListenInbound rather than
// receiving packets directly on an OS kernel listener.
// Returns: true for DataplaneAndroidUserspace, Android VPN per-app split-tunnel
// exclusions (DataplaneAndroidVPN with CallerRouted == false), and desktop
// DataplaneUserspaceSOCKS5 hubs advertising "listen.accept" or "inbound_forward".
func DataplaneNeedsInboundForward(st Status) bool {
	switch st.Dataplane {
	case DataplaneAndroidUserspace:
		return true
	case DataplaneAndroidVPN:
		return !st.CallerRouted
	case DataplaneUserspaceSOCKS5:
		for _, capName := range st.Capabilities {
			switch strings.ToLower(strings.TrimSpace(capName)) {
			case "listen.accept", "inbound_forward":
				return true
			}
		}
		return false
	default:
		return false
	}
}

// NewManager constructs a role-aware, zero-polling bridge Manager.
// Inputs: cfg configuring the hub client, BackgroundPolicy, optional Service, and hooks.
// Returns: an initialized *Manager ready for SetForeground, AcquireActivity, and EnsureAwake.
// Side effects: starts Watch if initially foreground, or PassiveInbound if BackgroundPassiveInbound
// with a Service; otherwise starts suspended with zero goroutines.
// Notes: Always call Close when shutting down to release any held sessions and listeners.
func NewManager(cfg ManagerConfig) *Manager {
	cli := cfg.Client
	if cli == nil {
		cli = NewDefaultClient()
	}
	idleGrace := cfg.IdleGrace
	if idleGrace == 0 {
		idleGrace = DefaultIdleGrace
	} else if idleGrace < 0 {
		idleGrace = 0
	}
	reInit := cfg.ReconnectInitial
	if reInit <= 0 {
		reInit = defaultReconnectInitial
	}
	reMax := cfg.ReconnectMax
	if reMax <= 0 {
		reMax = defaultReconnectMax
	}
	if reMax < reInit {
		reMax = reInit
	}
	arbDebounce := cfg.ArbitrateDebounce
	if arbDebounce <= 0 {
		arbDebounce = defaultArbitrateDebounce
	}
	listenFilter := cfg.ListenFilter
	if listenFilter == nil {
		listenFilter = DataplaneNeedsInboundForward
	}
	bgPolicy := normalizeBackgroundPolicy(cfg.BackgroundPolicy)

	appID := strings.TrimSpace(cfg.AppID)
	appName := strings.TrimSpace(cfg.AppName)
	var svcCopy *ServiceRegistration
	if cfg.Service != nil {
		cp := cloneServiceRegistration(*cfg.Service)
		svcCopy = &cp
		if appID == "" {
			appID = cp.AppID
		}
		if appName == "" {
			appName = cp.AppName
		}
	}
	cfg.AppID = appID
	cfg.AppName = appName
	cfg.BackgroundPolicy = bgPolicy

	enabled := !cfg.Disabled
	initialState := ManagerStateSuspended
	if !enabled {
		initialState = ManagerStateDisabled
	}

	m := &Manager{
		cfg:               cfg,
		client:            cli,
		idleGrace:         idleGrace,
		reconnectInitial:  reInit,
		reconnectMax:      reMax,
		arbitrateDebounce: arbDebounce,
		listenFilter:      listenFilter,
		enabled:           enabled,
		foreground:        cfg.InitialForeground,
		bgPolicy:          bgPolicy,
		suspended:         true,
		state:             initialState,
		service:           svcCopy,
		activeLeases:      map[uint64]string{},
		parentCtx:         context.Background(),
	}
	m.attemptCond = sync.NewCond(&m.mu)

	if m.enabled {
		m.mu.Lock()
		if m.wantsWatchLocked() {
			m.ensureActiveWatchLocked(false)
		} else if m.wantsPassiveInboundLocked() {
			m.ensurePassiveInboundLocked(false)
		}
		m.mu.Unlock()
		m.drainNotifications()
	}
	return m
}

// Start binds the Manager's lifetime to ctx so cancellation cleanly closes the manager.
// Side effects: reconciles active or passive-inbound state immediately when enabled.
func (m *Manager) Start(ctx context.Context) {
	if ctx == nil {
		return
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	if m.parentStop != nil {
		m.parentStop()
	}
	m.parentCtx = ctx
	m.parentStop = context.AfterFunc(ctx, func() {
		_ = m.Close()
	})
	if m.enabled {
		if m.wantsWatchLocked() {
			m.ensureActiveWatchLocked(true)
		} else if m.wantsPassiveInboundLocked() && !m.sessionRunning {
			m.ensurePassiveInboundLocked(true)
		}
	}
	m.mu.Unlock()
	m.drainNotifications()
}

// Client returns the underlying bridge.Client used by this Manager.
func (m *Manager) Client() *Client {
	return m.client
}

// Close permanently stops the Manager, tearing down OpWatch, ServiceRegistration,
// AcquireLease, and ListenInbound sessions and waiting for all goroutines to exit.
// Side effects: releases any held hub resources immediately; safe to call multiple times.
func (m *Manager) Close() error {
	m.mu.Lock()
	if m.closed {
		done := m.teardownDone
		m.mu.Unlock()
		if done != nil {
			<-done
		}
		return nil
	}
	m.closed = true
	m.enabled = false
	m.stopIdleTimerLocked()
	m.stopArbTimerLocked()
	if m.parentStop != nil {
		m.parentStop()
		m.parentStop = nil
	}
	done := m.beginFullTeardownLocked(ManagerStateDisabled, false)
	m.attemptCond.Broadcast()
	m.mu.Unlock()

	if done != nil {
		<-done
	}
	return nil
}

// SetEnabled enables or disables App Network Assistant integration.
// Disabling immediately tears down all hub sessions, releases any held wake lease,
// clears cached status, and re-runs arbitration with a nil hub status.
func (m *Manager) SetEnabled(enabled bool) {
	var waitDone chan struct{}
	m.mu.Lock()
	if m.closed || m.enabled == enabled {
		m.mu.Unlock()
		return
	}
	m.enabled = enabled
	m.stopIdleTimerLocked()
	if !enabled {
		m.stopArbTimerLocked()
		waitDone = m.beginFullTeardownLocked(ManagerStateDisabled, true)
		m.attemptCond.Broadcast()
	} else {
		if m.wantsWatchLocked() {
			m.ensureActiveWatchLocked(true)
		} else if m.wantsPassiveInboundLocked() {
			m.ensurePassiveInboundLocked(true)
		} else {
			m.suspended = true
			m.state = ManagerStateSuspended
			m.bumpStateLocked(false)
		}
	}
	m.mu.Unlock()

	if waitDone != nil {
		<-waitDone
	}
	m.drainNotifications()
}

// SetForeground updates whether the consuming app currently has a visible foreground UI.
// Entering foreground cancels any pending IdleGrace timer and starts/resumes OpWatch immediately;
// leaving foreground with zero active activity leases arms IdleGrace to transition into
// BackgroundSuspend or BackgroundPassiveInbound.
func (m *Manager) SetForeground(fg bool) {
	m.mu.Lock()
	if m.closed || m.foreground == fg {
		m.mu.Unlock()
		return
	}
	m.foreground = fg
	m.bumpStateLocked(false)
	if !m.enabled {
		m.mu.Unlock()
		m.drainNotifications()
		return
	}
	if fg {
		m.stopIdleTimerLocked()
		m.ensureActiveWatchLocked(true)
		m.signalWakeRetryLocked()
	} else if m.sessionRunning && !m.wantsWatchLocked() {
		m.armIdleTimerLocked()
	}
	m.mu.Unlock()
	m.drainNotifications()
}

// SetBackgroundPolicy switches between BackgroundSuspend (default for client apps) and
// BackgroundPassiveInbound (for server-role apps accepting unsolicited background inbound
// connections with OpWatch closed and no idle AcquireLease).
func (m *Manager) SetBackgroundPolicy(policy BackgroundPolicy) {
	norm := normalizeBackgroundPolicy(policy)
	m.mu.Lock()
	if m.closed || m.bgPolicy == norm {
		m.mu.Unlock()
		return
	}
	m.bgPolicy = norm
	m.bumpStateLocked(false)
	if !m.enabled {
		m.mu.Unlock()
		m.drainNotifications()
		return
	}
	if !m.wantsWatchLocked() {
		if m.wantsPassiveInboundLocked() {
			m.stopIdleTimerLocked()
			if !m.sessionRunning {
				m.ensurePassiveInboundLocked(true)
			} else if m.watchRunning {
				// Still inside an active grace period or just transitioning; arm grace to close OpWatch.
				m.armIdleTimerLocked()
			}
		} else if m.sessionRunning {
			// Switched back to BackgroundSuspend while already backgrounded and idle.
			m.armIdleTimerLocked()
		}
	}
	m.mu.Unlock()
	m.drainNotifications()
}

// SetService updates or clears the local ServiceRegistration maintained while connected
// or in BackgroundPassiveInbound mode. Passing nil unregisters any currently registered
// service immediately and falls back to BackgroundSuspend when idle.
func (m *Manager) SetService(reg *ServiceRegistration) {
	var oldSess *Session
	var oldListeners []net.Listener
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	if reg == nil {
		m.service = nil
	} else {
		cp := cloneServiceRegistration(*reg)
		m.service = &cp
		if m.cfg.AppID == "" && cp.AppID != "" {
			m.cfg.AppID = cp.AppID
		}
		if m.cfg.AppName == "" && cp.AppName != "" {
			m.cfg.AppName = cp.AppName
		}
	}
	m.serviceGen++
	oldSess = m.svcSession
	m.svcSession = nil
	m.serviceHeldOnHub = false
	oldListeners = m.inboundListeners
	m.inboundListeners = nil
	m.inboundActive = false
	m.bumpStateLocked(false)

	if m.enabled && !m.wantsWatchLocked() {
		if m.wantsPassiveInboundLocked() {
			m.stopIdleTimerLocked()
			if !m.sessionRunning {
				m.ensurePassiveInboundLocked(true)
			} else {
				m.signalReconcileLocked()
			}
		} else if m.sessionRunning {
			m.armIdleTimerLocked()
		}
	} else {
		m.signalReconcileLocked()
	}
	m.mu.Unlock()

	if oldSess != nil {
		_ = oldSess.Close()
	}
	for _, ln := range oldListeners {
		_ = ln.Close()
	}
	m.drainNotifications()
}

// AcquireActivity acquires a reference-counted activity lease for an active session or
// transfer (such as remote desktop streaming, file transfer, or media sync). While at
// least one activity reference is open, Manager keeps OpWatch active and holds a hub
// standby keep-awake lease via Client.AcquireLease. Calling the returned release function
// decrements the counter and releases the hub wake lease IMMEDIATELY when activeRefs drops
// to zero so Android Easytier-MyGo can enter zero-timer PassiveInbound or StateStandby.
// Inputs: reason describing the active operation (e.g. "remote-desktop", "media-sync").
// Returns: an idempotent release function that MUST be called when the activity finishes.
func (m *Manager) AcquireActivity(reason string) func() {
	cleanReason := strings.TrimSpace(reason)
	if cleanReason == "" {
		cleanReason = "active-session"
	}

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return func() {}
	}
	m.leaseCounter++
	id := m.leaseCounter
	m.activeLeases[id] = cleanReason
	m.stopIdleTimerLocked()
	m.bumpStateLocked(false)
	if m.enabled {
		m.ensureActiveWatchLocked(true)
		m.signalWakeRetryLocked()
		m.signalReconcileLocked()
	}
	m.mu.Unlock()
	m.drainNotifications()

	var once sync.Once
	return func() {
		once.Do(func() {
			var closeLease *Session
			m.mu.Lock()
			if _, ok := m.activeLeases[id]; !ok {
				m.mu.Unlock()
				return
			}
			delete(m.activeLeases, id)
			if len(m.activeLeases) == 0 {
				closeLease = m.leaseSession
				m.leaseSession = nil
				m.leaseHeldOnHub = false
				if m.enabled && m.sessionRunning && !m.wantsWatchLocked() {
					m.armIdleTimerLocked()
				}
			}
			m.bumpStateLocked(false)
			m.signalReconcileLocked()
			m.mu.Unlock()

			// Release the hub wake lease immediately so Android can enter PassiveInbound or StateStandby.
			if closeLease != nil {
				_ = closeLease.Close()
			}
			m.drainNotifications()
		})
	}
}

// EnsureAwake immediately resumes a suspended or PassiveInbound Manager into active
// OpWatch mode (or resets any reconnect backoff) and waits until either the hub delivers
// a live Status, the immediate dial attempt fails (e.g. ErrUnavailable), or ctx expires.
// Notes: If called while backgrounded with zero active activity leases, IdleGrace is
// armed automatically so the manager returns to its BackgroundPolicy state after use.
func (m *Manager) EnsureAwake(ctx context.Context) (*Status, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, ErrClosed
	}
	if !m.enabled {
		m.mu.Unlock()
		return nil, ErrUnavailable
	}
	if m.sessionRunning && m.watchRunning && m.connected && m.status != nil {
		st := cloneStatusPtr(m.status)
		if !m.wantsWatchLocked() {
			m.armIdleTimerLocked()
		}
		m.mu.Unlock()
		return st, nil
	}

	startSeq := m.attemptSeq
	m.stopIdleTimerLocked()
	m.ensureActiveWatchLocked(true)
	m.signalWakeRetryLocked()
	if !m.wantsWatchLocked() {
		m.armIdleTimerLocked()
	}
	m.mu.Unlock()

	m.drainNotifications()

	stop := context.AfterFunc(ctx, func() {
		m.mu.Lock()
		m.attemptCond.Broadcast()
		m.mu.Unlock()
	})
	defer stop()

	m.mu.Lock()
	defer m.mu.Unlock()
	for {
		if m.closed {
			return nil, ErrClosed
		}
		if !m.enabled {
			return nil, ErrUnavailable
		}
		if m.connected && m.status != nil {
			return cloneStatusPtr(m.status), nil
		}
		if m.attemptSeq > startSeq && m.lastErr != nil {
			return nil, m.lastErr
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		m.attemptCond.Wait()
	}
}

// TriggerArbitrate immediately re-invokes the configured Arbitrate callback using
// the latest cached hub Status (or nil when disconnected/suspended).
func (m *Manager) TriggerArbitrate() {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	m.arbSeq++
	m.stateSeq++
	m.mu.Unlock()
	m.drainNotifications()
}

// Snapshot returns a deep-copied snapshot of the Manager's current state, hub Status,
// and discovered Peers safe for concurrent inspection.
func (m *Manager) Snapshot() ManagerSnapshot {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.snapshotLocked()
}

// IsSuspended reports whether the Manager is currently fully idle-suspended (or disabled/closed).
func (m *Manager) IsSuspended() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.suspended || !m.enabled || m.closed
}

// Status returns a defensive copy of the latest cached hub Status, or nil if unavailable.
func (m *Manager) Status() *Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return cloneStatusPtr(m.status)
}

// Peers returns a defensive copy of the latest cached hub Peers slice.
func (m *Manager) Peers() []PeerRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return clonePeerRecords(m.peers)
}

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
		return m.epoch, m.teardownDone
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

	wg.Add(1)
	go m.reconcileLoop(sCtx, epoch, prevTeardown, recCh, wg)

	if emitWake && wasSuspended && m.cfg.OnWake != nil {
		wakeFn := m.cfg.OnWake
		go wakeFn()
	}
	return epoch, prevTeardown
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
	m.watchRunning = true
	m.watchCancel = wCancel
	m.watchDone = wDone
	m.wakeRetryCh = wakeCh
	if m.connected && m.status != nil {
		m.state = ManagerStateConnected
	} else {
		m.state = ManagerStateConnecting
	}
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
	wCancel := m.watchCancel
	sCancel := m.sessionCancel
	wg := m.sessionWG
	svcSess := m.svcSession
	leaseSess := m.leaseSession
	listeners := m.inboundListeners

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
	m.inboundListeners = nil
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
		for _, ln := range listeners {
			_ = ln.Close()
		}
		if wCancel != nil {
			wCancel()
		}
		if sCancel != nil {
			sCancel()
		}
		if wg != nil {
			wg.Wait()
		}

		// Invoke OnIdleSuspend only after every bridge socketpair/Unix connection has closed,
		// and only if no new wake epoch started in the meantime.
		if invokeIdleSuspend && m.cfg.OnIdleSuspend != nil {
			m.mu.Lock()
			stillSuspended := !m.sessionRunning && m.epoch == myEpoch
			m.mu.Unlock()
			if stillSuspended {
				m.cfg.OnIdleSuspend()
			}
		}
	}()
	return done
}

// armIdleTimerLocked schedules one-shot idle transition after IdleGrace.
func (m *Manager) armIdleTimerLocked() {
	m.stopIdleTimerLocked()
	myEpoch := m.epoch
	delay := m.idleGrace
	if delay == 0 {
		go m.applyIdlePolicy(myEpoch)
		return
	}
	m.idleTimer = time.AfterFunc(delay, func() {
		m.applyIdlePolicy(myEpoch)
	})
}

// applyIdlePolicy executes the configured BackgroundPolicy if Manager is still idle.
func (m *Manager) applyIdlePolicy(expectedEpoch uint64) {
	m.mu.Lock()
	if m.closed || !m.enabled || !m.sessionRunning || m.epoch != expectedEpoch || m.wantsWatchLocked() {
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
	if m.wakeRetryCh == nil {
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

// watchLoop runs the single event-driven OpWatch stream while active, reconnecting
// with bounded exponential backoff only while active (exits immediately on PassiveInbound or Suspend).
func (m *Manager) watchLoop(
	ctx context.Context,
	epoch uint64,
	watchEpoch uint64,
	prevTeardown chan struct{},
	prevWatchDone chan struct{},
	wakeRetryCh <-chan struct{},
	watchDone chan struct{},
	wg *sync.WaitGroup,
) {
	defer wg.Done()
	defer close(watchDone)

	if prevTeardown != nil {
		select {
		case <-prevTeardown:
		case <-ctx.Done():
			return
		}
	}
	if prevWatchDone != nil {
		select {
		case <-prevWatchDone:
		case <-ctx.Done():
			return
		}
	}

	backoff := m.reconnectInitial
	for ctx.Err() == nil {
		sawEvent := false
		sawPeers := false
		err := m.client.Watch(ctx, func(ev WatchEvent) {
			if ctx.Err() != nil {
				return
			}
			firstEvent := !sawEvent
			sawEvent = true
			backoff = m.reconnectInitial

			m.mu.Lock()
			if m.epoch != epoch || m.watchEpoch != watchEpoch || !m.watchRunning {
				m.mu.Unlock()
				return
			}
			statusChanged := false
			if ev.Status != nil {
				cp := cloneStatus(*ev.Status)
				m.status = &cp
				statusChanged = true
			}
			kindLower := strings.ToLower(strings.TrimSpace(ev.Kind))
			if ev.Peers != nil || kindLower == "peers" || kindLower == "snapshot" {
				m.peers = clonePeerRecords(ev.Peers)
				sawPeers = true
			}
			m.connected = true
			m.state = ManagerStateConnected
			m.lastErr = nil
			m.updatedAt = time.Now()
			if firstEvent {
				m.attemptSeq++
			}
			m.bumpStateLocked(statusChanged || firstEvent)
			m.signalReconcileLocked()
			m.attemptCond.Broadcast()
			m.mu.Unlock()

			// If an older hub emits only a Status event on initial Watch connect, fetch
			// Peers once on connect (never on a ticker) so Manager.Peers() is populated.
			if firstEvent && !sawPeers && ev.Status != nil {
				m.mu.Lock()
				if m.epoch == epoch && m.sessionRunning && m.sessionWG != nil {
					swg := m.sessionWG
					swg.Add(1)
					m.mu.Unlock()
					go m.fetchInitialPeersOnce(ctx, epoch, watchEpoch, swg)
				} else {
					m.mu.Unlock()
				}
			}
			m.drainNotifications()
		})

		if ctx.Err() != nil {
			return
		}

		// Watch stream ended or failed while active: drop ephemeral sessions and
		// notify arbitration so disconnect debounce begins cleanly.
		var dropSvc, dropLease *Session
		var dropListeners []net.Listener
		m.mu.Lock()
		if m.epoch != epoch || m.watchEpoch != watchEpoch || !m.watchRunning {
			m.mu.Unlock()
			return
		}
		wasConnected := m.connected
		m.connected = false
		m.status = nil
		m.peers = nil
		m.lastErr = err
		m.state = ManagerStateDisconnected
		m.attemptSeq++
		dropSvc = m.svcSession
		m.svcSession = nil
		m.serviceHeldOnHub = false
		dropLease = m.leaseSession
		m.leaseSession = nil
		m.leaseHeldOnHub = false
		dropListeners = m.inboundListeners
		m.inboundListeners = nil
		m.inboundActive = false
		m.bumpStateLocked(wasConnected)
		m.attemptCond.Broadcast()
		m.mu.Unlock()

		if dropLease != nil {
			_ = dropLease.Close()
		}
		if dropSvc != nil {
			_ = dropSvc.Close()
		}
		for _, ln := range dropListeners {
			_ = ln.Close()
		}
		m.drainNotifications()

		timer := time.NewTimer(backoff)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-wakeRetryCh:
			timer.Stop()
			backoff = m.reconnectInitial
		case <-timer.C:
			backoff *= 2
			if backoff > m.reconnectMax {
				backoff = m.reconnectMax
			}
		}
	}
}

// fetchInitialPeersOnce populates initial peers once when a hub's initial Watch event omits Peers.
func (m *Manager) fetchInitialPeersOnce(ctx context.Context, epoch, watchEpoch uint64, wg *sync.WaitGroup) {
	defer wg.Done()
	pCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	peers, err := m.client.Peers(pCtx)
	if err != nil || ctx.Err() != nil {
		return
	}
	m.mu.Lock()
	if m.epoch != epoch || m.watchEpoch != watchEpoch || !m.watchRunning || !m.connected || m.peers != nil {
		m.mu.Unlock()
		return
	}
	m.peers = clonePeerRecords(peers)
	m.updatedAt = time.Now()
	m.bumpStateLocked(false)
	m.mu.Unlock()
	m.drainNotifications()
}

// reconcileLoop event-drivenly synchronizes RegisterServiceSession, AcquireLease,
// and ListenInbound sessions with the Manager's desired state across Active and PassiveInbound modes.
func (m *Manager) reconcileLoop(ctx context.Context, epoch uint64, prevTeardown chan struct{}, reconcileCh <-chan struct{}, wg *sync.WaitGroup) {
	defer wg.Done()
	if prevTeardown != nil {
		select {
		case <-prevTeardown:
		case <-ctx.Done():
			return
		}
	}
	backoff := m.reconnectInitial
	for {
		select {
		case <-ctx.Done():
			return
		case <-reconcileCh:
		}
		for ctx.Err() == nil {
			needRetry := m.reconcileResourcesOnce(ctx, epoch)
			if !needRetry {
				backoff = m.reconnectInitial
				break
			}
			// Only retry in PassiveInbound when the hub was transiently unavailable while trying
			// to establish ServiceRegistration; in Active mode watchLoop drives reconnects.
			timer := time.NewTimer(backoff)
			select {
			case <-ctx.Done():
				timer.Stop()
				return
			case <-reconcileCh:
				timer.Stop()
				backoff = m.reconnectInitial
			case <-timer.C:
				backoff *= 2
				if backoff > m.reconnectMax {
					backoff = m.reconnectMax
				}
			}
		}
	}
}

// reconcileResourcesOnce aligns ServiceRegistration, AcquireLease, and ListenInbound
// with desired state. Returns true only when PassiveInbound needs a retry backoff.
func (m *Manager) reconcileResourcesOnce(ctx context.Context, epoch uint64) bool {
	m.mu.Lock()
	if m.epoch != epoch || !m.sessionRunning {
		m.mu.Unlock()
		return false
	}
	inPassiveOnly := !m.watchRunning && m.wantsPassiveInboundLocked()
	hasStatus := m.status != nil
	connected := m.connected
	m.mu.Unlock()

	// If started directly in PassiveInbound (or reconnecting after hub restart while in
	// PassiveInbound without OpWatch), perform one single Status check to learn Dataplane.
	if inPassiveOnly && (!connected || !hasStatus) {
		sCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		st, err := m.client.Status(sCtx)
		cancel()
		if err != nil {
			m.mu.Lock()
			if m.epoch == epoch && m.sessionRunning && !m.watchRunning {
				m.lastErr = err
				m.bumpStateLocked(false)
			}
			m.mu.Unlock()
			m.drainNotifications()
			return true
		}
		m.mu.Lock()
		if m.epoch == epoch && m.sessionRunning {
			cp := cloneStatus(st)
			m.status = &cp
			m.connected = true
			m.lastErr = nil
			m.updatedAt = time.Now()
			if !m.watchRunning {
				m.state = ManagerStatePassiveInbound
			}
			m.bumpStateLocked(true)
		}
		m.mu.Unlock()
		m.drainNotifications()
	}

	m.mu.Lock()
	if m.epoch != epoch || !m.sessionRunning || !m.connected || m.status == nil {
		m.mu.Unlock()
		return false
	}
	st := cloneStatus(*m.status)
	needSvc := m.service != nil && m.svcSession == nil
	var svcReg ServiceRegistration
	var svcGen uint64
	if m.service != nil {
		svcReg = cloneServiceRegistration(*m.service)
		svcGen = m.serviceGen
	}

	// AcquireLease is held STRICTLY while activeLeases > 0 (never while idle in PassiveInbound!).
	wantLease := len(m.activeLeases) > 0 && m.cfg.AppID != ""
	needLease := wantLease && m.leaseSession == nil
	leaseReason := m.joinedLeaseReasonsLocked()
	var dropLease *Session
	if !wantLease && m.leaseSession != nil {
		dropLease = m.leaseSession
		m.leaseSession = nil
		m.leaseHeldOnHub = false
		m.bumpStateLocked(false)
	}

	// ListenInbound is held ONLY when Dataplane requires userspace inbound forwarding
	// (e.g. DataplaneAndroidUserspace); in Android VPN / desktop TUN mode it stays off.
	wantInbound := m.service != nil && m.cfg.OnInbound != nil && m.listenFilter(st)
	needInbound := wantInbound && len(m.inboundListeners) == 0
	var dropInbound []net.Listener
	if !wantInbound && len(m.inboundListeners) > 0 {
		dropInbound = m.inboundListeners
		m.inboundListeners = nil
		m.inboundActive = false
		m.bumpStateLocked(false)
	}
	m.mu.Unlock()

	if dropLease != nil {
		_ = dropLease.Close()
	}
	for _, ln := range dropInbound {
		_ = ln.Close()
	}

	retryPassive := false

	// 1. Register service session if needed.
	if needSvc {
		rCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		sess, err := m.client.RegisterServiceSession(rCtx, svcReg)
		cancel()
		if err != nil {
			if inPassiveOnly {
				retryPassive = true
			}
		} else {
			keep := false
			var swg *sync.WaitGroup
			m.mu.Lock()
			if m.epoch == epoch && m.sessionRunning && m.connected && m.service != nil && m.serviceGen == svcGen && m.svcSession == nil && m.sessionWG != nil {
				m.svcSession = sess
				m.serviceHeldOnHub = true
				m.bumpStateLocked(false)
				swg = m.sessionWG
				swg.Add(1)
				keep = true
			}
			m.mu.Unlock()
			if !keep {
				_ = sess.Close()
			} else {
				go m.watchSessionDrop(ctx, epoch, sess, true, swg)
			}
		}
	}

	// 2. Acquire hub wake lease ONLY while activeLeases > 0.
	if needLease {
		lCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		sess, err := m.client.AcquireLease(lCtx, LeaseRequest{
			AppID:   m.cfg.AppID,
			AppName: m.cfg.AppName,
			Reason:  leaseReason,
		})
		cancel()
		if err == nil {
			keep := false
			var swg *sync.WaitGroup
			m.mu.Lock()
			if m.epoch == epoch && m.sessionRunning && m.connected && len(m.activeLeases) > 0 && m.leaseSession == nil && m.sessionWG != nil {
				m.leaseSession = sess
				m.leaseHeldOnHub = true
				m.bumpStateLocked(false)
				swg = m.sessionWG
				swg.Add(1)
				keep = true
			}
			m.mu.Unlock()
			if !keep {
				_ = sess.Close()
			} else {
				go m.watchSessionDrop(ctx, epoch, sess, false, swg)
			}
		}
	}

	// 3. Start ListenInbound listeners when needed (e.g. android_userspace).
	if needInbound {
		protos := svcReg.Protos
		if len(protos) == 0 {
			protos = []string{"tcp"}
		}
		var created []net.Listener
		for _, proto := range protos {
			ln := m.client.ListenInbound(ctx, ListenRequest{
				AppID:   svcReg.AppID,
				Service: svcReg.Service,
				Port:    svcReg.Port,
				Proto:   proto,
			})
			created = append(created, ln)
		}
		keep := false
		m.mu.Lock()
		if m.epoch == epoch && m.sessionRunning && m.connected && m.service != nil && m.serviceGen == svcGen && len(m.inboundListeners) == 0 {
			m.inboundListeners = created
			m.inboundActive = true
			m.bumpStateLocked(false)
			keep = true
		}
		m.mu.Unlock()
		if !keep {
			for _, ln := range created {
				_ = ln.Close()
			}
		} else {
			for _, ln := range created {
				m.mu.Lock()
				wg := m.sessionWG
				if m.epoch == epoch && wg != nil {
					wg.Add(1)
					m.mu.Unlock()
					go m.acceptInboundLoop(ctx, ln, wg)
				} else {
					m.mu.Unlock()
					_ = ln.Close()
				}
			}
		}
	}

	m.drainNotifications()
	return retryPassive
}

// watchSessionDrop clears the tracked session pointer when the hub closes a persistent session.
func (m *Manager) watchSessionDrop(ctx context.Context, epoch uint64, sess *Session, isService bool, wg *sync.WaitGroup) {
	defer wg.Done()
	select {
	case <-sess.Done():
	case <-ctx.Done():
		return
	}
	var dropInbound []net.Listener
	m.mu.Lock()
	if m.epoch != epoch || !m.sessionRunning {
		m.mu.Unlock()
		return
	}
	changed := false
	arbitrate := false
	if isService && m.svcSession == sess {
		m.svcSession = nil
		m.serviceHeldOnHub = false
		changed = true
		// In PassiveInbound (no OpWatch), service session EOF signals hub disconnect/restart.
		if !m.watchRunning {
			if m.connected {
				arbitrate = true
			}
			m.connected = false
			m.status = nil
			dropInbound = m.inboundListeners
			m.inboundListeners = nil
			m.inboundActive = false
		}
	} else if !isService && m.leaseSession == sess {
		m.leaseSession = nil
		m.leaseHeldOnHub = false
		changed = true
	}
	if changed {
		m.bumpStateLocked(arbitrate)
		m.signalReconcileLocked()
	}
	m.mu.Unlock()
	for _, ln := range dropInbound {
		_ = ln.Close()
	}
	if changed {
		m.drainNotifications()
	}
}

// acceptInboundLoop forwards accepted virtual streams from ln to cfg.OnInbound until closed.
func (m *Manager) acceptInboundLoop(ctx context.Context, ln net.Listener, wg *sync.WaitGroup) {
	defer wg.Done()
	defer ln.Close()
	for ctx.Err() == nil {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, ErrClosed) {
				return
			}
			t := time.NewTimer(500 * time.Millisecond)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
			continue
		}
		if m.cfg.OnInbound != nil {
			go m.cfg.OnInbound(conn)
		} else {
			_ = conn.Close()
		}
	}
}

// drainNotifications delivers serialized, monotonic Arbitrate and OnUpdate callbacks
// outside internal locks without spawning background goroutines or risking re-entrant deadlocks.
func (m *Manager) drainNotifications() {
	m.mu.Lock()
	if m.notifyActive {
		m.mu.Unlock()
		return
	}
	m.notifyActive = true
	m.mu.Unlock()

	for {
		m.mu.Lock()
		if m.stateSeq == m.lastNotified && m.arbSeq == m.lastArbSeq {
			m.notifyActive = false
			m.mu.Unlock()
			return
		}
		snap := m.snapshotLocked()
		needArb := m.cfg.Arbitrate != nil && m.arbSeq != m.lastArbSeq
		needUpd := m.cfg.OnUpdate != nil && m.stateSeq != m.lastNotified
		m.lastArbSeq = m.arbSeq
		m.lastNotified = m.stateSeq
		arbFn := m.cfg.Arbitrate
		updFn := m.cfg.OnUpdate
		m.mu.Unlock()

		if needArb {
			pending := arbFn(cloneStatusPtr(snap.Status))
			m.handleArbitratePending(pending)
		}
		if needUpd {
			updFn(snap)
		}
	}
}

// handleArbitratePending arms or disarms a single one-shot timer for disconnect-debounce re-checks.
func (m *Manager) handleArbitratePending(pending bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if !pending || m.closed {
		m.stopArbTimerLocked()
		return
	}
	if m.arbTimer != nil {
		return
	}
	delay := m.arbitrateDebounce + 25*time.Millisecond
	m.arbTimer = time.AfterFunc(delay, func() {
		m.mu.Lock()
		m.arbTimer = nil
		if m.closed {
			m.mu.Unlock()
			return
		}
		m.arbSeq++
		m.stateSeq++
		m.mu.Unlock()
		m.drainNotifications()
	})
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
	reasons := m.leaseReasonsLocked()
	return ManagerSnapshot{
		State:             m.state,
		BackgroundPolicy:  m.bgPolicy,
		Enabled:           m.enabled,
		Foreground:        m.foreground,
		Suspended:         m.suspended,
		WatchActive:       m.watchRunning,
		Connected:         m.connected,
		ActiveLeases:      len(m.activeLeases),
		LeaseReasons:      reasons,
		LeaseHeldOnHub:    m.leaseHeldOnHub,
		ServiceRegistered: m.serviceHeldOnHub,
		InboundListening:  m.inboundActive,
		Status:            cloneStatusPtr(m.status),
		Peers:             clonePeerRecords(m.peers),
		LastError:         m.lastErr,
		UpdatedAt:         m.updatedAt,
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
	if len(reg.Meta) > 0 {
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
