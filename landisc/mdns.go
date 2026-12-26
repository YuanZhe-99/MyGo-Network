package landisc

import (
	"errors"
	"net"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

const (
	// DefaultMulticastIP is the standard RFC 6762 IPv4 mDNS multicast group.
	DefaultMulticastIP = "224.0.0.251"
	// DefaultPort is the standard RFC 6762 mDNS UDP port.
	DefaultPort = 5353
	// DefaultMulticastAddr is the default IPv4 mDNS destination ("224.0.0.251:5353").
	DefaultMulticastAddr = "224.0.0.251:5353"
	// DefaultMulticastAddr6 is the link-scoped IPv6 mDNS destination.
	DefaultMulticastAddr6 = "[ff02::fb]:5353"

	// DefaultCacheTTL is the default in-memory cache lifetime for discovered LAN peers.
	DefaultCacheTTL = 120 * time.Second
	// DefaultQueryWindow is the default bounded collection window for on-demand Query calls.
	DefaultQueryWindow = 450 * time.Millisecond
	// defaultSecondAnnounceDelay is the one-shot delay before the second startup announcement.
	defaultSecondAnnounceDelay = 500 * time.Millisecond
	// defaultSecondQueryDelay is the one-shot delay before the second query transmission inside Query.
	defaultSecondQueryDelay = 150 * time.Millisecond

	mdnsMulticastTTL = 255
	udpReadBufBytes  = 4096
)

// ErrClosed reports that a landisc Service has been permanently closed.
var ErrClosed = errors.New("landisc: service closed")

// LANInterface describes one eligible address. Index is zero when unresolved.
type LANInterface struct {
	Index int
	Name  string
	IP    net.IP
	Mask  net.IPMask
}

// Advertisement describes a local MyGo service advertised over _mygo._tcp.local.
type Advertisement struct {
	NodeID      nodeid.NodeID     `json:"node_id"`
	Service     string            `json:"service"`
	AppID       string            `json:"app_id,omitempty"`
	DisplayName string            `json:"display_name,omitempty"`
	Platform    string            `json:"platform,omitempty"`
	Port        uint16            `json:"port"`
	Meta        map[string]string `json:"meta,omitempty"`
}

// Peer describes one LAN service peer discovered over _mygo._tcp.local.
type Peer struct {
	NodeID      nodeid.NodeID     `json:"node_id"`
	Service     string            `json:"service"`
	AppID       string            `json:"app_id,omitempty"`
	DisplayName string            `json:"display_name,omitempty"`
	Platform    string            `json:"platform,omitempty"`
	Host        string            `json:"host"`
	IPv4s       []string          `json:"ipv4s,omitempty"`
	IPv6s       []string          `json:"ipv6s,omitempty"`
	Port        uint16            `json:"port"`
	Addr        string            `json:"addr"`
	TargetHost  string            `json:"target_host,omitempty"`
	Instance    string            `json:"instance,omitempty"`
	Meta        map[string]string `json:"meta,omitempty"`
	TTLSeconds  uint32            `json:"ttl_seconds,omitempty"`
	SeenAt      time.Time         `json:"seen_at"`
	ExpiresAt   time.Time         `json:"expires_at"`
}

// QueryOptions configures optional targeted early-exit behavior for QueryWithOptions.
type QueryOptions struct {
	// ServiceFilter restricts returned peers to services matching ServiceFilter
	// (empty returns all discovered _mygo._tcp.local. services).
	ServiceFilter string
	// TargetNodeID optionally causes QueryWithOptions to return immediately as soon
	// as a matching advertisement for TargetNodeID (matching ServiceMatcher if set) arrives.
	TargetNodeID nodeid.NodeID
	// ServiceMatcher optionally decides whether a peer's Service matches the caller's
	// desired service (used together with TargetNodeID for early exit).
	ServiceMatcher func(service string) bool
}

// Config configures a landisc Service (combined passive mDNS responder and
// strictly on-demand querier with zero background polling timers).
type Config struct {
	// Service is the default logical service name used when Advertisement.Service is omitted.
	Service string
	// AppID is the default application identifier used when Advertisement.AppID is omitted.
	AppID string
	// SelfNodeID returns this device's own NodeID so self-advertisements are ignored.
	SelfNodeID func() nodeid.NodeID
	// MulticastAddr selects a single destination. Empty enables both default groups with the default bind.
	// Unit tests may set "224.0.0.251:<ephemeral>" or "127.0.0.1:<ephemeral>".
	MulticastAddr string
	// BindAddr optionally overrides the responder listen address. Defaults to
	// "0.0.0.0:<port>" for multicast destinations or MulticastAddr for unicast destinations.
	BindAddr string
	// AllowLoopback permits loopback interfaces and peer records strictly for deterministic
	// unit tests; defaults to false so production deployments never advertise or accept loopback.
	AllowLoopback bool
	// InterfaceSnapshots optionally overrides netaddr.InterfaceSnapshots() for testing.
	InterfaceSnapshots func() ([]netaddr.InterfaceSnapshot, error)
	// QueryWindow overrides DefaultQueryWindow (450ms) for bounded on-demand Query calls.
	QueryWindow time.Duration
	// CacheTTL overrides DefaultCacheTTL (120s) for cached LAN peers.
	CacheTTL time.Duration
	// OnPeerChange receives coalesced snapshots asynchronously and may call Close.
	OnPeerChange func([]Peer)
	// Now overrides time.Now for deterministic TTL expiration tests.
	Now func() time.Time
}

// Service manages an optional passive RFC 6762 / RFC 6763 mDNS responder and a
// strictly on-demand ephemeral-port querier with an in-memory TTL cache.
//
// Invariants:
//   - Zero background polling timers.
//   - UDP :5353 responder socket is open ONLY while advertising (ad != nil && ad.Port > 0 && !Suspended).
//   - Lifecycle operations serialize teardown without holding mu while joining readers.
//   - Concurrent queries share a bounded window. Suspension drains all network workers.
type Service struct {
	cfg                Config
	mcastAddr          *net.UDPAddr
	queryWindow        time.Duration
	cacheTTL           time.Duration
	now                func() time.Time
	mu                 sync.Mutex
	closed             bool
	suspended          bool
	ad                 *Advertisement
	lifecycle          sync.Mutex
	resp               *responder
	scan               *queryWindow
	notifying, pending bool

	cacheMu sync.RWMutex
	peers   map[string]lease
}

// New constructs a landisc Service with zero open sockets and zero running goroutines.
// Inputs: cfg configuring multicast target, service defaults, loopback test flags, and hooks.
// Returns: an initialized *Service.
func New(cfg Config) *Service {
	rawAddr := strings.TrimSpace(cfg.MulticastAddr)
	if rawAddr == "" {
		rawAddr = DefaultMulticastAddr
	}
	udpAddr, err := net.ResolveUDPAddr("udp", rawAddr)
	if err != nil || udpAddr == nil || udpAddr.IP == nil || udpAddr.Port <= 0 {
		udpAddr = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: DefaultPort}
	}
	qWin := cfg.QueryWindow
	if qWin <= 0 {
		qWin = DefaultQueryWindow
	}
	cTTL := cfg.CacheTTL
	if cTTL <= 0 {
		cTTL = DefaultCacheTTL
	}
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	return &Service{
		cfg:         cfg,
		mcastAddr:   udpAddr,
		queryWindow: qWin,
		cacheTTL:    cTTL,
		now:         nowFn,
		peers:       map[string]lease{},
	}
}

// AllowLoopback reports whether this Service accepts loopback interfaces and peers (tests only).
func (s *Service) AllowLoopback() bool {
	return s.cfg.AllowLoopback
}

// IsSuspended reports whether responder advertising and active queries are suspended.
func (s *Service) IsSuspended() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.suspended
}

// IsAdvertising reports whether the passive mDNS responder UDP socket is currently open.
func (s *Service) IsAdvertising() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.resp != nil
}

// ResponderAddr returns the first active listener address, or an empty string.
func (s *Service) ResponderAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.resp == nil {
		return ""
	}
	return s.resp.sockets[0].conn.LocalAddr().String()
}

// SetAdvertising configures or stops the passive mDNS responder.
// Passing nil or an advertisement with Port == 0 / zero NodeID stops the responder,
// sending a 1-shot TTL=0 goodbye packet and closing the UDP socket completely.
// While Suspended is true, the desired advertisement is saved without opening a socket
// and starts automatically once SetSuspended(false) is called.
// Side effects: opens or closes the shared UDP responder socket and transmits announcements/goodbyes.
func (s *Service) SetAdvertising(ad *Advertisement) error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	s.mu.Lock()
	closed := s.closed
	s.mu.Unlock()
	if closed {
		return ErrClosed
	}
	var desired *Advertisement
	if ad != nil && ad.Port != 0 && !ad.NodeID.IsZero() {
		normalized := s.normalizeAdvertisement(*ad)
		if _, err := BuildTXTRecords(normalized); err != nil {
			return err
		}
		desired = &normalized
	}
	return s.applyAdvertisement(desired)
}

// applyAdvertisement reconciles an immutable interface snapshot under lifecycle.
func (s *Service) applyAdvertisement(ad *Advertisement) error {
	s.mu.Lock()
	old := s.resp
	paused := s.suspended
	s.mu.Unlock()
	var links []LANInterface
	if ad != nil && !paused {
		links = s.lanInterfaces()
	}
	if old != nil && ad != nil && reflect.DeepEqual(old.links, links) && reflect.DeepEqual(old.ad, *ad) {
		return nil
	}
	s.mu.Lock()
	s.resp = nil
	q := s.scan
	s.mu.Unlock()
	if old != nil {
		old.stop()
		if ad != nil && !paused && !reflect.DeepEqual(old.links, links) {
			if q != nil {
				q.cancel()
				<-q.done
			}
			s.pruneLinks(links)
		}
	}
	s.mu.Lock()
	s.ad = ad
	s.mu.Unlock()
	if len(links) == 0 {
		return nil
	}
	r, err := s.openResponder(*ad, links)
	if err != nil || r == nil {
		return err
	}
	s.mu.Lock()
	s.resp = r
	s.mu.Unlock()
	r.start(s)
	return nil
}

// StopResponder stops advertising immediately, emitting a 1-shot TTL=0 goodbye
// packet and closing the UDP responder socket (0 goroutines, 0 sockets).
func (s *Service) StopResponder() error {
	return s.SetAdvertising(nil)
}

// SetSuspended drains active sockets and retains the desired advertisement for resume.
func (s *Service) SetSuspended(paused bool) error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	s.mu.Lock()
	if s.closed || s.suspended == paused {
		s.mu.Unlock()
		return nil
	}
	s.suspended = paused
	ad := s.ad
	q := s.scan
	s.mu.Unlock()
	if paused && q != nil {
		q.cancel()
		<-q.done
	}
	return s.applyAdvertisement(ad)
}

// Close drains all network workers without waiting for user notification handlers.
func (s *Service) Close() error {
	s.lifecycle.Lock()
	defer s.lifecycle.Unlock()
	s.mu.Lock()
	s.closed = true
	q := s.scan
	s.mu.Unlock()
	if q != nil {
		q.cancel()
		<-q.done
	}
	return s.applyAdvertisement(nil)
}

// notifyPeerChange queues at most one pending snapshot behind a running callback.
func (s *Service) notifyPeerChange() {
	if s.cfg.OnPeerChange == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed || s.suspended {
		return
	}
	if s.notifying {
		s.pending = true
		return
	}
	s.notifying = true
	go func() {
		s.mu.Lock()
		for !s.closed && !s.suspended {
			s.pending = false
			s.mu.Unlock()
			s.cfg.OnPeerChange(s.Peers(""))
			s.mu.Lock()
			if !s.pending {
				break
			}
		}
		s.notifying = false
		s.mu.Unlock()
	}()
}

// normalizeAdvertisement populates defaults from Service Config and sanitizes metadata.
func (s *Service) normalizeAdvertisement(ad Advertisement) Advertisement {
	cp := cloneAdvertisement(ad)
	if strings.TrimSpace(cp.Service) == "" {
		cp.Service = strings.TrimSpace(s.cfg.Service)
	}
	if strings.TrimSpace(cp.AppID) == "" {
		cp.AppID = strings.TrimSpace(s.cfg.AppID)
	}
	if strings.TrimSpace(cp.Platform) == "" {
		cp.Platform = runtime.GOOS
	}
	cp.Meta = SanitizeMeta(cp.Meta)
	cp.Service = SanitizeTXTField(cp.Service, maxShortFieldBytes)
	cp.AppID = SanitizeTXTField(cp.AppID, maxShortFieldBytes)
	cp.DisplayName = SanitizeTXTField(cp.DisplayName, maxDisplayNameBytes)
	cp.Platform = strings.ToLower(SanitizeTXTField(cp.Platform, 32))
	return cp
}

// selfNodeID returns the local NodeID from Config.SelfNodeID or active Advertisement.
func (s *Service) selfNodeID() nodeid.NodeID {
	if s.cfg.SelfNodeID != nil {
		if id := s.cfg.SelfNodeID(); !id.IsZero() {
			return id
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.ad != nil {
		return s.ad.NodeID
	}
	return nodeid.NodeID{}
}
