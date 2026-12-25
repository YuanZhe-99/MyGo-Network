package peerdisc

import (
	"context"
	"errors"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/dialer"
	"github.com/YuanZhe-99/MyGo-Network/landisc"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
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
	HubStatus       *bridge.Status
	BridgePeers     []bridge.PeerRecord
	StandalonePeers []StandalonePeer
	LANPeers        []landisc.Peer
}

// ProbedIdentity carries peer identity and service metadata returned by an app's
// optional lightweight on-demand ProbeEndpoint callback.
type ProbedIdentity struct {
	NodeID      nodeid.NodeID     `json:"node_id,omitempty"`
	LegacyID    string            `json:"legacy_id,omitempty"`
	DisplayName string            `json:"display_name,omitempty"`
	Platform    string            `json:"platform,omitempty"`
	Service     string            `json:"service,omitempty"`
	Port        uint16            `json:"port,omitempty"`
	Meta        map[string]string `json:"meta,omitempty"`
	RTTMs       int               `json:"rtt_ms,omitempty"`
}

// Config configures a domain-neutral peerdisc.Engine.
type Config struct {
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
	// MaxConcurrency overrides DefaultMaxConcurrency (3).
	MaxConcurrency int
	// ProbeTimeout overrides DefaultProbeTimeout (1.2s).
	ProbeTimeout time.Duration
	// Now overrides time.Now for deterministic cache expiration tests.
	Now func() time.Time
}

// DiscoveredEndpoint describes one overlay endpoint belonging to a DiscoveredPeer.
type DiscoveredEndpoint struct {
	Addr         string  `json:"addr"`
	Host         string  `json:"host"`
	Port         uint16  `json:"port,omitempty"`
	Channel      Channel `json:"channel"`
	NetworkID    string  `json:"network_id,omitempty"`
	NetworkName  string  `json:"network_name,omitempty"`
	NetworkKind  string  `json:"network_kind,omitempty"`
	PublicNetID  string  `json:"public_net_id,omitempty"`
	Direct       bool    `json:"direct,omitempty"`
	RTTMs        int     `json:"rtt_ms,omitempty"`
	Verified     bool    `json:"verified,omitempty"`
	ScopedDomain string  `json:"scoped_domain,omitempty"`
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
	Peers       []DiscoveredPeer            `json:"peers"`
	ByNetwork   map[string][]DiscoveredPeer `json:"by_network"`
	GeneratedAt time.Time                   `json:"generated_at"`
}

// ResolvedEndpoint describes one concrete dialable endpoint resolved for a target NodeID.
type ResolvedEndpoint struct {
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
	Verified    bool              `json:"verified"`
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

	mu         sync.RWMutex
	probeCache map[string]probeCacheEntry
	lastSnap   Snapshot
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
	if maxConc <= 0 {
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

	return &Engine{
		cfg:            cfg,
		posTTL:         posTTL,
		negTTL:         negTTL,
		maxConcurrency: maxConc,
		probeTimeout:   probeTO,
		now:            nowFn,
		serviceTokens:  serviceTokens,
		lan:            lanSvc,
		ownLAN:         ownLAN,
		probeCache:     map[string]probeCacheEntry{},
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
	if e.lan != nil && e.ownLAN {
		return e.lan.Close()
	}
	return nil
}

// SetSuspended toggles background idle suspension (e.g. from bridge.Manager OnIdleSuspend/OnWake).
// While suspended, active ProbeEndpoint dials, Channel 3 LAN queries, and Channel 3 LAN
// mDNS responder sockets are paused completely (tearing down the UDP :5353 socket with a TTL=0 goodbye).
func (e *Engine) SetSuspended(suspended bool) {
	e.suspended.Store(suspended)
	if e.lan != nil {
		_ = e.lan.SetSuspended(suspended)
	}
}

// IsSuspended reports whether active on-demand probing and LAN discovery are currently suspended.
func (e *Engine) IsSuspended() bool {
	return e.suspended.Load()
}

// InvalidateCache clears all cached positive/negative ProbeEndpoint outcomes and Channel 3 LAN peers.
func (e *Engine) InvalidateCache() {
	e.mu.Lock()
	clear(e.probeCache)
	e.mu.Unlock()
	if e.lan != nil {
		e.lan.ClearCache()
	}
}

// LastSnapshot returns a defensive copy of the most recently built Snapshot.
func (e *Engine) LastSnapshot() Snapshot {
	e.mu.RLock()
	defer e.mu.RUnlock()
	return cloneSnapshot(e.lastSnap)
}

// BuildSnapshot constructs a deduplicated Channel 1 + Channel 2 + Channel 3 (LAN mDNS)
// discovery Snapshot purely in memory in O(N) with zero network traffic, incorporating
// dynamic ports encoded via FormatMeshHostname, cached landisc peers, and any fresh
// positive probe cache entries.
// Inputs: input carrying the latest bridge status/peers, standalone EasyTier peers, and optional LAN peers.
// Returns: Snapshot with deduplicated Peers and per-network ByNetwork views (including "lan").
func (e *Engine) BuildSnapshot(input Input) Snapshot {
	snap := e.buildSnapshotInternal(input, true)
	e.mu.Lock()
	e.lastSnap = cloneSnapshot(snap)
	e.mu.Unlock()
	return snap
}

// Refresh executes strictly on-demand active Channel 3 LAN mDNS queries (when enabled)
// in parallel with ProbeEndpoint checks across unverified online Channel 1 and Channel 2
// peers (respecting positive/negative TTL caches, max concurrency 3, and per-probe 1.2s
// timeout), returning the enriched Snapshot.
// Notes: Skips all network queries and probing immediately when Suspended is true.
func (e *Engine) Refresh(ctx context.Context, input Input) Snapshot {
	if ctx == nil {
		ctx = context.Background()
	}
	if !e.IsSuspended() && ctx.Err() == nil {
		var wg sync.WaitGroup
		if e.lan != nil {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, _ = e.lan.Query(ctx, "")
			}()
		}
		if e.cfg.ProbeEndpoint != nil {
			tasks := e.collectRefreshProbeTasks(input)
			if len(tasks) > 0 {
				wg.Add(1)
				go func() {
					defer wg.Done()
					e.runProbeTasks(ctx, tasks, nodeid.NodeID{}, false)
				}()
			}
		}
		wg.Wait()
	}
	return e.BuildSnapshot(input)
}

// ResolveNodeID resolves a target 64-bit NodeID across Channel 1, Channel 2, and
// Channel 3 (LAN mDNS) using the ordered pipeline:
//  1. Cached discovered peers (input + warm LAN cache + probe cache + last snapshot; FilterService/FilterLANPeer never discard target)
//  2. In parallel: Channel 3 landisc.QueryWithOptions (early-exiting on target match within 450ms) alongside:
//     - client.Resolve(ctx, ResolveQuery{NodeID: target, Service: cfg.Service, Refresh: true})
//     - Fallback client.Resolve(ctx, ResolveQuery{NodeID: target, Refresh: true})
//     - Mesh hostname match (including dynamic port decoded by ParseMeshHostname) across Channel 1 & Channel 2 peers
//  3. Bounded on-demand ProbeEndpoint sweep across online overlay peers if still unverified
//
// Inputs: ctx, target NodeID, optional bridge.Client (falls back to Config.BridgeClient), and current Input.
// Returns: ranked, deduplicated ResolvedEndpoint slice, or ErrPeerNotFound / nodeid.ErrZeroNodeID.
func (e *Engine) ResolveNodeID(ctx context.Context, target nodeid.NodeID, client *bridge.Client, input Input) ([]ResolvedEndpoint, error) {
	if target.IsZero() {
		return nil, nodeid.ErrZeroNodeID
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if client == nil {
		client = e.cfg.BridgeClient
	}

	netMap := indexHubNetworks(input.HubStatus)
	selfIPs := collectSelfIPs(input.HubStatus)
	targetPorts := e.candidatePortsForNode(target, nil)

	var results []ResolvedEndpoint
	addResult := func(ep ResolvedEndpoint) {
		if ep.Host == "" || ep.Port == 0 {
			return
		}
		if ep.Addr == "" {
			ep.Addr = net.JoinHostPort(ep.Host, strconv.Itoa(int(ep.Port)))
		}
		ep.NodeID = target
		results = append(results, ep)
	}

	// Step 1: Check cached discovered peers (from current input + probe cache, ignoring FilterService!).
	unfilteredSnap := e.buildSnapshotInternal(input, false)
	for _, p := range unfilteredSnap.Peers {
		if p.NodeID != target {
			continue
		}
		for _, ep := range p.Endpoints {
			port := ep.Port
			if port == 0 && len(targetPorts) > 0 {
				port = targetPorts[0]
			}
			if port == 0 {
				continue
			}
			addResult(ResolvedEndpoint{
				Addr:        net.JoinHostPort(ep.Host, strconv.Itoa(int(port))),
				Host:        ep.Host,
				Port:        port,
				Channel:     ep.Channel,
				NetworkID:   ep.NetworkID,
				NetworkName: ep.NetworkName,
				PublicNetID: ep.PublicNetID,
				DisplayName: p.DisplayName,
				Platform:    p.Platform,
				Source:      "cache",
				Verified:    ep.Verified || p.SameHostVerified || p.ProbedVerified,
				RTTMs:       firstPositive(ep.RTTMs, p.RTTMs),
				Meta:        cloneStringMap(p.Meta),
			})
		}
	}
	// Also inspect last snapshot if input had no match.
	if len(results) == 0 {
		prev := e.LastSnapshot()
		for _, p := range prev.Peers {
			if p.NodeID != target {
				continue
			}
			for _, ep := range p.Endpoints {
				port := ep.Port
				if port == 0 && len(targetPorts) > 0 {
					port = targetPorts[0]
				}
				if port == 0 {
					continue
				}
				addResult(ResolvedEndpoint{
					Addr:        net.JoinHostPort(ep.Host, strconv.Itoa(int(port))),
					Host:        ep.Host,
					Port:        port,
					Channel:     ep.Channel,
					NetworkID:   ep.NetworkID,
					NetworkName: ep.NetworkName,
					PublicNetID: ep.PublicNetID,
					DisplayName: p.DisplayName,
					Platform:    p.Platform,
					Source:      "cache",
					Verified:    ep.Verified || p.SameHostVerified || p.ProbedVerified,
					RTTMs:       firstPositive(ep.RTTMs, p.RTTMs),
					Meta:        cloneStringMap(p.Meta),
				})
			}
		}
	}
	if hasVerifiedResolved(results) {
		return finalizeResolved(results), nil
	}

	// Launch Channel 3 LAN mDNS query in parallel with Channel 1/2 resolution so a
	// same-LAN NodeID resolves to <lan_ip>:<dynamic_port> in <450ms even without a hub.
	var (
		lanDoneCh chan []landisc.Peer
		cancelLAN context.CancelFunc
	)
	if e.lan != nil && !e.IsSuspended() && ctx.Err() == nil {
		var lanCtx context.Context
		lanCtx, cancelLAN = context.WithCancel(ctx)
		defer cancelLAN()
		lanDoneCh = make(chan []landisc.Peer, 1)
		go func() {
			peers, _ := e.lan.QueryWithOptions(lanCtx, landisc.QueryOptions{
				TargetNodeID: target,
				ServiceMatcher: func(svc string) bool {
					return e.lanServiceMatches(svc)
				},
			})
			lanDoneCh <- peers
		}()
	}

	// Step 2: client.Resolve(ctx, ResolveQuery{NodeID: target, Service: cfg.Service, Refresh: true})
	bridgeReachable := false
	if client != nil && ctx.Err() == nil {
		if e.cfg.Service != "" {
			peers, err := client.Resolve(ctx, bridge.ResolveQuery{
				NodeID:  target,
				Service: e.cfg.Service,
				Refresh: true,
			})
			if err == nil {
				bridgeReachable = true
				for _, p := range peers {
					if !p.NodeID.IsZero() && p.NodeID != target {
						continue
					}
					for _, ep := range e.resolvedFromBridgePeer(p, target, targetPorts, netMap, selfIPs, "bridge_resolve") {
						addResult(ep)
					}
				}
			}
		}

		// Step 3: Fallback client.Resolve(ctx, ResolveQuery{NodeID: target, Refresh: true})
		if len(results) == 0 && ctx.Err() == nil {
			peers, err := client.Resolve(ctx, bridge.ResolveQuery{
				NodeID:  target,
				Refresh: true,
			})
			if err == nil {
				bridgeReachable = true
				for _, p := range peers {
					if !p.NodeID.IsZero() && p.NodeID != target {
						continue
					}
					for _, ep := range e.resolvedFromBridgePeer(p, target, targetPorts, netMap, selfIPs, "bridge_resolve_any_service") {
						addResult(ep)
					}
				}
			}
		}
	}

	// Step 4: Hostname match across online Channel 1 and Channel 2 peers (extracts dynamic port too!).
	bridgePeers := input.BridgePeers
	if len(bridgePeers) == 0 && client != nil && bridgeReachable && ctx.Err() == nil {
		if fetched, err := client.Peers(ctx); err == nil {
			bridgePeers = fetched
		}
	}
	if len(results) == 0 {
		for _, p := range bridgePeers {
			if hi, ok := e.parsePeerHostname(p.Hostname, p.DisplayName); ok && hi.NodeID == target {
				ports := e.portsWithMeshHost(hi, targetPorts)
				for _, ep := range e.resolvedFromBridgePeer(p, target, ports, netMap, selfIPs, "hostname") {
					addResult(ep)
				}
			}
		}
		for _, sp := range input.StandalonePeers {
			if hi, ok := e.parsePeerHostname(sp.Hostname, sp.DisplayName); ok && hi.NodeID == target {
				ports := e.portsWithMeshHost(hi, targetPorts)
				for _, ep := range e.resolvedFromStandalonePeer(sp, target, ports, "hostname") {
					addResult(ep)
				}
			}
		}
	}

	// Collect parallel Channel 3 LAN mDNS query results (waiting full window when
	// Channel 1/2 had no verified hit, or a short 80ms grace when already verified).
	if lanDoneCh != nil {
		var lanPeers []landisc.Peer
		if hasVerifiedResolved(results) {
			grace := time.NewTimer(80 * time.Millisecond)
			select {
			case lanPeers = <-lanDoneCh:
				grace.Stop()
			case <-grace.C:
				cancelLAN()
				lanPeers = <-lanDoneCh
			}
		} else {
			lanPeers = <-lanDoneCh
		}
		for _, ep := range e.resolvedFromLANPeers(lanPeers, target, selfIPs) {
			addResult(ep)
		}
	}

	// Step 5: Bounded on-demand ProbeEndpoint sweep across online overlay peers.
	if !hasVerifiedResolved(results) && e.cfg.ProbeEndpoint != nil && !e.IsSuspended() && ctx.Err() == nil {
		sweepInput := Input{
			HubStatus:       input.HubStatus,
			BridgePeers:     bridgePeers,
			StandalonePeers: input.StandalonePeers,
		}
		tasks := e.collectResolveProbeTasks(sweepInput, target, targetPorts, client)
		if len(tasks) > 0 {
			hits := e.runProbeTasks(ctx, tasks, target, true)
			for _, h := range hits {
				port := h.identity.Port
				if port == 0 {
					port = h.task.port
				}
				addResult(ResolvedEndpoint{
					Addr:        net.JoinHostPort(h.task.host, strconv.Itoa(int(port))),
					Host:        h.task.host,
					Port:        port,
					Channel:     h.task.channel,
					NetworkID:   h.task.networkID,
					NetworkName: h.task.networkName,
					PublicNetID: h.task.publicNetID,
					DisplayName: firstNonEmpty(h.identity.DisplayName, h.task.displayName),
					Platform:    firstNonEmpty(h.identity.Platform, h.task.platform),
					Source:      "probe",
					Verified:    true,
					RTTMs:       firstPositive(h.identity.RTTMs, h.task.rttMs),
					Meta:        cloneStringMap(h.identity.Meta),
				})
			}
		}
	}

	finalized := finalizeResolved(results)
	if len(finalized) == 0 {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrPeerNotFound
	}
	return finalized, nil
}

// hubNetInfo holds quick lookup metadata for one Channel 1 bridge network.
type hubNetInfo struct {
	id          string
	name        string
	kind        string
	publicNetID string
}

// buildSnapshotInternal aggregates Channel 1 + Channel 2 peers purely in memory.
func (e *Engine) buildSnapshotInternal(input Input, applyFilter bool) Snapshot {
	now := e.now()
	selfID := e.selfNodeID()
	netMap := indexHubNetworks(input.HubStatus)
	selfIPs := collectSelfIPs(input.HubStatus)

	byKey := map[string]*DiscoveredPeer{}
	var order []string

	mergePeer := func(cand DiscoveredPeer) {
		if !selfID.IsZero() && cand.NodeID == selfID {
			return
		}
		key := peerDedupKey(cand)
		if key == "" {
			return
		}
		existing, ok := byKey[key]
		if !ok {
			cp := cloneDiscoveredPeer(cand)
			if cp.NodeIDFormatted == "" && !cp.NodeID.IsZero() {
				cp.NodeIDFormatted = cp.NodeID.Format()
			}
			byKey[key] = &cp
			order = append(order, key)
			return
		}
		mergeDiscoveredPeer(existing, cand)
	}

	// Channel 1: bridge.PeerRecord entries.
	for _, p := range input.BridgePeers {
		if !selfID.IsZero() && p.NodeID == selfID {
			continue
		}
		ips := cleanPeerIPs(p.IPv4s, p.IPv6s, selfIPs)
		scopedDomain := cleanScopedDomain(p.ScopedDomain)
		if len(ips) == 0 && scopedDomain == "" {
			continue
		}

		matchedSvcs, hasAnyNamedSvc := e.matchBridgeServices(p.Services, applyFilter)
		hi, hasHostID := e.parsePeerHostname(p.Hostname, p.DisplayName)
		hostServiceMatches := hasHostID && e.hostnameServiceMatches(hi.Service)
		var hostPort []uint16
		if hostServiceMatches && hi.Port > 0 {
			hostPort = []uint16{hi.Port}
		}

		nodeID := p.NodeID
		if nodeID.IsZero() && hasHostID {
			nodeID = hi.NodeID
		}
		if !selfID.IsZero() && nodeID == selfID {
			continue
		}

		legacyID := hi.LegacyID
		meta := map[string]string{}
		for _, s := range matchedSvcs {
			for k, v := range s.Meta {
				meta[k] = v
			}
			if legacyID == "" {
				legacyID = firstNonEmpty(s.Meta["kyokai_legacy_id"], s.Meta["legacy_id"])
			}
		}

		// Inspect positive probe cache for any candidate ip:port of this peer.
		var probed *ProbedIdentity
		var probedHost string
		var probedPort uint16
		probePorts := e.candidatePortsForNode(nodeID, dedupPorts(servicePorts(matchedSvcs), hostPort))
		for _, ip := range ips {
			for _, port := range probePorts {
				if id, ok := e.lookupPositiveProbe(ChannelBridge, "", net.JoinHostPort(ip, strconv.Itoa(int(port))), now); ok {
					if !selfID.IsZero() && id.NodeID == selfID {
						continue
					}
					if e.cfg.Service != "" && id.Service != "" && !e.hostnameServiceMatches(id.Service) {
						continue
					}
					cp := id
					probed = &cp
					probedHost = ip
					probedPort = firstNonZeroPort(id.Port, port)
					break
				}
			}
			if probed != nil {
				break
			}
		}

		probedVerified := probed != nil
		if probed != nil {
			if nodeID.IsZero() && !probed.NodeID.IsZero() {
				nodeID = probed.NodeID
			}
			if legacyID == "" {
				legacyID = probed.LegacyID
			}
			for k, v := range probed.Meta {
				meta[k] = v
			}
		}
		if !selfID.IsZero() && nodeID == selfID {
			continue
		}

		serviceMatched := len(matchedSvcs) > 0 || probedVerified || (hostServiceMatches && hi.Port > 0)
		// Decide whether this Channel 1 peer belongs in the discovery snapshot.
		include := serviceMatched
		if !include && e.cfg.Service == "" && (!nodeID.IsZero() || legacyID != "") {
			include = true
		}
		if !include && !applyFilter && !nodeID.IsZero() {
			include = true
		}
		if !include && !hasAnyNamedSvc && hasHostID {
			// Canonical or legacy hostname match on an unverified official Tailscale/EasyTier peer.
			if hostServiceMatches || hi.Service == "" || (hi.Port == 0 && e.cfg.ProbeEndpoint == nil) {
				include = true
			}
		}
		if !include {
			continue
		}

		displayName := firstNonEmpty(
			func() string {
				if probed != nil {
					return probed.DisplayName
				}
				return ""
			}(),
			p.DisplayName,
			hi.DisplayName,
			p.Hostname,
		)
		platform := firstNonEmpty(
			func() string {
				if probed != nil {
					return probed.Platform
				}
				return ""
			}(),
			p.Platform,
		)

		epPorts := servicePorts(matchedSvcs)
		if len(epPorts) == 0 && probedPort > 0 {
			epPorts = []uint16{probedPort}
		}
		if len(epPorts) == 0 && len(hostPort) > 0 {
			epPorts = hostPort
		}
		if len(epPorts) == 0 {
			epPorts = e.candidatePortsForNode(nodeID, nil)
		}
		primaryPort := uint16(0)
		if len(epPorts) > 0 {
			primaryPort = epPorts[0]
		}

		netIDs := dedupStrings(p.NetworkIDs)
		pubIDs := dedupStrings(p.PublicNetIDs)
		if len(netIDs) == 0 {
			netIDs = []string{""}
		}
		var eps []DiscoveredEndpoint
		for _, netID := range netIDs {
			info := netMap[netID]
			pubID := info.publicNetID
			if pubID == "" && len(pubIDs) == 1 {
				pubID = pubIDs[0]
			}
			for _, ip := range ips {
				port := primaryPort
				if ip == probedHost && probedPort > 0 {
					port = probedPort
				}
				addr := ip
				if port > 0 {
					addr = net.JoinHostPort(ip, strconv.Itoa(int(port)))
				}
				eps = append(eps, DiscoveredEndpoint{
					Addr:         addr,
					Host:         ip,
					Port:         port,
					Channel:      ChannelBridge,
					NetworkID:    netID,
					NetworkName:  info.name,
					NetworkKind:  info.kind,
					PublicNetID:  pubID,
					RTTMs:        p.RTTMs,
					Verified:     (p.SameHostVerified && len(matchedSvcs) > 0) || (probedVerified && ip == probedHost),
					ScopedDomain: scopedDomain,
				})
			}
			if len(ips) == 0 && scopedDomain != "" {
				addr := scopedDomain
				if primaryPort > 0 {
					addr = net.JoinHostPort(scopedDomain, strconv.Itoa(int(primaryPort)))
				}
				eps = append(eps, DiscoveredEndpoint{
					Addr:         addr,
					Host:         scopedDomain,
					Port:         primaryPort,
					Channel:      ChannelBridge,
					NetworkID:    netID,
					NetworkName:  info.name,
					NetworkKind:  info.kind,
					PublicNetID:  pubID,
					RTTMs:        p.RTTMs,
					Verified:     p.SameHostVerified && len(matchedSvcs) > 0,
					ScopedDomain: scopedDomain,
				})
			}
		}

		rtt := p.RTTMs
		if probed != nil && probed.RTTMs > 0 && (rtt <= 0 || probed.RTTMs < rtt) {
			rtt = probed.RTTMs
		}

		mergePeer(DiscoveredPeer{
			NodeID:           nodeID,
			LegacyID:         legacyID,
			DisplayName:      displayName,
			Hostname:         strings.TrimSpace(p.Hostname),
			Platform:         strings.TrimSpace(platform),
			SameHostVerified: p.SameHostVerified,
			ProbedVerified:   probedVerified,
			ServiceMatched:   serviceMatched,
			Channels:         []Channel{ChannelBridge},
			NetworkIDs:       nonEmptyStrings(p.NetworkIDs),
			PublicNetIDs:     pubIDs,
			Endpoints:        eps,
			Services:         cloneServices(matchedSvcs),
			Meta:             meta,
			RTTMs:            rtt,
		})
	}

	// Channel 2: StandalonePeer entries from app's built-in no_tun EasyTier networks.
	for _, sp := range input.StandalonePeers {
		ips := cleanPeerIPs(nonEmptySlice(sp.IPv4), nonEmptySlice(sp.IPv6), selfIPs)
		if len(ips) == 0 {
			continue
		}
		hi, hasHostID := e.parsePeerHostname(sp.Hostname, sp.DisplayName)
		nodeID := hi.NodeID
		if !selfID.IsZero() && nodeID == selfID {
			continue
		}
		hostServiceMatches := hasHostID && e.hostnameServiceMatches(hi.Service)
		// If a peer on a shared standalone network explicitly advertises a DIFFERENT
		// service + port via FormatMeshHostname, skip it when filtering for our service.
		if applyFilter && hasHostID && hi.Port > 0 && hi.Service != "" && !hostServiceMatches {
			continue
		}

		legacyID := hi.LegacyID
		meta := map[string]string{}

		var hostPort []uint16
		if hostServiceMatches && hi.Port > 0 {
			hostPort = []uint16{hi.Port}
		}
		candPorts := e.candidatePortsForNode(nodeID, dedupPorts(sp.Ports, hostPort))
		var probed *ProbedIdentity
		var probedHost string
		var probedPort uint16
		for _, ip := range ips {
			for _, port := range candPorts {
				if id, ok := e.lookupPositiveProbe(ChannelStandalone, sp.NetworkID, net.JoinHostPort(ip, strconv.Itoa(int(port))), now); ok {
					if !selfID.IsZero() && id.NodeID == selfID {
						continue
					}
					if e.cfg.Service != "" && id.Service != "" && !e.hostnameServiceMatches(id.Service) {
						continue
					}
					cp := id
					probed = &cp
					probedHost = ip
					probedPort = firstNonZeroPort(id.Port, port)
					break
				}
			}
			if probed != nil {
				break
			}
		}

		probedVerified := probed != nil
		if probed != nil {
			if nodeID.IsZero() && !probed.NodeID.IsZero() {
				nodeID = probed.NodeID
			}
			if legacyID == "" {
				legacyID = probed.LegacyID
			}
			for k, v := range probed.Meta {
				meta[k] = v
			}
		}
		if !selfID.IsZero() && nodeID == selfID {
			continue
		}

		// Channel 2 networks belong to this app, so peers with parsed hostname identity,
		// positive probe, or any peer when no ProbeEndpoint is configured are included.
		if !hasHostID && !probedVerified && e.cfg.ProbeEndpoint != nil && applyFilter {
			continue
		}

		primaryPort := uint16(0)
		if probedPort > 0 {
			primaryPort = probedPort
		} else if len(candPorts) > 0 {
			primaryPort = candPorts[0]
		}

		var eps []DiscoveredEndpoint
		for _, ip := range ips {
			port := primaryPort
			if ip == probedHost && probedPort > 0 {
				port = probedPort
			}
			addr := ip
			if port > 0 {
				addr = net.JoinHostPort(ip, strconv.Itoa(int(port)))
			}
			eps = append(eps, DiscoveredEndpoint{
				Addr:        addr,
				Host:        ip,
				Port:        port,
				Channel:     ChannelStandalone,
				NetworkID:   strings.TrimSpace(sp.NetworkID),
				NetworkName: strings.TrimSpace(sp.NetworkName),
				NetworkKind: "easytier",
				PublicNetID: strings.TrimSpace(sp.PublicNetID),
				Direct:      sp.Direct,
				RTTMs:       sp.RTTMs,
				Verified:    probedVerified && ip == probedHost,
			})
		}

		displayName := firstNonEmpty(
			func() string {
				if probed != nil {
					return probed.DisplayName
				}
				return ""
			}(),
			sp.DisplayName,
			hi.DisplayName,
			sp.Hostname,
		)
		platform := firstNonEmpty(
			func() string {
				if probed != nil {
					return probed.Platform
				}
				return ""
			}(),
			sp.Platform,
		)
		rtt := sp.RTTMs
		if probed != nil && probed.RTTMs > 0 && (rtt <= 0 || probed.RTTMs < rtt) {
			rtt = probed.RTTMs
		}

		mergePeer(DiscoveredPeer{
			NodeID:         nodeID,
			LegacyID:       legacyID,
			DisplayName:    displayName,
			Hostname:       strings.TrimSpace(sp.Hostname),
			Platform:       strings.TrimSpace(platform),
			ProbedVerified: probedVerified,
			ServiceMatched: probedVerified || hostServiceMatches || (hasHostID && hi.Service == ""),
			Channels:       []Channel{ChannelStandalone},
			NetworkIDs:     nonEmptySlice(sp.NetworkID),
			PublicNetIDs:   nonEmptySlice(sp.PublicNetID),
			Endpoints:      eps,
			Meta:           meta,
			RTTMs:          rtt,
		})
	}

	// Channel 3: LAN mDNS / DNS-SD peers from managed landisc.Service cache and Input.LANPeers.
	var lanPeers []landisc.Peer
	if e.lan != nil {
		lanPeers = append(lanPeers, e.lan.Peers("")...)
	}
	if len(input.LANPeers) > 0 {
		lanPeers = append(lanPeers, input.LANPeers...)
	}
	allowLoopback := e.lan != nil && e.lan.AllowLoopback()
	for _, lp := range lanPeers {
		if lp.NodeID.IsZero() || lp.Port == 0 {
			continue
		}
		if !selfID.IsZero() && lp.NodeID == selfID {
			continue
		}
		svcMatch := e.lanServiceMatches(lp.Service)
		if applyFilter {
			if e.cfg.Service != "" && !svcMatch {
				continue
			}
			if e.cfg.FilterLANPeer != nil && !e.cfg.FilterLANPeer(lp) {
				continue
			}
		}
		ips := cleanLANPeerIPs(lp, selfIPs, allowLoopback)
		if len(ips) == 0 {
			continue
		}
		eps := make([]DiscoveredEndpoint, 0, len(ips))
		for _, ip := range ips {
			eps = append(eps, DiscoveredEndpoint{
				Addr:        net.JoinHostPort(ip, strconv.Itoa(int(lp.Port))),
				Host:        ip,
				Port:        lp.Port,
				Channel:     ChannelLAN,
				NetworkID:   LANNetworkID,
				NetworkName: LANNetworkName,
				NetworkKind: "lan",
				Direct:      true,
				Verified:    svcMatch && lp.Port > 0,
			})
		}
		mergePeer(DiscoveredPeer{
			NodeID:         lp.NodeID,
			DisplayName:    firstNonEmpty(lp.DisplayName, lp.Service),
			Hostname:       strings.TrimSpace(lp.TargetHost),
			Platform:       strings.TrimSpace(lp.Platform),
			ServiceMatched: svcMatch,
			Channels:       []Channel{ChannelLAN},
			NetworkIDs:     []string{LANNetworkID},
			Endpoints:      eps,
			Meta:           cloneStringMap(lp.Meta),
		})
	}

	peers := make([]DiscoveredPeer, 0, len(order))
	for _, k := range order {
		p := byKey[k]
		sortDiscoveredEndpoints(p.Endpoints)
		peers = append(peers, *p)
	}
	sortDiscoveredPeers(peers)

	byNetwork := map[string][]DiscoveredPeer{}
	for _, p := range peers {
		seenNets := map[string]bool{}
		for _, ep := range p.Endpoints {
			if ep.NetworkID == "" {
				continue
			}
			seenNets[ep.NetworkID] = true
		}
		for _, netID := range p.NetworkIDs {
			if netID != "" {
				seenNets[netID] = true
			}
		}
		for netID := range seenNets {
			scoped := cloneDiscoveredPeer(p)
			var netEps []DiscoveredEndpoint
			bestRTT := 0
			for _, ep := range p.Endpoints {
				if ep.NetworkID == netID {
					netEps = append(netEps, ep)
					if ep.RTTMs > 0 && (bestRTT == 0 || ep.RTTMs < bestRTT) {
						bestRTT = ep.RTTMs
					}
				}
			}
			if len(netEps) > 0 {
				sortDiscoveredEndpoints(netEps)
				scoped.Endpoints = netEps
			}
			if bestRTT > 0 {
				scoped.RTTMs = bestRTT
			}
			byNetwork[netID] = append(byNetwork[netID], scoped)
		}
	}
	for netID := range byNetwork {
		sortDiscoveredPeers(byNetwork[netID])
	}

	return Snapshot{
		Peers:       peers,
		ByNetwork:   byNetwork,
		GeneratedAt: now,
	}
}

// probeTask describes one concrete bounded on-demand ProbeEndpoint target.
type probeTask struct {
	peerKey     string
	channel     Channel
	networkID   string
	networkName string
	publicNetID string
	host        string
	port        uint16
	addr        string
	cacheKey    string
	displayName string
	platform    string
	rttMs       int
	dial        func(context.Context, string, string) (net.Conn, error)
}

// probeHit records a positive ProbeEndpoint outcome alongside its originating task.
type probeHit struct {
	task     probeTask
	identity ProbedIdentity
}

// collectRefreshProbeTasks gathers unverified Channel 1 and Channel 2 endpoints needing probing.
func (e *Engine) collectRefreshProbeTasks(input Input) []probeTask {
	now := e.now()
	selfID := e.selfNodeID()
	netMap := indexHubNetworks(input.HubStatus)
	selfIPs := collectSelfIPs(input.HubStatus)
	bridgeDial := e.dialerForBridge(input.HubStatus, e.cfg.BridgeClient)

	seenKeys := map[string]bool{}
	var tasks []probeTask

	for idx, p := range input.BridgePeers {
		if !selfID.IsZero() && p.NodeID == selfID {
			continue
		}
		matchedSvcs, hasAnyNamedSvc := e.matchBridgeServices(p.Services, true)
		// Already samehost-verified with matching service -> zero probing needed.
		if p.SameHostVerified && len(matchedSvcs) > 0 {
			continue
		}
		// Explicitly excluded by FilterService -> do not probe rejected service.
		if hasAnyNamedSvc && len(matchedSvcs) == 0 {
			continue
		}

		hi, hasHostID := e.parsePeerHostname(p.Hostname, p.DisplayName)
		nodeID := p.NodeID
		if nodeID.IsZero() {
			nodeID = hi.NodeID
		}
		if !selfID.IsZero() && nodeID == selfID {
			continue
		}
		var hostPort []uint16
		if hasHostID && hi.Port > 0 && e.hostnameServiceMatches(hi.Service) {
			hostPort = []uint16{hi.Port}
		}
		ports := e.candidatePortsForNode(nodeID, hostPort)
		if len(ports) == 0 {
			continue
		}
		ips := cleanPeerIPs(p.IPv4s, p.IPv6s, selfIPs)
		if len(ips) == 0 {
			continue
		}
		netID := ""
		if len(p.NetworkIDs) > 0 {
			netID = p.NetworkIDs[0]
		}
		info := netMap[netID]
		peerKey := "b:" + strconv.Itoa(idx)

		if e.peerHasFreshPositive(ChannelBridge, "", ips, ports, now) {
			continue
		}
		for _, ip := range ips {
			for _, port := range ports {
				addr := net.JoinHostPort(ip, strconv.Itoa(int(port)))
				ck := probeCacheKey(ChannelBridge, "", addr)
				if seenKeys[ck] || e.isCached(ck, now) {
					continue
				}
				seenKeys[ck] = true
				tasks = append(tasks, probeTask{
					peerKey:     peerKey,
					channel:     ChannelBridge,
					networkID:   netID,
					networkName: info.name,
					publicNetID: info.publicNetID,
					host:        ip,
					port:        port,
					addr:        addr,
					cacheKey:    ck,
					displayName: firstNonEmpty(p.DisplayName, hi.DisplayName, p.Hostname),
					platform:    p.Platform,
					rttMs:       p.RTTMs,
					dial:        bridgeDial,
				})
			}
		}
	}

	for idx, sp := range input.StandalonePeers {
		hi, hasHostID := e.parsePeerHostname(sp.Hostname, sp.DisplayName)
		if !selfID.IsZero() && hi.NodeID == selfID {
			continue
		}
		if hasHostID && hi.Port > 0 && hi.Service != "" && !e.hostnameServiceMatches(hi.Service) {
			continue
		}
		var hostPort []uint16
		if hasHostID && hi.Port > 0 && e.hostnameServiceMatches(hi.Service) {
			hostPort = []uint16{hi.Port}
		}
		ports := e.candidatePortsForNode(hi.NodeID, dedupPorts(sp.Ports, hostPort))
		if len(ports) == 0 {
			continue
		}
		ips := cleanPeerIPs(nonEmptySlice(sp.IPv4), nonEmptySlice(sp.IPv6), selfIPs)
		if len(ips) == 0 {
			continue
		}
		netID := strings.TrimSpace(sp.NetworkID)
		if e.peerHasFreshPositive(ChannelStandalone, netID, ips, ports, now) {
			continue
		}
		peerKey := "s:" + strconv.Itoa(idx)
		sDial := e.dialerForStandalone(netID)
		for _, ip := range ips {
			for _, port := range ports {
				addr := net.JoinHostPort(ip, strconv.Itoa(int(port)))
				ck := probeCacheKey(ChannelStandalone, netID, addr)
				if seenKeys[ck] || e.isCached(ck, now) {
					continue
				}
				seenKeys[ck] = true
				tasks = append(tasks, probeTask{
					peerKey:     peerKey,
					channel:     ChannelStandalone,
					networkID:   netID,
					networkName: strings.TrimSpace(sp.NetworkName),
					publicNetID: strings.TrimSpace(sp.PublicNetID),
					host:        ip,
					port:        port,
					addr:        addr,
					cacheKey:    ck,
					displayName: firstNonEmpty(sp.DisplayName, hi.DisplayName, sp.Hostname),
					platform:    sp.Platform,
					rttMs:       sp.RTTMs,
					dial:        sDial,
				})
			}
		}
	}
	return tasks
}

// collectResolveProbeTasks builds candidate probe tasks for an explicit ResolveNodeID sweep.
func (e *Engine) collectResolveProbeTasks(input Input, target nodeid.NodeID, targetPorts []uint16, client *bridge.Client) []probeTask {
	now := e.now()
	selfID := e.selfNodeID()
	netMap := indexHubNetworks(input.HubStatus)
	selfIPs := collectSelfIPs(input.HubStatus)
	bridgeDial := e.dialerForBridge(input.HubStatus, client)

	seenKeys := map[string]bool{}
	var tasks []probeTask

	for idx, p := range input.BridgePeers {
		if !selfID.IsZero() && p.NodeID == selfID {
			continue
		}
		if p.SameHostVerified && !p.NodeID.IsZero() && p.NodeID != target {
			continue
		}
		ips := cleanPeerIPs(p.IPv4s, p.IPv6s, selfIPs)
		if len(ips) == 0 {
			continue
		}
		hi, _ := e.parsePeerHostname(p.Hostname, p.DisplayName)
		ports := e.portsWithMeshHost(hi, targetPorts)
		if len(ports) == 0 {
			continue
		}
		netID := ""
		if len(p.NetworkIDs) > 0 {
			netID = p.NetworkIDs[0]
		}
		info := netMap[netID]
		for _, ip := range ips {
			for _, port := range ports {
				addr := net.JoinHostPort(ip, strconv.Itoa(int(port)))
				ck := probeCacheKey(ChannelBridge, "", addr)
				if seenKeys[ck] {
					continue
				}
				if entry, ok := e.getCacheEntry(ck, now); ok {
					if !entry.positive || entry.identity.NodeID != target {
						continue
					}
				}
				seenKeys[ck] = true
				tasks = append(tasks, probeTask{
					peerKey:     "rb:" + strconv.Itoa(idx),
					channel:     ChannelBridge,
					networkID:   netID,
					networkName: info.name,
					publicNetID: info.publicNetID,
					host:        ip,
					port:        port,
					addr:        addr,
					cacheKey:    ck,
					displayName: firstNonEmpty(p.DisplayName, p.Hostname),
					platform:    p.Platform,
					rttMs:       p.RTTMs,
					dial:        bridgeDial,
				})
			}
		}
	}

	for idx, sp := range input.StandalonePeers {
		ips := cleanPeerIPs(nonEmptySlice(sp.IPv4), nonEmptySlice(sp.IPv6), selfIPs)
		if len(ips) == 0 {
			continue
		}
		hi, _ := e.parsePeerHostname(sp.Hostname, sp.DisplayName)
		ports := dedupPorts(sp.Ports, e.portsWithMeshHost(hi, targetPorts))
		if len(ports) == 0 {
			continue
		}
		netID := strings.TrimSpace(sp.NetworkID)
		sDial := e.dialerForStandalone(netID)
		for _, ip := range ips {
			for _, port := range ports {
				addr := net.JoinHostPort(ip, strconv.Itoa(int(port)))
				ck := probeCacheKey(ChannelStandalone, netID, addr)
				if seenKeys[ck] {
					continue
				}
				if entry, ok := e.getCacheEntry(ck, now); ok {
					if !entry.positive || entry.identity.NodeID != target {
						continue
					}
				}
				seenKeys[ck] = true
				tasks = append(tasks, probeTask{
					peerKey:     "rs:" + strconv.Itoa(idx),
					channel:     ChannelStandalone,
					networkID:   netID,
					networkName: strings.TrimSpace(sp.NetworkName),
					publicNetID: strings.TrimSpace(sp.PublicNetID),
					host:        ip,
					port:        port,
					addr:        addr,
					cacheKey:    ck,
					displayName: firstNonEmpty(sp.DisplayName, sp.Hostname),
					platform:    sp.Platform,
					rttMs:       sp.RTTMs,
					dial:        sDial,
				})
			}
		}
	}
	return tasks
}

// runProbeTasks runs bounded concurrent on-demand probes (maxConcurrency, per-probe probeTimeout),
// updating positive/negative TTL caches and optionally cancelling early once targetID is found.
func (e *Engine) runProbeTasks(ctx context.Context, tasks []probeTask, targetID nodeid.NodeID, stopOnTarget bool) []probeHit {
	if len(tasks) == 0 || e.cfg.ProbeEndpoint == nil {
		return nil
	}
	sweepCtx, cancelSweep := context.WithCancel(ctx)
	defer cancelSweep()

	workers := e.maxConcurrency
	if workers > len(tasks) {
		workers = len(tasks)
	}
	taskCh := make(chan probeTask, len(tasks))
	for _, t := range tasks {
		taskCh <- t
	}
	close(taskCh)

	var (
		resMu        sync.Mutex
		hits         []probeHit
		resolvedPeer = map[string]bool{}
		wg           sync.WaitGroup
	)

	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range taskCh {
				if sweepCtx.Err() != nil {
					return
				}
				resMu.Lock()
				alreadyHit := resolvedPeer[task.peerKey]
				resMu.Unlock()
				if alreadyHit {
					continue
				}

				// Serve directly from fresh positive cache if available.
				now := e.now()
				if entry, ok := e.getCacheEntry(task.cacheKey, now); ok {
					if entry.positive && (targetID.IsZero() || entry.identity.NodeID == targetID) {
						resMu.Lock()
						resolvedPeer[task.peerKey] = true
						hits = append(hits, probeHit{task: task, identity: entry.identity})
						resMu.Unlock()
						if stopOnTarget && !targetID.IsZero() && entry.identity.NodeID == targetID {
							cancelSweep()
							return
						}
					}
					continue
				}

				pCtx, pCancel := context.WithTimeout(sweepCtx, e.probeTimeout)
				t0 := e.now()
				id, err := e.cfg.ProbeEndpoint(pCtx, task.dial, task.addr)
				elapsedMs := int(e.now().Sub(t0).Milliseconds())
				pCancel()

				if err != nil {
					// Never cache negative results when cancelled externally (parent ctx or early stop).
					if sweepCtx.Err() == nil && ctx.Err() == nil {
						e.storeCacheEntry(task.cacheKey, probeCacheEntry{
							positive:  false,
							expiresAt: e.now().Add(e.negTTL),
						})
					}
					continue
				}

				if id.Port == 0 {
					id.Port = task.port
				}
				if id.RTTMs <= 0 && elapsedMs > 0 {
					id.RTTMs = elapsedMs
				}
				e.storeCacheEntry(task.cacheKey, probeCacheEntry{
					positive:  true,
					identity:  cloneProbedIdentity(id),
					expiresAt: e.now().Add(e.posTTL),
				})

				if targetID.IsZero() || id.NodeID == targetID {
					resMu.Lock()
					resolvedPeer[task.peerKey] = true
					hits = append(hits, probeHit{task: task, identity: id})
					resMu.Unlock()
					if stopOnTarget && !targetID.IsZero() && id.NodeID == targetID {
						cancelSweep()
						return
					}
				}
			}
		}()
	}
	wg.Wait()
	return hits
}

// dialerForBridge constructs a dialer.Dialer automatically routing through SOCKS5
// when the hub dataplane requires userspace proxying, or directly when TUN-routed.
func (e *Engine) dialerForBridge(st *bridge.Status, cli *bridge.Client) func(context.Context, string, string) (net.Conn, error) {
	if e.cfg.DialOverride != nil {
		return e.cfg.DialOverride
	}
	if cli == nil {
		cli = e.cfg.BridgeClient
	}
	dCfg := dialer.Config{
		Base:   &net.Dialer{Timeout: e.probeTimeout},
		Bridge: cli,
	}
	if st != nil {
		dCfg.HubDNSAddr = st.DNSAddr
		needsProxy := st.Dataplane == bridge.DataplaneUserspaceSOCKS5 ||
			st.Dataplane == bridge.DataplaneAndroidUserspace ||
			(st.Dataplane == bridge.DataplaneAndroidVPN && !st.CallerRouted)
		if needsProxy {
			if cli != nil {
				dCfg.OpenProxyConn = cli.OpenSOCKS5
			} else if st.Socks5Addr != "" {
				dCfg.ProxyAddr = st.Socks5Addr
			}
			dCfg.ForceProxy = true
		}
	}
	return dialer.New(dCfg).DialContext
}

// dialerForStandalone returns the per-network standalone dialer or a direct dialer.Dialer.
func (e *Engine) dialerForStandalone(networkID string) func(context.Context, string, string) (net.Conn, error) {
	if e.cfg.StandaloneDial != nil {
		if fn := e.cfg.StandaloneDial(networkID); fn != nil {
			return fn
		}
	}
	if e.cfg.DialOverride != nil {
		return e.cfg.DialOverride
	}
	return dialer.New(dialer.Config{
		Base: &net.Dialer{Timeout: e.probeTimeout},
	}).DialContext
}

// resolvedFromBridgePeer converts a bridge.PeerRecord into ResolvedEndpoint entries.
func (e *Engine) resolvedFromBridgePeer(
	p bridge.PeerRecord,
	target nodeid.NodeID,
	fallbackPorts []uint16,
	netMap map[string]hubNetInfo,
	selfIPs map[string]bool,
	source string,
) []ResolvedEndpoint {
	ips := cleanPeerIPs(p.IPv4s, p.IPv6s, selfIPs)
	scoped := cleanScopedDomain(p.ScopedDomain)

	// Explicitly targeted NodeID resolution NEVER discards a service via FilterService.
	matchedSvcs, _ := e.matchBridgeServices(p.Services, false)
	ports := servicePorts(matchedSvcs)
	if len(ports) == 0 {
		if hi, ok := e.parsePeerHostname(p.Hostname, p.DisplayName); ok {
			ports = e.portsWithMeshHost(hi, fallbackPorts)
		} else {
			ports = fallbackPorts
		}
	}
	if len(ports) == 0 {
		return nil
	}

	meta := map[string]string{}
	for _, s := range matchedSvcs {
		for k, v := range s.Meta {
			meta[k] = v
		}
	}
	netID := ""
	if len(p.NetworkIDs) > 0 {
		netID = p.NetworkIDs[0]
	}
	info := netMap[netID]
	pubID := info.publicNetID
	if pubID == "" && len(p.PublicNetIDs) > 0 {
		pubID = p.PublicNetIDs[0]
	}
	verified := p.SameHostVerified && (len(matchedSvcs) > 0 || source == "bridge_resolve" || source == "bridge_resolve_any_service")

	var out []ResolvedEndpoint
	for _, port := range ports {
		for _, ip := range ips {
			out = append(out, ResolvedEndpoint{
				Addr:        net.JoinHostPort(ip, strconv.Itoa(int(port))),
				Host:        ip,
				Port:        port,
				Channel:     ChannelBridge,
				NetworkID:   netID,
				NetworkName: info.name,
				PublicNetID: pubID,
				NodeID:      target,
				DisplayName: firstNonEmpty(p.DisplayName, p.Hostname),
				Platform:    p.Platform,
				Source:      source,
				Verified:    verified,
				RTTMs:       p.RTTMs,
				Meta:        cloneStringMap(meta),
			})
		}
		if scoped != "" {
			out = append(out, ResolvedEndpoint{
				Addr:        net.JoinHostPort(scoped, strconv.Itoa(int(port))),
				Host:        scoped,
				Port:        port,
				Channel:     ChannelBridge,
				NetworkID:   netID,
				NetworkName: info.name,
				PublicNetID: pubID,
				NodeID:      target,
				DisplayName: firstNonEmpty(p.DisplayName, p.Hostname),
				Platform:    p.Platform,
				Source:      source,
				Verified:    verified,
				RTTMs:       p.RTTMs,
				Meta:        cloneStringMap(meta),
			})
		}
	}
	return out
}

// resolvedFromStandalonePeer converts a StandalonePeer into ResolvedEndpoint entries.
func (e *Engine) resolvedFromStandalonePeer(sp StandalonePeer, target nodeid.NodeID, fallbackPorts []uint16, source string) []ResolvedEndpoint {
	ips := cleanPeerIPs(nonEmptySlice(sp.IPv4), nonEmptySlice(sp.IPv6), nil)
	ports := dedupPorts(sp.Ports, fallbackPorts)
	if len(ips) == 0 || len(ports) == 0 {
		return nil
	}
	var out []ResolvedEndpoint
	for _, port := range ports {
		for _, ip := range ips {
			out = append(out, ResolvedEndpoint{
				Addr:        net.JoinHostPort(ip, strconv.Itoa(int(port))),
				Host:        ip,
				Port:        port,
				Channel:     ChannelStandalone,
				NetworkID:   strings.TrimSpace(sp.NetworkID),
				NetworkName: strings.TrimSpace(sp.NetworkName),
				PublicNetID: strings.TrimSpace(sp.PublicNetID),
				NodeID:      target,
				DisplayName: firstNonEmpty(sp.DisplayName, sp.Hostname),
				Platform:    sp.Platform,
				Source:      source,
				Verified:    false,
				RTTMs:       sp.RTTMs,
			})
		}
	}
	return out
}

// resolvedFromLANPeers converts matching Channel 3 landisc.Peer entries into
// ResolvedEndpoints for target, preferring peers matching Config.Service (or aliases)
// and falling back to any-service entries on the same target NodeID when needed.
func (e *Engine) resolvedFromLANPeers(peers []landisc.Peer, target nodeid.NodeID, selfIPs map[string]bool) []ResolvedEndpoint {
	if len(peers) == 0 {
		return nil
	}
	allowLoopback := e.lan != nil && e.lan.AllowLoopback()
	var matched, fallback []ResolvedEndpoint
	for _, lp := range peers {
		if lp.NodeID != target || lp.Port == 0 {
			continue
		}
		ips := cleanLANPeerIPs(lp, selfIPs, allowLoopback)
		if len(ips) == 0 {
			continue
		}
		svcMatch := e.lanServiceMatches(lp.Service)
		src := "lan_mdns_any_service"
		if svcMatch {
			src = "lan_mdns"
		}
		for _, ip := range ips {
			ep := ResolvedEndpoint{
				Addr:        net.JoinHostPort(ip, strconv.Itoa(int(lp.Port))),
				Host:        ip,
				Port:        lp.Port,
				Channel:     ChannelLAN,
				NetworkID:   LANNetworkID,
				NetworkName: LANNetworkName,
				NodeID:      target,
				DisplayName: firstNonEmpty(lp.DisplayName, lp.Service),
				Platform:    lp.Platform,
				Source:      src,
				Verified:    svcMatch,
				Meta:        cloneStringMap(lp.Meta),
			}
			if svcMatch {
				matched = append(matched, ep)
			} else {
				fallback = append(fallback, ep)
			}
		}
	}
	if len(matched) > 0 {
		return matched
	}
	return fallback
}

// lanServiceMatches reports whether a landisc.Peer service name matches this Engine's Service/ServiceAliases.
func (e *Engine) lanServiceMatches(svc string) bool {
	if len(e.serviceTokens) == 0 {
		return true
	}
	clean := strings.ToLower(strings.TrimSpace(svc))
	if clean == "" {
		return false
	}
	if _, ok := e.serviceTokens[clean]; ok {
		return true
	}
	if pref := sanitizeMeshServicePrefix(clean); pref != "" {
		if _, ok := e.serviceTokens[pref]; ok {
			return true
		}
	}
	return false
}

// cleanLANPeerIPs extracts valid, deduplicated LAN IPv4 addresses from lp.
func cleanLANPeerIPs(lp landisc.Peer, selfIPs map[string]bool, allowLoopback bool) []string {
	raw := lp.IPv4s
	if len(raw) == 0 && strings.TrimSpace(lp.Host) != "" {
		raw = []string{lp.Host}
	}
	seen := map[string]bool{}
	var out []string
	for _, s := range raw {
		ip := net.ParseIP(strings.TrimSpace(s))
		if ip == nil || !landisc.IsValidLANIPv4(ip, allowLoopback) {
			continue
		}
		norm := ip.To4().String()
		if selfIPs[norm] || seen[norm] {
			continue
		}
		seen[norm] = true
		out = append(out, norm)
	}
	return out
}

// hostnameServiceMatches reports whether a parsed hostname service tag belongs to this Engine's Service.
func (e *Engine) hostnameServiceMatches(parsedSvc string) bool {
	if len(e.serviceTokens) == 0 {
		return true
	}
	clean := strings.ToLower(strings.TrimSpace(parsedSvc))
	if clean == "" {
		return true
	}
	if _, ok := e.serviceTokens[clean]; ok {
		return true
	}
	if pref := sanitizeMeshServicePrefix(clean); pref != "" {
		if _, ok := e.serviceTokens[pref]; ok {
			return true
		}
	}
	return false
}

// portsWithMeshHost prepends hi.Port when hi carries a dynamic port matching this Engine's Service.
func (e *Engine) portsWithMeshHost(hi HostIdentity, fallback []uint16) []uint16 {
	if hi.Port > 0 && e.hostnameServiceMatches(hi.Service) {
		return dedupPorts([]uint16{hi.Port}, fallback)
	}
	return fallback
}

// matchBridgeServices selects bridge services matching Config.Service and (optionally) Config.FilterService.
// Returns matched services and whether any service matched Config.Service prior to FilterService.
func (e *Engine) matchBridgeServices(svcs []bridge.ServiceRegistration, applyFilter bool) ([]bridge.ServiceRegistration, bool) {
	var out []bridge.ServiceRegistration
	sawNamed := false
	for _, s := range svcs {
		if e.cfg.Service != "" && !strings.EqualFold(strings.TrimSpace(s.Service), e.cfg.Service) {
			continue
		}
		sawNamed = true
		if applyFilter && e.cfg.FilterService != nil && !e.cfg.FilterService(s) {
			continue
		}
		out = append(out, s)
	}
	return out, sawNamed
}

// parsePeerHostname parses raw hostname (falling back to displayName if hostname is empty)
// using ParseMeshHostname and optional Config.ParseCustomHostname.
func (e *Engine) parsePeerHostname(hostname, displayName string) (HostIdentity, bool) {
	primary := strings.TrimSpace(hostname)
	if primary == "" {
		primary = strings.TrimSpace(displayName)
	}
	if primary == "" {
		return HostIdentity{}, false
	}
	hi, ok := ParseMeshHostname(primary)
	if e.cfg.ParseCustomHostname != nil {
		if custom, cok := e.cfg.ParseCustomHostname(primary); cok {
			if !ok {
				return custom, true
			}
			if hi.NodeID.IsZero() && !custom.NodeID.IsZero() {
				hi.NodeID = custom.NodeID
			}
			if hi.Port == 0 && custom.Port > 0 {
				hi.Port = custom.Port
			}
			if hi.LegacyID == "" && custom.LegacyID != "" {
				hi.LegacyID = custom.LegacyID
			}
			if hi.DisplayName == "" && custom.DisplayName != "" {
				hi.DisplayName = custom.DisplayName
			}
			if hi.Service == "" && custom.Service != "" {
				hi.Service = custom.Service
			}
			if hi.Kind == "" && custom.Kind != "" {
				hi.Kind = custom.Kind
			}
		}
	}
	return hi, ok
}

// candidatePortsForNode returns deduplicated non-zero ports combining explicit ports,
// PortsForNodeID(id), and DefaultPorts.
func (e *Engine) candidatePortsForNode(id nodeid.NodeID, explicit []uint16) []uint16 {
	var dynamic []uint16
	if !id.IsZero() && e.cfg.PortsForNodeID != nil {
		dynamic = e.cfg.PortsForNodeID(id)
	}
	return dedupPorts(explicit, dynamic, e.cfg.DefaultPorts)
}

// selfNodeID returns the local NodeID from Config.SelfNodeID or zero if unset.
func (e *Engine) selfNodeID() nodeid.NodeID {
	if e.cfg.SelfNodeID == nil {
		return nodeid.NodeID{}
	}
	return e.cfg.SelfNodeID()
}

// lookupPositiveProbe returns a fresh cached ProbedIdentity for addr if present.
func (e *Engine) lookupPositiveProbe(ch Channel, netID, addr string, now time.Time) (ProbedIdentity, bool) {
	entry, ok := e.getCacheEntry(probeCacheKey(ch, netID, addr), now)
	if !ok || !entry.positive {
		return ProbedIdentity{}, false
	}
	return cloneProbedIdentity(entry.identity), true
}

// peerHasFreshPositive reports whether any ip:port combination has a fresh positive cache entry.
func (e *Engine) peerHasFreshPositive(ch Channel, netID string, ips []string, ports []uint16, now time.Time) bool {
	for _, ip := range ips {
		for _, port := range ports {
			if _, ok := e.lookupPositiveProbe(ch, netID, net.JoinHostPort(ip, strconv.Itoa(int(port))), now); ok {
				return true
			}
		}
	}
	return false
}

// isCached reports whether key currently holds any non-expired positive or negative entry.
func (e *Engine) isCached(key string, now time.Time) bool {
	_, ok := e.getCacheEntry(key, now)
	return ok
}

// getCacheEntry fetches a non-expired cache entry.
func (e *Engine) getCacheEntry(key string, now time.Time) (probeCacheEntry, bool) {
	e.mu.RLock()
	entry, ok := e.probeCache[key]
	e.mu.RUnlock()
	if !ok || !now.Before(entry.expiresAt) {
		return probeCacheEntry{}, false
	}
	return entry, true
}

// storeCacheEntry saves a cache entry and lazily prunes expired entries if the map grows large.
func (e *Engine) storeCacheEntry(key string, entry probeCacheEntry) {
	e.mu.Lock()
	e.probeCache[key] = entry
	if len(e.probeCache) > 512 {
		now := e.now()
		for k, v := range e.probeCache {
			if !now.Before(v.expiresAt) {
				delete(e.probeCache, k)
			}
		}
	}
	e.mu.Unlock()
}

// probeCacheKey builds a channel-scoped cache key so overlapping standalone subnets stay isolated.
func probeCacheKey(ch Channel, netID, addr string) string {
	if ch == ChannelStandalone && netID != "" {
		return "s|" + netID + "|" + addr
	}
	return "b|" + addr
}

// indexHubNetworks indexes HubStatus.Networks by ID.
func indexHubNetworks(st *bridge.Status) map[string]hubNetInfo {
	out := map[string]hubNetInfo{}
	if st == nil {
		return out
	}
	for _, n := range st.Networks {
		if n.ID == "" {
			continue
		}
		out[n.ID] = hubNetInfo{
			id:          n.ID,
			name:        n.Name,
			kind:        n.Kind,
			publicNetID: n.PublicNetID,
		}
	}
	return out
}

// collectSelfIPs returns normalized self overlay IP strings from HubStatus.
func collectSelfIPs(st *bridge.Status) map[string]bool {
	out := map[string]bool{}
	if st == nil {
		return out
	}
	for _, n := range st.Networks {
		if ip := net.ParseIP(strings.TrimSpace(n.SelfIPv4)); ip != nil {
			out[ip.String()] = true
		}
		if ip := net.ParseIP(strings.TrimSpace(n.SelfIPv6)); ip != nil {
			out[ip.String()] = true
		}
	}
	return out
}

// cleanPeerIPs returns sanitized, deduplicated IPv4-first overlay IP strings excluding self,
// loopback, Fake-IP, link-local, and EasyTier Fusion sentinel addresses.
func cleanPeerIPs(ipv4s, ipv6s []string, selfIPs map[string]bool) []string {
	seen := map[string]bool{}
	var out []string
	add := func(raw string) {
		s := strings.TrimSpace(raw)
		if idx := strings.IndexByte(s, '/'); idx > 0 {
			s = s[:idx]
		}
		ip := net.ParseIP(s)
		if ip == nil || ip.IsLoopback() || netaddr.IsInvalidProxyOrReservedIP(ip) {
			return
		}
		norm := ip.String()
		if selfIPs[norm] || seen[norm] {
			return
		}
		seen[norm] = true
		out = append(out, norm)
	}
	for _, s := range ipv4s {
		add(s)
	}
	for _, s := range ipv6s {
		add(s)
	}
	return out
}

// cleanScopedDomain normalizes a scoped overlay FQDN while rejecting bare zone suffixes.
func cleanScopedDomain(raw string) string {
	s := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(raw)), ".")
	if s == "" || netaddr.IsBareOverlayZone(s) {
		return ""
	}
	return s
}

// servicePorts extracts deduplicated non-zero ports from ServiceRegistrations.
func servicePorts(svcs []bridge.ServiceRegistration) []uint16 {
	seen := map[uint16]bool{}
	var out []uint16
	for _, s := range svcs {
		if s.Port > 0 && !seen[s.Port] {
			seen[s.Port] = true
			out = append(out, s.Port)
		}
	}
	return out
}

// dedupPorts concatenates and deduplicates non-zero port slices preserving order.
func dedupPorts(groups ...[]uint16) []uint16 {
	seen := map[uint16]bool{}
	var out []uint16
	for _, g := range groups {
		for _, p := range g {
			if p > 0 && !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	return out
}

// peerDedupKey computes the canonical deduplication key for a DiscoveredPeer.
func peerDedupKey(p DiscoveredPeer) string {
	if !p.NodeID.IsZero() {
		return "n:" + p.NodeID.Hex()
	}
	if p.LegacyID != "" {
		return "l:" + p.LegacyID
	}
	if len(p.Endpoints) > 0 && p.Endpoints[0].Host != "" {
		return "e:" + p.Endpoints[0].Host
	}
	return ""
}

// mergeDiscoveredPeer merges src into dst in place while preserving deduplication.
func mergeDiscoveredPeer(dst *DiscoveredPeer, src DiscoveredPeer) {
	if dst.NodeID.IsZero() && !src.NodeID.IsZero() {
		dst.NodeID = src.NodeID
		dst.NodeIDFormatted = src.NodeID.Format()
	}
	if dst.LegacyID == "" {
		dst.LegacyID = src.LegacyID
	}
	if dst.DisplayName == "" || (src.ProbedVerified && src.DisplayName != "") {
		dst.DisplayName = firstNonEmpty(src.DisplayName, dst.DisplayName)
	}
	if dst.Hostname == "" {
		dst.Hostname = src.Hostname
	}
	if dst.Platform == "" {
		dst.Platform = src.Platform
	}
	dst.SameHostVerified = dst.SameHostVerified || src.SameHostVerified
	dst.ProbedVerified = dst.ProbedVerified || src.ProbedVerified
	dst.ServiceMatched = dst.ServiceMatched || src.ServiceMatched
	if src.RTTMs > 0 && (dst.RTTMs <= 0 || src.RTTMs < dst.RTTMs) {
		dst.RTTMs = src.RTTMs
	}

	chanSet := map[Channel]bool{}
	for _, c := range dst.Channels {
		chanSet[c] = true
	}
	for _, c := range src.Channels {
		chanSet[c] = true
	}
	dst.Channels = dst.Channels[:0]
	if chanSet[ChannelBridge] {
		dst.Channels = append(dst.Channels, ChannelBridge)
	}
	if chanSet[ChannelStandalone] {
		dst.Channels = append(dst.Channels, ChannelStandalone)
	}
	if chanSet[ChannelLAN] {
		dst.Channels = append(dst.Channels, ChannelLAN)
	}

	dst.NetworkIDs = dedupStrings(append(dst.NetworkIDs, src.NetworkIDs...))
	dst.PublicNetIDs = dedupStrings(append(dst.PublicNetIDs, src.PublicNetIDs...))

	epSeen := map[string]int{}
	for i, ep := range dst.Endpoints {
		epSeen[endpointKey(ep)] = i
	}
	for _, ep := range src.Endpoints {
		k := endpointKey(ep)
		if idx, exists := epSeen[k]; exists {
			if ep.Verified {
				dst.Endpoints[idx].Verified = true
			}
			if ep.Direct {
				dst.Endpoints[idx].Direct = true
			}
			if ep.RTTMs > 0 && (dst.Endpoints[idx].RTTMs <= 0 || ep.RTTMs < dst.Endpoints[idx].RTTMs) {
				dst.Endpoints[idx].RTTMs = ep.RTTMs
			}
			continue
		}
		epSeen[k] = len(dst.Endpoints)
		dst.Endpoints = append(dst.Endpoints, ep)
	}

	svcSeen := map[string]bool{}
	for _, s := range dst.Services {
		svcSeen[s.AppID+"|"+s.Service+"|"+strconv.Itoa(int(s.Port))] = true
	}
	for _, s := range src.Services {
		k := s.AppID + "|" + s.Service + "|" + strconv.Itoa(int(s.Port))
		if !svcSeen[k] {
			svcSeen[k] = true
			dst.Services = append(dst.Services, cloneService(s))
		}
	}

	if len(src.Meta) > 0 {
		if dst.Meta == nil {
			dst.Meta = map[string]string{}
		}
		for k, v := range src.Meta {
			if _, exists := dst.Meta[k]; !exists || src.ProbedVerified {
				dst.Meta[k] = v
			}
		}
	}
}

func endpointKey(ep DiscoveredEndpoint) string {
	return string(ep.Channel) + "|" + ep.NetworkID + "|" + ep.Addr
}

func channelPriorityRank(c Channel) int {
	switch c {
	case ChannelLAN:
		return 0
	case ChannelBridge:
		return 1
	case ChannelStandalone:
		return 2
	default:
		return 3
	}
}

func sortDiscoveredEndpoints(eps []DiscoveredEndpoint) {
	sort.SliceStable(eps, func(i, j int) bool {
		a, b := eps[i], eps[j]
		if a.Verified != b.Verified {
			return a.Verified
		}
		ra, rb := channelPriorityRank(a.Channel), channelPriorityRank(b.Channel)
		if ra != rb {
			return ra < rb
		}
		if a.RTTMs > 0 && b.RTTMs > 0 && a.RTTMs != b.RTTMs {
			return a.RTTMs < b.RTTMs
		}
		if (a.RTTMs > 0) != (b.RTTMs > 0) {
			return a.RTTMs > 0
		}
		return a.Addr < b.Addr
	})
}

func peerHasVerifiedEndpoint(p DiscoveredPeer) bool {
	if p.SameHostVerified || p.ProbedVerified {
		return true
	}
	for _, ep := range p.Endpoints {
		if ep.Verified {
			return true
		}
	}
	return false
}

func sortDiscoveredPeers(peers []DiscoveredPeer) {
	sort.SliceStable(peers, func(i, j int) bool {
		a, b := peers[i], peers[j]
		aVer := peerHasVerifiedEndpoint(a)
		bVer := peerHasVerifiedEndpoint(b)
		if aVer != bVer {
			return aVer
		}
		aName := strings.ToLower(firstNonEmpty(a.DisplayName, a.Hostname, a.NodeID.Hex()))
		bName := strings.ToLower(firstNonEmpty(b.DisplayName, b.Hostname, b.NodeID.Hex()))
		if aName != bName {
			return aName < bName
		}
		return a.NodeID.Hex() < b.NodeID.Hex()
	})
}

func hasVerifiedResolved(eps []ResolvedEndpoint) bool {
	for _, ep := range eps {
		if ep.Verified {
			return true
		}
	}
	return false
}

func finalizeResolved(in []ResolvedEndpoint) []ResolvedEndpoint {
	if len(in) == 0 {
		return nil
	}
	byKey := map[string]ResolvedEndpoint{}
	for _, ep := range in {
		k := string(ep.Channel) + "|" + ep.NetworkID + "|" + ep.Addr
		if cur, ok := byKey[k]; ok {
			if ep.Verified && !cur.Verified {
				byKey[k] = ep
			} else if ep.Verified == cur.Verified && ep.RTTMs > 0 && (cur.RTTMs <= 0 || ep.RTTMs < cur.RTTMs) {
				byKey[k] = ep
			}
			continue
		}
		byKey[k] = ep
	}
	out := make([]ResolvedEndpoint, 0, len(byKey))
	for _, ep := range byKey {
		out = append(out, ep)
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if a.Verified != b.Verified {
			return a.Verified
		}
		aIP := net.ParseIP(a.Host) != nil
		bIP := net.ParseIP(b.Host) != nil
		if aIP != bIP {
			return aIP
		}
		ra, rb := channelPriorityRank(a.Channel), channelPriorityRank(b.Channel)
		if ra != rb {
			return ra < rb
		}
		if a.RTTMs > 0 && b.RTTMs > 0 && a.RTTMs != b.RTTMs {
			return a.RTTMs < b.RTTMs
		}
		return a.Addr < b.Addr
	})
	return out
}

func dedupStrings(in []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, s := range in {
		t := strings.TrimSpace(s)
		if t != "" && !seen[t] {
			seen[t] = true
			out = append(out, t)
		}
	}
	return out
}

func nonEmptyStrings(in []string) []string {
	return dedupStrings(in)
}

func nonEmptySlice(s string) []string {
	t := strings.TrimSpace(s)
	if t == "" {
		return nil
	}
	return []string{t}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func firstPositive(vals ...int) int {
	for _, v := range vals {
		if v > 0 {
			return v
		}
	}
	return 0
}

func firstNonZeroPort(a, b uint16) uint16 {
	if a > 0 {
		return a
	}
	return b
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func cloneService(s bridge.ServiceRegistration) bridge.ServiceRegistration {
	cp := s
	if len(s.Protos) > 0 {
		cp.Protos = append([]string(nil), s.Protos...)
	}
	cp.Meta = cloneStringMap(s.Meta)
	return cp
}

func cloneServices(in []bridge.ServiceRegistration) []bridge.ServiceRegistration {
	if len(in) == 0 {
		return nil
	}
	out := make([]bridge.ServiceRegistration, len(in))
	for i, s := range in {
		out[i] = cloneService(s)
	}
	return out
}

func cloneProbedIdentity(in ProbedIdentity) ProbedIdentity {
	cp := in
	cp.Meta = cloneStringMap(in.Meta)
	return cp
}

func cloneDiscoveredPeer(p DiscoveredPeer) DiscoveredPeer {
	cp := p
	if len(p.Channels) > 0 {
		cp.Channels = append([]Channel(nil), p.Channels...)
	}
	if len(p.NetworkIDs) > 0 {
		cp.NetworkIDs = append([]string(nil), p.NetworkIDs...)
	}
	if len(p.PublicNetIDs) > 0 {
		cp.PublicNetIDs = append([]string(nil), p.PublicNetIDs...)
	}
	if len(p.Endpoints) > 0 {
		cp.Endpoints = append([]DiscoveredEndpoint(nil), p.Endpoints...)
	}
	cp.Services = cloneServices(p.Services)
	cp.Meta = cloneStringMap(p.Meta)
	return cp
}

func cloneSnapshot(s Snapshot) Snapshot {
	out := Snapshot{
		Peers:       make([]DiscoveredPeer, len(s.Peers)),
		ByNetwork:   make(map[string][]DiscoveredPeer, len(s.ByNetwork)),
		GeneratedAt: s.GeneratedAt,
	}
	for i, p := range s.Peers {
		out.Peers[i] = cloneDiscoveredPeer(p)
	}
	for k, list := range s.ByNetwork {
		cp := make([]DiscoveredPeer, len(list))
		for i, p := range list {
			cp[i] = cloneDiscoveredPeer(p)
		}
		out.ByNetwork[k] = cp
	}
	return out
}
