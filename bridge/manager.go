package bridge

import (
	"context"
	"net"
	"reflect"
	"slices"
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

	// ListenFilter may further restrict negotiated TCP inbound forwarding.
	ListenFilter func(Status) bool
	// OnInbound takes ownership of each admitted stream, including its eventual Close.
	OnInbound func(net.Conn)

	// Arbitrate is an optional callback (such as arbitrator.Arbitrator.ManagerHook) invoked
	// on effective network changes, disconnect, suspend, or TriggerArbitrate. Returning
	// true indicates a pending disconnect debounce and arms one bounded re-evaluation timer.
	Arbitrate func(hub *Status) (debouncePending bool)
	// OnUpdate is invoked outside internal locks when lifecycle, routing, peers or resource state changes.
	OnUpdate func(ManagerSnapshot)
	// OnIdleSuspend is invoked outside internal locks after all bridge sockets/sessions have
	// been torn down on full idle suspend (for example, calling MyGoBridgeClient.close() on Android).
	OnIdleSuspend func()
	// OnWake is invoked outside internal locks when Manager resumes from full suspended state.
	OnWake func()
	// OnClose runs once after terminal teardown, including parent cancellation.
	// On Android wire androidbridge.IdleSuspendHook() here to unbind the native
	// connection. Keep any resumable core suspension logic in OnIdleSuspend only.
	OnClose func()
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
	// RegisteredServicePort belongs to the acknowledged registration, zero while pending.
	RegisteredServicePort uint16 `json:"registered_service_port,omitempty"`
	ServiceDesired        bool   `json:"service_desired"`
	LeaseDesired          bool   `json:"lease_desired"`
	InboundDesired        bool   `json:"inbound_desired"`
	// InboundListening indicates a pending TCP accept. InboundConfirmed requires a successful stream.
	InboundConfirmed bool         `json:"inbound_confirmed"`
	ServiceError     error        `json:"-"`
	LeaseError       error        `json:"-"`
	InboundError     error        `json:"-"`
	CapabilityError  error        `json:"-"`
	InboundListening bool         `json:"inbound_listening"`
	Status           *Status      `json:"status,omitempty"`
	Peers            []PeerRecord `json:"peers,omitempty"`
	LastError        error        `json:"-"`
	UpdatedAt        time.Time    `json:"updated_at,omitempty"`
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

	epoch                            uint64
	watchEpoch                       uint64
	attemptSeq                       uint64
	sessionCtx                       context.Context
	sessionCancel                    context.CancelFunc
	sessionWG                        *sync.WaitGroup
	watchCancel                      context.CancelFunc
	watchDone                        chan struct{}
	teardownDone                     chan struct{}
	wakeRetryCh                      chan struct{}
	reconcileCh                      chan struct{}
	svcSession                       *Session
	leaseSession                     *Session
	inboundDesired, inboundConfirmed bool
	resources                        [resourceCount]resourceState
	closedDone                       chan struct{}
	idleSeq                          uint64
	peerSeq                          uint64
	sessionReady                     chan struct{}
	starting                         bool
	watchRetrying                    bool

	idleTimer *time.Timer
	arbTimer  *time.Timer

	parentCtx     context.Context
	parentStop    func() bool
	attemptCond   *sync.Cond
	stateSeq      uint64
	lastNotified  uint64
	arbSeq        uint64
	lastArbSeq    uint64
	notifyActive  bool
	notifyWG      sync.WaitGroup
	blockingHooks int // callbacks that must return before shutdown can complete
}

// DataplaneNeedsInboundForward reports whether a hub reporting st requires sibling
// apps to accept inbound virtual connections via Client.ListenInbound rather than
// receiving packets directly on an OS kernel listener.
// Returns: true for DataplaneAndroidUserspace, Android VPN per-app split-tunnel
// exclusions (DataplaneAndroidVPN with CallerRouted == false), and desktop
// DataplaneUserspaceSOCKS5 hubs advertising a forwarding capability. Manager
// additionally requires CapabilityListenTCP before attempting a TCP accept.
func DataplaneNeedsInboundForward(st Status) bool {
	switch st.Dataplane {
	case DataplaneAndroidUserspace:
		return true
	case DataplaneAndroidVPN:
		return !st.CallerRouted
	case DataplaneUserspaceSOCKS5:
		for _, capName := range st.Capabilities {
			switch strings.ToLower(strings.TrimSpace(capName)) {
			case CapabilityListenTCP, "listen.accept", "inbound_forward":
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
		cp := normalizedService(*cfg.Service)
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
		closedDone:        make(chan struct{}),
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
	m.parentStop = context.AfterFunc(ctx, m.RequestClose)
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

// Close requests shutdown and normally waits for terminal cleanup. While a hook
// needed by teardown is executing, Close only requests shutdown to allow reentry.
// External owners requiring a completion barrier should always call WaitClosed.
func (m *Manager) Close() error {
	if m.requestClose() {
		m.WaitClosed()
	}
	return nil
}

// WaitClosed waits for manager workers, notifications and OnClose. Call it only
// outside hooks. Previously handed-off inbound streams belong to the caller.
func (m *Manager) WaitClosed() { <-m.closedDone }

// RequestClose initiates idempotent shutdown without waiting for the calling worker.
func (m *Manager) RequestClose() { m.requestClose() }

// requestClose revokes admission and reports whether waiting is safe at this point.
func (m *Manager) requestClose() bool {
	m.mu.Lock()
	wait := m.blockingHooks == 0
	if m.closed {
		m.mu.Unlock()
		return wait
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
	go func() {
		if done != nil {
			<-done
		}
		m.notifyWG.Wait()
		if m.cfg.OnClose != nil {
			m.mu.Lock()
			m.runHookLocked(m.cfg.OnClose)
			m.mu.Unlock()
		}
		close(m.closedDone)
	}()
	return wait
}

// runHookLocked admits a hook under mu and runs it unlocked. The owning worker
// joins teardown, so a reentrant Close must not wait for the hook to return.
func (m *Manager) runHookLocked(hook func()) {
	m.blockingHooks++
	m.mu.Unlock()
	hook()
	m.mu.Lock()
	m.blockingHooks--
}

// SetEnabled enables or disables App Network Assistant integration.
// Disabling revokes all resources immediately and drains their connections asynchronously.
// Subsequent sessions wait for teardown and the idle callback to finish.
func (m *Manager) SetEnabled(enabled bool) {
	m.mu.Lock()
	if m.closed || m.enabled == enabled {
		m.mu.Unlock()
		return
	}
	m.enabled = enabled
	m.stopIdleTimerLocked()
	if !enabled {
		m.stopArbTimerLocked()
		m.beginFullTeardownLocked(ManagerStateDisabled, true)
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

	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return
	}
	if reg == nil {
		if m.service == nil {
			m.mu.Unlock()
			return
		}
		m.service = nil
	} else {
		cp := normalizedService(*reg)
		if reflect.DeepEqual(m.service, &cp) {
			m.mu.Unlock()
			return
		}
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
	m.resetResourceLocked(serviceResource)
	m.stopInboundLocked()
	m.signalReconcileLocked()
	m.bumpStateLocked(false)

	if m.enabled && !m.wantsWatchLocked() {
		if m.wantsPassiveInboundLocked() {
			m.stopIdleTimerLocked()
			if !m.sessionRunning {
				m.ensurePassiveInboundLocked(true)
			} else if m.watchRunning {
				m.armIdleTimerLocked()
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
				m.resetResourceLocked(leaseResource)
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
	if err := ctx.Err(); err != nil {
		m.mu.Unlock()
		return nil, err
	}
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
	watch := m.watchEpoch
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
		if !m.enabled || !m.watchRunning || m.watchEpoch != watch {
			return nil, ErrUnavailable
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if m.connected && m.status != nil {
			return cloneStatusPtr(m.status), nil
		}
		if m.attemptSeq > startSeq && m.lastErr != nil {
			return nil, m.lastErr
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
	return m.suspended || m.starting || !m.enabled || m.closed
}

// Status returns a defensive copy of the latest cached hub Status, or nil if unavailable.
func (m *Manager) Status() *Status {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.liveStatusLocked()
}

// liveStatusLocked hides the passive comparison baseline until Watch confirms it.
func (m *Manager) liveStatusLocked() *Status {
	if !m.connected {
		return nil
	}
	return cloneStatusPtr(m.status)
}

// Peers returns a defensive copy of the latest cached hub Peers slice.
func (m *Manager) Peers() []PeerRecord {
	m.mu.Lock()
	defer m.mu.Unlock()
	return clonePeerRecords(m.peers)
}

// normalizedService canonicalizes valid registrations without mutating caller storage.
func normalizedService(reg ServiceRegistration) ServiceRegistration {
	cp := cloneServiceRegistration(reg)
	if ValidateServiceRegistration(&cp) == nil {
		slices.Sort(cp.Protos)
		if len(cp.Meta) == 0 {
			cp.Meta = nil
		}
	}
	return cp
}
