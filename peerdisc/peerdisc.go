package peerdisc

import (
	"context"
	"errors"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/landisc"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

const (
	// DefaultPositiveCacheTTL is the default cache lifetime for successful ProbeEndpoint hits.
	DefaultPositiveCacheTTL = 60 * time.Second
	// DefaultNegativeCacheTTL is the default suppression window for failed ProbeEndpoint attempts.
	DefaultNegativeCacheTTL = 45 * time.Second
	// DefaultMaxConcurrency caps concurrent on-demand ProbeEndpoint dials.
	DefaultMaxConcurrency = 3
	// DefaultProbeTimeout bounds each individual ProbeEndpoint dial/exchange.
	DefaultProbeTimeout = 1200 * time.Millisecond
)

// ErrPeerNotFound reports that no reachable endpoint could be resolved for a target NodeID.
var ErrPeerNotFound = errors.New("peerdisc: peer not found")

// Channel identifies which overlay transport channel discovered a peer endpoint.
type Channel string

const (
	// ChannelBridge denotes Channel 1: EasyTier MyGo App Network Assistant (EasyTier + Tailscale).
	ChannelBridge Channel = "bridge"
	// ChannelStandalone denotes Channel 2: the app's built-in no_tun EasyTier network.
	ChannelStandalone Channel = "standalone"
	// ChannelLAN denotes Channel 3: zero-custom-port local LAN mDNS/DNS-SD discovery (_mygo._tcp.local.).
	ChannelLAN Channel = "lan"

	// LANNetworkID is the synthetic network ID used for Channel 3 LAN peers in Snapshot.ByNetwork.
	LANNetworkID = "lan"
	// LANNetworkName is the human-readable network label used for Channel 3 LAN peers.
	LANNetworkName = "LAN"
)

// StandalonePeer describes one online peer reported by an app's built-in Channel 2
// standalone no_tun EasyTier network.
type StandalonePeer struct {
	NetworkID   string   `json:"network_id"`
	NetworkName string   `json:"network_name,omitempty"`
	PublicNetID string   `json:"public_net_id,omitempty"`
	Hostname    string   `json:"hostname,omitempty"`
	DisplayName string   `json:"display_name,omitempty"`
	Platform    string   `json:"platform,omitempty"`
	IPv4        string   `json:"ipv4,omitempty"`
	IPv6        string   `json:"ipv6,omitempty"`
	Direct      bool     `json:"direct,omitempty"`
	RTTMs       int      `json:"rtt_ms,omitempty"`
	Ports       []uint16 `json:"ports,omitempty"`
}

// Input supplies the latest Channel 1 (bridge), Channel 2 (standalone), and
// optional explicit Channel 3 (LAN) peer inputs for pure in-memory Snapshot
// construction, on-demand Refresh, or ResolveNodeID.
type Input struct {
	// DisableBridge excludes bridge candidates, IPC and proxy probes, including defaults.
	DisableBridge bool
	// PassiveOnly forbids all active discovery for this call.
	PassiveOnly bool
	// AllowProbeSweep permits ResolveNodeID to probe peers with no known NodeID.
	// Refresh already explicitly requests a sweep. Recovery never sweeps.
	AllowProbeSweep bool
	HubStatus       *bridge.Status
	BridgePeers     []bridge.PeerRecord
	StandalonePeers []StandalonePeer
	// LANPeers replaces the LAN cache when non-nil. An empty slice withdraws all LAN hints.
	LANPeers []landisc.Peer
}

// ProbedIdentity carries peer identity and service metadata returned by an app's
// optional lightweight on-demand ProbeEndpoint callback.
type ProbedIdentity struct {
	// AppAuthenticated may only be set by the application after authenticating
	// this identity on the probed endpoint. It does not authenticate future connections.
	AppAuthenticated bool              `json:"app_authenticated,omitempty"`
	NodeID           nodeid.NodeID     `json:"node_id,omitempty"`
	LegacyID         string            `json:"legacy_id,omitempty"`
	DisplayName      string            `json:"display_name,omitempty"`
	Platform         string            `json:"platform,omitempty"`
	Service          string            `json:"service,omitempty"`
	Port             uint16            `json:"port,omitempty"`
	Meta             map[string]string `json:"meta,omitempty"`
	RTTMs            int               `json:"rtt_ms,omitempty"`
}

// Config configures a domain-neutral peerdisc.Engine.
type Config struct {
	// AllowActive optionally checks the caller's activity permit before network work.
	// It must be concurrency safe. Use SetSuspended to cancel work on revocation.
	AllowActive func() bool
	// Service is the logical bridge/LAN service name this app discovers (e.g. "media-peer",
	// "remote-desktop", "phone-companion").
	Service string
	// AppID is the optional application identifier advertised in Channel 3 LAN mDNS TXT records.
	AppID string
	// ServiceAliases lists optional short mesh hostname service prefixes associated with
	// Service (for example []string{"af"} alongside Service "phone-companion").
	// FormatMeshHostname's sanitized <=8-char prefix of Service is matched automatically.
	ServiceAliases []string
	// SelfNodeID returns this device's own NodeID so self-entries are excluded from discovery.
	SelfNodeID func() nodeid.NodeID
	// BridgeClient is the default App Network Assistant client used for SOCKS5 proxy
	// probing and ResolveNodeID fallback when no explicit client argument is passed.
	BridgeClient *bridge.Client
	// EnableLAN enables Channel 3 LAN mDNS/DNS-SD discovery (_mygo._tcp.local.) using a
	// managed landisc.Service configured from LANConfig (when LANService is nil).
	EnableLAN bool
	// LANService optionally injects an externally managed *landisc.Service (automatically
	// enabling Channel 3 LAN discovery even when EnableLAN is false).
	LANService *landisc.Service
	// LANConfig optionally customizes the managed *landisc.Service constructed when
	// EnableLAN is true and LANService is nil.
	LANConfig *landisc.Config
	// FilterLANPeer optionally filters Channel 3 landisc.Peer entries during passive
	// discovery Snapshot and Refresh (e.g. checking peer.Meta["kind"]). Just like
	// FilterService, it NEVER discards an explicitly targeted NodeID in ResolveNodeID.
	FilterLANPeer func(landisc.Peer) bool
	// DefaultPorts lists optional fallback/legacy ports for peers that do not advertise a
	// dynamic port via bridge.ServiceRegistration or FormatMeshHostname.
	DefaultPorts []uint16
	// PortsForNodeID optionally computes candidate fallback ports for a target NodeID.
	PortsForNodeID func(nodeid.NodeID) []uint16
	// ParseCustomHostname optionally extracts app-specific legacy hostname identities
	// when ParseMeshHostname does not match or lacks a LegacyID.
	ParseCustomHostname func(raw string) (HostIdentity, bool)
	// FilterService optionally filters bridge.ServiceRegistration entries during passive
	// discovery and Refresh (e.g. checking meta["kind"]). It NEVER discards an explicitly
	// targeted NodeID in ResolveNodeID.
	FilterService func(bridge.ServiceRegistration) bool
	// ProbeEndpoint optionally performs a lightweight app-level identify/discover probe
	// over dial against addr ("ip:port"). It runs strictly on-demand inside Refresh or
	// ResolveNodeID and is skipped completely when Engine is Suspended.
	ProbeEndpoint func(ctx context.Context, dial func(context.Context, string, string) (net.Conn, error), addr string) (ProbedIdentity, error)
	// StandaloneDial optionally supplies a custom dialer for a Channel 2 standalone network
	// (such as a local no_tun EasyTier SOCKS5 proxy); defaults to direct dialer.Dialer.
	StandaloneDial func(networkID string) func(ctx context.Context, network, addr string) (net.Conn, error)
	// DialOverride optionally overrides all probe dials (useful in tests or custom routers).
	DialOverride func(ctx context.Context, network, addr string) (net.Conn, error)

	// PositiveCacheTTL overrides DefaultPositiveCacheTTL (60s).
	PositiveCacheTTL time.Duration
	// NegativeCacheTTL overrides DefaultNegativeCacheTTL (45s).
	NegativeCacheTTL time.Duration
	// MaxConcurrency can lower the process-wide limit (3) for this engine.
	MaxConcurrency int
	// ProbeTimeout overrides DefaultProbeTimeout (1.2s).
	ProbeTimeout time.Duration
	// Now overrides time.Now for deterministic cache expiration tests.
	Now func() time.Time
}

// Evidence describes the strongest observation for one endpoint in this generation.
type Evidence uint8

const (
	EvidenceHint        Evidence = iota // Advertisement or inferred port.
	EvidenceNetwork                     // Network-level same-host evidence only.
	EvidenceService                     // The configured service probe succeeded.
	EvidenceApplication                 // The application explicitly authenticated the probe.
)

// DiscoveredEndpoint describes one overlay endpoint belonging to a DiscoveredPeer.
type DiscoveredEndpoint struct {
	Meta         map[string]string `json:"meta,omitempty"` // Metadata scoped to this endpoint's registration.
	Evidence     Evidence          `json:"evidence"`
	Addr         string            `json:"addr"`
	Host         string            `json:"host"`
	Port         uint16            `json:"port,omitempty"`
	Channel      Channel           `json:"channel"`
	NetworkID    string            `json:"network_id,omitempty"`
	NetworkName  string            `json:"network_name,omitempty"`
	NetworkKind  string            `json:"network_kind,omitempty"`
	PublicNetID  string            `json:"public_net_id,omitempty"`
	Direct       bool              `json:"direct,omitempty"`
	RTTMs        int               `json:"rtt_ms,omitempty"`
	Verified     bool              `json:"verified,omitempty"` // Service probe success, independent of application authentication.
	ScopedDomain string            `json:"scoped_domain,omitempty"`
}

// DiscoveredPeer is a deduplicated peer record ready for Network/Devices UI rendering
// across Channel 1 (EasyTier MyGo), Channel 2 (built-in EasyTier), and Channel 3 (LAN mDNS).
type DiscoveredPeer struct {
	NodeID           nodeid.NodeID                `json:"node_id,omitempty"`
	NodeIDFormatted  string                       `json:"node_id_formatted,omitempty"`
	LegacyID         string                       `json:"legacy_id,omitempty"`
	DisplayName      string                       `json:"display_name,omitempty"`
	Hostname         string                       `json:"hostname,omitempty"`
	Platform         string                       `json:"platform,omitempty"`
	SameHostVerified bool                         `json:"same_host_verified,omitempty"`
	ProbedVerified   bool                         `json:"probed_verified,omitempty"`
	ServiceMatched   bool                         `json:"service_matched,omitempty"`
	Channels         []Channel                    `json:"channels,omitempty"`
	NetworkIDs       []string                     `json:"network_ids,omitempty"`
	PublicNetIDs     []string                     `json:"public_net_ids,omitempty"`
	Endpoints        []DiscoveredEndpoint         `json:"endpoints,omitempty"`
	Services         []bridge.ServiceRegistration `json:"services,omitempty"`
	Meta             map[string]string            `json:"meta,omitempty"`
	RTTMs            int                          `json:"rtt_ms,omitempty"`
}

// Snapshot contains deduplicated peers overall and grouped per overlay network ID.
type Snapshot struct {
	ValidUntil  time.Time                   `json:"valid_until"` // Earliest evidence expiry. Rebuild passively on the next read.
	Peers       []DiscoveredPeer            `json:"peers"`
	ByNetwork   map[string][]DiscoveredPeer `json:"by_network"`
	GeneratedAt time.Time                   `json:"generated_at"`
}

// ResolvedEndpoint describes one concrete dialable endpoint resolved for a target NodeID.
type ResolvedEndpoint struct {
	Evidence    Evidence          `json:"evidence"`
	Addr        string            `json:"addr"`
	Host        string            `json:"host"`
	Port        uint16            `json:"port"`
	Channel     Channel           `json:"channel"`
	NetworkID   string            `json:"network_id,omitempty"`
	NetworkName string            `json:"network_name,omitempty"`
	PublicNetID string            `json:"public_net_id,omitempty"`
	NodeID      nodeid.NodeID     `json:"node_id,omitempty"`
	DisplayName string            `json:"display_name,omitempty"`
	Platform    string            `json:"platform,omitempty"`
	Source      string            `json:"source"`
	Verified    bool              `json:"verified"` // Service probe success. Authenticate each new connection separately.
	RTTMs       int               `json:"rtt_ms,omitempty"`
	Meta        map[string]string `json:"meta,omitempty"`
}

// probeCacheEntry stores one cached positive or negative ProbeEndpoint outcome.
type probeCacheEntry struct {
	positive  bool
	identity  ProbedIdentity
	expiresAt time.Time
}

// Engine unifies passive and strictly on-demand Channel 1 + Channel 2 + Channel 3 (LAN mDNS)
// peer discovery and NodeID resolution with zero background goroutine tickers and zero hardcoded app port tables.
type Engine struct {
	cfg            Config
	posTTL         time.Duration
	negTTL         time.Duration
	maxConcurrency int
	probeTimeout   time.Duration
	now            func() time.Time
	serviceTokens  map[string]struct{}
	lan            *landisc.Service
	ownLAN         bool

	suspended atomic.Bool

	mu               sync.RWMutex
	transition       sync.Mutex
	lanQueries       int
	lanDraining      bool
	closed           bool
	generation       context.Context
	cancelGeneration context.CancelFunc
	snapshotSeq      uint64
	probeCache       map[probeKey]probeCacheEntry
	flights          map[probeKey]*probeFlight
	slots            chan struct{}
	lastSnap         Snapshot
}

// New constructs a peerdisc Engine with battery-safe defaults and zero background goroutines.
// Inputs: cfg configuring service matching, optional Channel 3 LAN mDNS, fallback ports, hostname parsing, and probing.
// Returns: an initialized *Engine.
func New(cfg Config) *Engine {
	posTTL := cfg.PositiveCacheTTL
	if posTTL <= 0 {
		posTTL = DefaultPositiveCacheTTL
	}
	negTTL := cfg.NegativeCacheTTL
	if negTTL <= 0 {
		negTTL = DefaultNegativeCacheTTL
	}
	maxConc := cfg.MaxConcurrency
	if maxConc <= 0 || maxConc > DefaultMaxConcurrency {
		maxConc = DefaultMaxConcurrency
	}
	probeTO := cfg.ProbeTimeout
	if probeTO <= 0 {
		probeTO = DefaultProbeTimeout
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	cfg.Service = strings.TrimSpace(cfg.Service)
	cfg.ServiceAliases = append([]string(nil), cfg.ServiceAliases...)
	cfg.DefaultPorts = dedupPorts(cfg.DefaultPorts)
	cfg.AppID = strings.TrimSpace(cfg.AppID)
	serviceTokens := map[string]struct{}{}
	addToken := func(raw string) {
		if t := strings.ToLower(strings.TrimSpace(raw)); t != "" {
			serviceTokens[t] = struct{}{}
		}
		if p := sanitizeMeshServicePrefix(raw); p != "" {
			serviceTokens[p] = struct{}{}
		}
	}
	if cfg.Service != "" {
		addToken(cfg.Service)
	}
	for _, a := range cfg.ServiceAliases {
		addToken(a)
	}

	var lanSvc *landisc.Service
	ownLAN := false
	if cfg.LANService != nil {
		lanSvc = cfg.LANService
	} else if cfg.EnableLAN || cfg.LANConfig != nil {
		var lCfg landisc.Config
		if cfg.LANConfig != nil {
			lCfg = *cfg.LANConfig
		}
		if strings.TrimSpace(lCfg.Service) == "" {
			lCfg.Service = cfg.Service
		}
		if strings.TrimSpace(lCfg.AppID) == "" {
			lCfg.AppID = cfg.AppID
		}
		if lCfg.SelfNodeID == nil {
			lCfg.SelfNodeID = cfg.SelfNodeID
		}
		if lCfg.Now == nil {
			lCfg.Now = nowFn
		}
		lanSvc = landisc.New(lCfg)
		ownLAN = true
	}

	generation, cancelGeneration := context.WithCancel(context.Background())
	return &Engine{
		generation: generation, cancelGeneration: cancelGeneration,
		flights: make(map[probeKey]*probeFlight), slots: make(chan struct{}, maxConc),
		cfg:            cfg,
		posTTL:         posTTL,
		negTTL:         negTTL,
		maxConcurrency: maxConc,
		probeTimeout:   probeTO,
		now:            nowFn,
		serviceTokens:  serviceTokens,
		lan:            lanSvc,
		ownLAN:         ownLAN,
		probeCache:     map[probeKey]probeCacheEntry{},
		lastSnap:       Snapshot{ByNetwork: map[string][]DiscoveredPeer{}},
	}
}

// LANService returns the underlying Channel 3 *landisc.Service when LAN discovery is enabled, or nil.
func (e *Engine) LANService() *landisc.Service {
	return e.lan
}

// SetLocalAdvertisement configures or updates this device's Channel 3 LAN mDNS
// advertisement (_mygo._tcp.local.) with the actual dynamic TCP port. Passing port == 0
// stops advertising (emitting a TTL=0 goodbye packet and closing the UDP responder socket).
// When LAN discovery is disabled (LANService == nil), this method is a no-op returning nil.
// Notes: Advertising automatically pauses on SetSuspended(true) and resumes on SetSuspended(false).
func (e *Engine) SetLocalAdvertisement(port uint16, displayName, platform string, meta map[string]string) error {
	if e.lan == nil {
		return nil
	}
	if port == 0 {
		return e.lan.SetAdvertising(nil)
	}
	id := e.selfNodeID()
	if id.IsZero() {
		localID, err := nodeid.LocalNodeID()
		if err != nil {
			return err
		}
		id = localID
	}
	if id.IsZero() {
		return nodeid.ErrZeroNodeID
	}
	return e.lan.SetAdvertising(&landisc.Advertisement{
		NodeID:      id,
		Service:     e.cfg.Service,
		AppID:       e.cfg.AppID,
		DisplayName: displayName,
		Platform:    platform,
		Port:        port,
		Meta:        meta,
	})
}

// StopLocalAdvertisement stops Channel 3 LAN mDNS advertising immediately, sending
// a 1-shot TTL=0 goodbye packet and closing the UDP responder socket.
func (e *Engine) StopLocalAdvertisement() error {
	if e.lan == nil {
		return nil
	}
	return e.lan.StopResponder()
}

// Close releases any Engine-owned Channel 3 landisc.Service (sending a TTL=0 goodbye
// and closing its UDP socket). Externally injected LANService instances are not closed.
func (e *Engine) Close() error {
	e.transition.Lock()
	defer e.transition.Unlock()
	if e.closed {
		return nil
	}
	e.closed = true
	e.suspended.Store(true)
	e.resetGeneration(true)
	if e.lan != nil && e.ownLAN {
		return e.lan.Close()
	}
	return nil
}

// SetSuspended toggles background idle suspension (e.g. from bridge.Manager OnIdleSuspend/OnWake).
// While suspended, bridge requests, active ProbeEndpoint dials, LAN queries, and LAN
// mDNS responder sockets are paused completely (tearing down the UDP :5353 socket with a TTL=0 goodbye).
func (e *Engine) SetSuspended(suspended bool) {
	e.transition.Lock()
	defer e.transition.Unlock()
	if e.closed || e.IsSuspended() == suspended {
		return
	}
	e.suspended.Store(true)
	e.resetGeneration(true)
	if e.lan != nil {
		_ = e.lan.SetSuspended(suspended)
		e.lan.ClearCache()
	}
	e.suspended.Store(suspended)
}

// IsSuspended reports whether active on-demand probing and LAN discovery are currently suspended.
func (e *Engine) IsSuspended() bool {
	return e.suspended.Load()
}
