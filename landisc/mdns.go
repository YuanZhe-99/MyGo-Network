package landisc

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"sort"
	"strconv"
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

// LANInterface describes one proxy-clean physical/LAN IPv4 interface eligible
// for mDNS multicast group membership, query emission, and A-record responses.
type LANInterface struct {
	Name string
	IP   net.IP
	Mask net.IPMask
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
	// MulticastAddr overrides DefaultMulticastAddr ("224.0.0.251:5353").
	// Unit tests may set "224.0.0.251:<ephemeral>" or "127.0.0.1:<ephemeral>".
	MulticastAddr string
	// BindAddr optionally overrides the responder listen address. Defaults to
	// "0.0.0.0:<port>" for multicast destinations or MulticastAddr for unicast destinations.
	BindAddr string
	// AllowLoopback permits 127.0.0.1 interfaces and peer records strictly for deterministic
	// unit tests; defaults to false so production deployments never advertise or accept loopback.
	AllowLoopback bool
	// InterfaceSnapshots optionally overrides netaddr.InterfaceSnapshots() for testing.
	InterfaceSnapshots func() ([]netaddr.InterfaceSnapshot, error)
	// QueryWindow overrides DefaultQueryWindow (450ms) for bounded on-demand Query calls.
	QueryWindow time.Duration
	// CacheTTL overrides DefaultCacheTTL (120s) for cached LAN peers.
	CacheTTL time.Duration
	// OnPeerChange is invoked outside internal locks whenever the cached LAN peer list changes.
	OnPeerChange func([]Peer)
	// Now overrides time.Now for deterministic TTL expiration tests.
	Now func() time.Time
}

// IsValidLANIPv4 reports whether ip is a valid LAN IPv4 address eligible for
// mDNS advertisement or peer acceptance, rejecting nil, IPv6, unspecified,
// multicast, link-local (169.254.0.0/16), Fake-IP (198.18.0.0/15), CGNAT /
// Tailscale (100.64.0.0/10), EasyTier Fusion sentinels (100.100.100.x, 127.0.0.153),
// reserved/public WAN ranges, and loopback (unless allowLoopback is true).
func IsValidLANIPv4(ip net.IP, allowLoopback bool) bool {
	if ip == nil {
		return false
	}
	v4 := ip.To4()
	if v4 == nil {
		return false
	}
	if netaddr.IsInvalidProxyOrReservedIP(v4) || netaddr.IsCGNATIP(v4) {
		return false
	}
	if v4.IsLoopback() {
		return allowLoopback
	}
	return v4.IsPrivate()
}

// FilterLANInterfaces filters OS or Android ConnectivityManager interface snapshots
// via netaddr rules, returning ONLY proxy-clean physical/LAN IPv4 interfaces
// (excluding loopback unless allowLoopback is true, proxy TUNs, virtual Hyper-V /
// WSL / Docker / VMware bridges, cellular rmnet/ccmni adapters, mesh/point-to-point
// overlay TUNs, Fake-IPs, CGNAT/Tailscale, Fusion sentinels, and link-local IPs).
func FilterLANInterfaces(ifaces []netaddr.InterfaceSnapshot, allowLoopback bool) []LANInterface {
	var out []LANInterface
	seen := map[string]bool{}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 {
			continue
		}
		isLoop := iface.Flags&net.FlagLoopback != 0
		if isLoop && !allowLoopback {
			continue
		}
		if !isLoop {
			if iface.Cellular ||
				netaddr.IsCellularInterfaceName(iface.Name) ||
				netaddr.IsProxyTUNName(iface.Name) ||
				netaddr.IsLocalVirtualBridgeName(iface.Name) ||
				netaddr.IsOverlayOrTUNInterface(iface) {
				continue
			}
		}
		for _, ipNet := range iface.Addrs {
			v4 := ipNet.IP.To4()
			if v4 == nil || !IsValidLANIPv4(v4, allowLoopback) {
				continue
			}
			key := v4.String()
			if seen[key] {
				continue
			}
			seen[key] = true
			ipCopy := make(net.IP, 4)
			copy(ipCopy, v4)
			var maskCopy net.IPMask
			if len(ipNet.Mask) == 4 {
				maskCopy = make(net.IPMask, 4)
				copy(maskCopy, ipNet.Mask)
			} else if len(ipNet.Mask) == 16 {
				maskCopy = make(net.IPMask, 4)
				copy(maskCopy, ipNet.Mask[12:16])
			}
			out = append(out, LANInterface{
				Name: iface.Name,
				IP:   ipCopy,
				Mask: maskCopy,
			})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		return out[i].IP.String() < out[j].IP.String()
	})
	return out
}

// Service manages an optional passive RFC 6762 / RFC 6763 mDNS responder and a
// strictly on-demand ephemeral-port querier with an in-memory TTL cache.
//
// Invariants:
//   - Zero background polling timers.
//   - UDP :5353 responder socket is open ONLY while advertising (ad != nil && ad.Port > 0 && !Suspended).
//   - StopResponder, SetSuspended(true), and Close emit a 1-shot TTL=0 goodbye packet and
//     close the UDP socket completely (0 goroutines, 0 sockets, 0 battery).
//   - Query opens an ephemeral :0 UDP socket, sends bounded queries, updates cache, and closes it immediately.
type Service struct {
	cfg         Config
	mcastAddr   *net.UDPAddr
	mcast4      [4]byte
	isMulticast bool
	bindAddr    string
	queryWindow time.Duration
	cacheTTL    time.Duration
	now         func() time.Time

	mu        sync.Mutex
	closed    bool
	suspended bool
	ad        *Advertisement

	respConn      *net.UDPConn
	respCancel    context.CancelFunc
	respDone      chan struct{}
	announceTimer *time.Timer
	sendMu        sync.Mutex

	cacheMu sync.RWMutex
	peers   map[string]Peer
}

// New constructs a landisc Service with zero open sockets and zero running goroutines.
// Inputs: cfg configuring multicast target, service defaults, loopback test flags, and hooks.
// Returns: an initialized *Service.
func New(cfg Config) *Service {
	rawAddr := strings.TrimSpace(cfg.MulticastAddr)
	if rawAddr == "" {
		rawAddr = DefaultMulticastAddr
	}
	udpAddr, err := net.ResolveUDPAddr("udp4", rawAddr)
	if err != nil || udpAddr == nil || udpAddr.IP == nil || udpAddr.Port <= 0 {
		udpAddr = &net.UDPAddr{IP: net.IPv4(224, 0, 0, 251), Port: DefaultPort}
	}
	v4 := udpAddr.IP.To4()
	if v4 == nil {
		v4 = net.IPv4(224, 0, 0, 251)
		udpAddr.IP = v4
	}
	var m4 [4]byte
	copy(m4[:], v4)
	isMcast := v4.IsMulticast()

	bindAddr := strings.TrimSpace(cfg.BindAddr)
	if bindAddr == "" {
		if isMcast {
			bindAddr = net.JoinHostPort("0.0.0.0", strconv.Itoa(udpAddr.Port))
		} else {
			bindAddr = net.JoinHostPort(v4.String(), strconv.Itoa(udpAddr.Port))
		}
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
		mcast4:      m4,
		isMulticast: isMcast,
		bindAddr:    bindAddr,
		queryWindow: qWin,
		cacheTTL:    cTTL,
		now:         nowFn,
		peers:       map[string]Peer{},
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
	return s.respConn != nil
}

// ResponderAddr returns the bound local UDP address string when the responder is active, or "".
func (s *Service) ResponderAddr() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.respConn == nil {
		return ""
	}
	return s.respConn.LocalAddr().String()
}

// SetAdvertising configures or stops the passive mDNS responder.
// Passing nil or an advertisement with Port == 0 / zero NodeID stops the responder,
// sending a 1-shot TTL=0 goodbye packet and closing the UDP socket completely.
// While Suspended is true, the desired advertisement is saved without opening a socket
// and starts automatically once SetSuspended(false) is called.
// Side effects: opens or closes the shared UDP responder socket and transmits announcements/goodbyes.
func (s *Service) SetAdvertising(ad *Advertisement) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return ErrClosed
	}

	if ad == nil || ad.Port == 0 || ad.NodeID.IsZero() {
		oldAd := s.ad
		s.ad = nil
		conn, cancel, done, timer := s.detachResponderLocked()
		s.mu.Unlock()
		s.teardownResponder(conn, cancel, done, timer, oldAd)
		return nil
	}

	normAd := s.normalizeAdvertisement(*ad)
	if _, err := BuildTXTRecords(normAd); err != nil {
		s.mu.Unlock()
		return err
	}

	prevAd := s.ad
	s.ad = &normAd

	if s.suspended {
		conn, cancel, done, timer := s.detachResponderLocked()
		s.mu.Unlock()
		s.teardownResponder(conn, cancel, done, timer, prevAd)
		return nil
	}

	// If responder is already open, update in place (emitting goodbye for old instance if renamed).
	if s.respConn != nil {
		conn := s.respConn
		if s.announceTimer != nil {
			s.announceTimer.Stop()
			s.announceTimer = nil
		}
		// Refresh multicast group memberships in case a Wi-Fi interface just came up.
		lanIfaces := s.lanInterfaces()
		if s.isMulticast {
			for _, lif := range lanIfaces {
				var ip4 [4]byte
				copy(ip4[:], lif.IP.To4())
				_ = joinMulticastGroup(conn, s.mcast4, ip4)
			}
		}
		var goodbyePkt []byte
		if prevAd != nil && !strings.EqualFold(FormatInstanceName(prevAd.Service, prevAd.NodeID), FormatInstanceName(normAd.Service, normAd.NodeID)) {
			goodbyePkt = s.buildGoodbyePacket(*prevAd)
		}
		s.armSecondAnnouncementLocked(conn, normAd)
		s.mu.Unlock()

		if len(goodbyePkt) > 0 {
			s.transmitPacket(conn, goodbyePkt, lanIfaces)
		}
		s.sendAnnouncement(conn, normAd, lanIfaces)
		return nil
	}

	return s.startResponderLocked(normAd)
}

// StopResponder stops advertising immediately, emitting a 1-shot TTL=0 goodbye
// packet and closing the UDP responder socket (0 goroutines, 0 sockets).
func (s *Service) StopResponder() error {
	return s.SetAdvertising(nil)
}

// SetSuspended toggles background idle suspension (e.g. Android background idle).
// When suspended is true, emits a 1-shot TTL=0 goodbye packet and closes the responder
// UDP socket completely while preserving the configured Advertisement.
// When suspended is false, automatically resumes the responder if an Advertisement is set.
func (s *Service) SetSuspended(suspended bool) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	if s.suspended == suspended {
		s.mu.Unlock()
		return nil
	}
	s.suspended = suspended
	if suspended {
		oldAd := s.ad
		conn, cancel, done, timer := s.detachResponderLocked()
		s.mu.Unlock()
		s.teardownResponder(conn, cancel, done, timer, oldAd)
		return nil
	}
	if s.ad != nil && s.respConn == nil {
		return s.startResponderLocked(*s.ad)
	}
	s.mu.Unlock()
	return nil
}

// Close permanently stops the Service, emits a 1-shot TTL=0 goodbye packet if
// advertising, closes the UDP socket, and waits for the responder goroutine to exit.
func (s *Service) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	oldAd := s.ad
	s.ad = nil
	conn, cancel, done, timer := s.detachResponderLocked()
	s.mu.Unlock()

	s.teardownResponder(conn, cancel, done, timer, oldAd)
	return nil
}

// ClearCache removes all cached LAN peers in memory.
func (s *Service) ClearCache() {
	s.cacheMu.Lock()
	clear(s.peers)
	s.cacheMu.Unlock()
}

// Peers returns a snapshot of currently cached, non-expired LAN peers in O(N)
// with zero network I/O. Passing an empty serviceFilter returns all services.
func (s *Service) Peers(serviceFilter string) []Peer {
	now := s.now()
	filter := strings.TrimSpace(serviceFilter)

	s.cacheMu.Lock()
	for k, p := range s.peers {
		if !now.Before(p.ExpiresAt) {
			delete(s.peers, k)
		}
	}
	out := make([]Peer, 0, len(s.peers))
	for _, p := range s.peers {
		if filter != "" && !strings.EqualFold(p.Service, filter) {
			continue
		}
		out = append(out, clonePeer(p))
	}
	s.cacheMu.Unlock()

	sortPeers(out)
	return out
}

// Query executes a strictly on-demand mDNS PTR query for _mygo._tcp.local.
// It opens an ephemeral :0 UDP socket (working even when the :5353 responder is off),
// transmits queries across valid LAN interfaces at 0ms and 150ms, collects unicast
// and multicast responses until ctx deadline (default bounded 450ms window), updates
// the in-memory LAN cache, and closes the ephemeral socket immediately.
// Notes: Returns cached peers immediately without opening a socket when Suspended.
func (s *Service) Query(ctx context.Context, serviceFilter string) ([]Peer, error) {
	return s.QueryWithOptions(ctx, QueryOptions{ServiceFilter: serviceFilter})
}

// QueryWithOptions runs an on-demand mDNS query with optional target-NodeID early exit.
func (s *Service) QueryWithOptions(ctx context.Context, opts QueryOptions) ([]Peer, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	s.mu.Lock()
	closed := s.closed
	suspended := s.suspended
	s.mu.Unlock()
	if closed {
		return nil, ErrClosed
	}
	if suspended {
		return s.Peers(opts.ServiceFilter), nil
	}
	if ctx.Err() != nil {
		return s.Peers(opts.ServiceFilter), ctx.Err()
	}

	lanIfaces := s.lanInterfaces()
	if len(lanIfaces) == 0 {
		return s.Peers(opts.ServiceFilter), nil
	}

	bindHost := "0.0.0.0:0"
	if !s.isMulticast && s.mcastAddr.IP.IsLoopback() {
		bindHost = "127.0.0.1:0"
	}
	laddr, err := net.ResolveUDPAddr("udp4", bindHost)
	if err != nil {
		return nil, err
	}
	conn, err := net.ListenUDP("udp4", laddr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	disableUDPConnReset(conn)
	if s.isMulticast {
		_ = configureMulticastSocket(conn, mdnsMulticastTTL, true)
	}

	qctx, cancel := context.WithTimeout(ctx, s.queryWindow)
	defer cancel()
	deadline, _ := qctx.Deadline()

	stopCloser := context.AfterFunc(qctx, func() {
		_ = conn.SetReadDeadline(time.Now())
	})
	defer stopCloser()

	// Send first query immediately (QU=true requests direct unicast reply to our ephemeral port).
	queryPktQU, err := EncodeQuery(0, ServiceDomain, TypePTR, true)
	if err != nil {
		return nil, err
	}
	queryPktMC, err := EncodeQuery(0, ServiceDomain, TypePTR, false)
	if err != nil {
		return nil, err
	}

	var qSendMu sync.Mutex
	sendQuery := func(pkt []byte) {
		qSendMu.Lock()
		defer qSendMu.Unlock()
		if !s.isMulticast {
			_, _ = conn.WriteToUDP(pkt, s.mcastAddr)
			return
		}
		for _, lif := range lanIfaces {
			var ip4 [4]byte
			copy(ip4[:], lif.IP.To4())
			_ = setMulticastInterface(conn, ip4)
			_, _ = conn.WriteToUDP(pkt, s.mcastAddr)
		}
	}

	sendQuery(queryPktQU)

	secondDelay := defaultSecondQueryDelay
	if rem := time.Until(deadline); rem > 0 && secondDelay >= rem {
		secondDelay = rem / 3
	}
	var secondTimer *time.Timer
	if secondDelay > 0 {
		secondTimer = time.AfterFunc(secondDelay, func() {
			if qctx.Err() != nil {
				return
			}
			sendQuery(queryPktMC)
		})
		defer secondTimer.Stop()
	}

	_ = conn.SetReadDeadline(deadline)
	buf := make([]byte, udpReadBufBytes)
	matchedTarget := false
	for {
		n, raddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			if qctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				break
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() {
				break
			}
			continue
		}
		if n < dnsHeaderLen || raddr == nil {
			continue
		}
		msg, err := DecodeMessage(buf[:n])
		if err != nil || !msg.IsResponse() {
			continue
		}
		updatedPeers, changed := s.ingestResponse(msg, raddr.IP, lanIfaces)
		if changed {
			s.notifyPeerChange()
		}
		if !opts.TargetNodeID.IsZero() {
			for _, p := range updatedPeers {
				if p.NodeID == opts.TargetNodeID && s.targetServiceMatches(p.Service, opts) {
					matchedTarget = true
					break
				}
			}
			if matchedTarget {
				break
			}
		}
	}

	if secondTimer != nil {
		secondTimer.Stop()
	}
	res := s.Peers(opts.ServiceFilter)
	if ctx.Err() != nil && len(res) == 0 {
		return nil, ctx.Err()
	}
	return res, nil
}

// startResponderLocked opens the shared UDP socket, joins multicast groups on valid
// LAN interfaces, starts the single passive read loop, and sends startup announcements.
// Caller must hold s.mu; this method unlocks s.mu before performing network I/O.
func (s *Service) startResponderLocked(ad Advertisement) error {
	lc := net.ListenConfig{Control: reuseControl}
	pc, err := lc.ListenPacket(context.Background(), "udp4", s.bindAddr)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	conn, ok := pc.(*net.UDPConn)
	if !ok {
		_ = pc.Close()
		s.mu.Unlock()
		return errors.New("landisc: listener did not return UDPConn")
	}

	lanIfaces := s.lanInterfaces()
	if s.isMulticast {
		_ = configureMulticastSocket(conn, mdnsMulticastTTL, true)
		joined := 0
		var lastJoinErr error
		for _, lif := range lanIfaces {
			var ip4 [4]byte
			copy(ip4[:], lif.IP.To4())
			if err := joinMulticastGroup(conn, s.mcast4, ip4); err != nil {
				lastJoinErr = err
			} else {
				joined++
			}
		}
		if len(lanIfaces) > 0 && joined == 0 && lastJoinErr != nil {
			_ = conn.Close()
			s.mu.Unlock()
			return fmt.Errorf("landisc: join multicast group %s: %w", s.mcastAddr.IP, lastJoinErr)
		}
	}

	rCtx, rCancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	s.respConn = conn
	s.respCancel = rCancel
	s.respDone = done
	s.armSecondAnnouncementLocked(conn, ad)
	s.mu.Unlock()

	go s.serveLoop(rCtx, conn, done)
	s.sendAnnouncement(conn, ad, lanIfaces)
	return nil
}

// armSecondAnnouncementLocked schedules the single 500ms startup second announcement.
func (s *Service) armSecondAnnouncementLocked(conn *net.UDPConn, ad Advertisement) {
	if s.announceTimer != nil {
		s.announceTimer.Stop()
	}
	adCopy := cloneAdvertisement(ad)
	s.announceTimer = time.AfterFunc(defaultSecondAnnounceDelay, func() {
		s.mu.Lock()
		active := !s.closed && !s.suspended && s.respConn == conn && s.ad != nil
		var curAd Advertisement
		if active {
			curAd = cloneAdvertisement(*s.ad)
		}
		s.mu.Unlock()
		if !active {
			return
		}
		if !strings.EqualFold(FormatInstanceName(curAd.Service, curAd.NodeID), FormatInstanceName(adCopy.Service, adCopy.NodeID)) {
			return
		}
		s.sendAnnouncement(conn, curAd, s.lanInterfaces())
	})
}

// detachResponderLocked extracts and clears active responder fields under s.mu.
func (s *Service) detachResponderLocked() (*net.UDPConn, context.CancelFunc, chan struct{}, *time.Timer) {
	conn := s.respConn
	cancel := s.respCancel
	done := s.respDone
	timer := s.announceTimer
	s.respConn = nil
	s.respCancel = nil
	s.respDone = nil
	s.announceTimer = nil
	return conn, cancel, done, timer
}

// teardownResponder cancels any pending announcement timer, emits a 1-shot TTL=0
// goodbye packet, closes the UDP socket, and waits for serveLoop to exit cleanly.
func (s *Service) teardownResponder(conn *net.UDPConn, cancel context.CancelFunc, done chan struct{}, timer *time.Timer, oldAd *Advertisement) {
	if timer != nil {
		timer.Stop()
	}
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		if oldAd != nil && !oldAd.NodeID.IsZero() {
			if pkt := s.buildGoodbyePacket(*oldAd); len(pkt) > 0 {
				s.transmitPacket(conn, pkt, s.lanInterfaces())
			}
		}
		_ = conn.Close()
	}
	if done != nil {
		<-done
	}
}

// serveLoop blocks passively in ReadFromUDP, replying to incoming _mygo._tcp.local.
// queries and passively updating the LAN cache on peer announcements or goodbyes.
func (s *Service) serveLoop(ctx context.Context, conn *net.UDPConn, done chan struct{}) {
	defer close(done)
	buf := make([]byte, udpReadBufBytes)
	for {
		n, raddr, err := conn.ReadFromUDP(buf)
		if err != nil {
			if ctx.Err() != nil || errors.Is(err, net.ErrClosed) {
				return
			}
			// Ignore transient OS UDP errors while socket remains open.
			continue
		}
		if n < dnsHeaderLen || raddr == nil {
			continue
		}
		msg, err := DecodeMessage(buf[:n])
		if err != nil {
			continue
		}
		if msg.IsResponse() {
			if _, changed := s.ingestResponse(msg, raddr.IP, s.lanInterfaces()); changed {
				s.notifyPeerChange()
			}
			continue
		}
		if msg.IsQuery() {
			s.handleQuery(conn, msg, raddr)
		}
	}
}

// handleQuery checks whether msg queries our active service and sends a direct
// unicast reply to raddr (plus a multicast reply when QU is not requested).
func (s *Service) handleQuery(conn *net.UDPConn, msg Message, raddr *net.UDPAddr) {
	s.mu.Lock()
	if s.closed || s.suspended || s.ad == nil || s.respConn != conn {
		s.mu.Unlock()
		return
	}
	ad := cloneAdvertisement(*s.ad)
	s.mu.Unlock()

	inst := FormatInstanceName(ad.Service, ad.NodeID)
	target := FormatTargetHost(ad.Service, ad.NodeID)

	wantFull := false
	wantInstance := false
	wantHost := false
	wantMeta := false
	allQU := true

	for _, q := range msg.Questions {
		if (q.Class & 0x7fff) != ClassIN {
			continue
		}
		qname := normalizeDNSName(q.Name)
		matched := false
		switch {
		case qname == ServiceDomain && (q.Type == TypePTR || q.Type == TypeANY):
			wantFull = true
			matched = true
		case qname == inst && (q.Type == TypeSRV || q.Type == TypeTXT || q.Type == TypeANY):
			wantInstance = true
			matched = true
		case qname == target && (q.Type == TypeA || q.Type == TypeANY):
			wantHost = true
			matched = true
		case qname == DNSSDMetaQueryDomain && (q.Type == TypePTR || q.Type == TypeANY):
			wantMeta = true
			matched = true
		}
		if matched && !q.Unicast {
			allQU = false
		}
	}
	if !wantFull && !wantInstance && !wantHost && !wantMeta {
		return
	}

	lanIfaces := s.lanInterfaces()
	orderedIPs := orderIPsForPeer(lanIfaces, raddr.IP)
	if len(orderedIPs) == 0 {
		return
	}

	var answers, additionals []ResourceRecord
	switch {
	case wantFull:
		recs, err := BuildAnnouncementRecords(ad, orderedIPs, DefaultTTLSeconds)
		if err != nil || len(recs) == 0 {
			return
		}
		answers = recs[:1]     // PTR in Answer section
		additionals = recs[1:] // SRV + TXT + A in Additional section
	case wantInstance:
		recs, err := BuildAnnouncementRecords(ad, orderedIPs, DefaultTTLSeconds)
		if err != nil || len(recs) < 3 {
			return
		}
		answers = recs[1:3]    // SRV + TXT
		additionals = recs[3:] // A records
	case wantHost:
		for _, ip := range orderedIPs {
			answers = append(answers, ResourceRecord{
				Name:       target,
				Type:       TypeA,
				Class:      ClassCacheFlush,
				TTL:        DefaultTTLSeconds,
				IPv4:       ip,
				CacheFlush: true,
			})
		}
	case wantMeta:
		answers = []ResourceRecord{{
			Name:   DNSSDMetaQueryDomain,
			Type:   TypePTR,
			Class:  ClassIN,
			TTL:    DefaultTTLSeconds,
			Target: ServiceDomain,
		}}
	}

	// Always send a direct unicast UDP reply to raddr (echoing msg.ID for RFC 6762 §6.7).
	if raddr != nil && raddr.Port > 0 && raddr.IP != nil && !raddr.IP.IsMulticast() && !raddr.IP.IsUnspecified() {
		if unicastPkt, err := EncodeResponse(msg.ID, answers, additionals); err == nil {
			s.sendMu.Lock()
			_, _ = conn.WriteToUDP(unicastPkt, raddr)
			s.sendMu.Unlock()
		}
	}

	// Also send a multicast reply (ID=0) when QU bit was not set and destination is multicast.
	if !allQU && s.isMulticast {
		if mcastPkt, err := EncodeResponse(0, answers, additionals); err == nil {
			s.transmitPacket(conn, mcastPkt, lanIfaces)
		}
	}
}

// sendAnnouncement transmits a full unsolicited mDNS announcement across lanIfaces,
// ordering each outgoing interface's own LAN IPv4 first in its A records.
func (s *Service) sendAnnouncement(conn *net.UDPConn, ad Advertisement, lanIfaces []LANInterface) {
	if conn == nil || len(lanIfaces) == 0 {
		return
	}
	if !s.isMulticast {
		ips := make([]net.IP, 0, len(lanIfaces))
		for _, lif := range lanIfaces {
			ips = append(ips, lif.IP)
		}
		recs, err := BuildAnnouncementRecords(ad, ips, DefaultTTLSeconds)
		if err != nil {
			return
		}
		pkt, err := EncodeResponse(0, recs, nil)
		if err != nil {
			return
		}
		s.transmitPacket(conn, pkt, lanIfaces)
		return
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()
	for _, lif := range lanIfaces {
		orderedIPs := orderIPsForPeer(lanIfaces, lif.IP)
		recs, err := BuildAnnouncementRecords(ad, orderedIPs, DefaultTTLSeconds)
		if err != nil {
			continue
		}
		pkt, err := EncodeResponse(0, recs, nil)
		if err != nil {
			continue
		}
		var ip4 [4]byte
		copy(ip4[:], lif.IP.To4())
		_ = setMulticastInterface(conn, ip4)
		_, _ = conn.WriteToUDP(pkt, s.mcastAddr)
	}
}

// buildGoodbyePacket encodes a TTL=0 goodbye packet for ad.
func (s *Service) buildGoodbyePacket(ad Advertisement) []byte {
	recs, err := BuildAnnouncementRecords(ad, nil, 0)
	if err != nil {
		return nil
	}
	pkt, err := EncodeResponse(0, recs, nil)
	if err != nil {
		return nil
	}
	return pkt
}

// transmitPacket sends pkt to the configured multicast or unicast destination across lanIfaces.
func (s *Service) transmitPacket(conn *net.UDPConn, pkt []byte, lanIfaces []LANInterface) {
	if conn == nil || len(pkt) == 0 {
		return
	}
	s.sendMu.Lock()
	defer s.sendMu.Unlock()

	if !s.isMulticast {
		_, _ = conn.WriteToUDP(pkt, s.mcastAddr)
		return
	}
	for _, lif := range lanIfaces {
		var ip4 [4]byte
		copy(ip4[:], lif.IP.To4())
		_ = setMulticastInterface(conn, ip4)
		_, _ = conn.WriteToUDP(pkt, s.mcastAddr)
	}
}

// ingestResponse parses a DNS/mDNS response message, applying TTL=0 goodbye evictions
// and updating the in-memory LAN peer cache with proxy-clean validated peers.
func (s *Service) ingestResponse(msg Message, srcIP net.IP, localIfaces []LANInterface) ([]Peer, bool) {
	recs := msg.AllRecords()
	if len(recs) == 0 {
		return nil, false
	}

	type instanceAcc struct {
		instance  string
		ptrTTL    uint32
		hasPTR    bool
		srv       *ResourceRecord
		txt       *ResourceRecord
		goodbye   bool
		minPosTTL uint32
	}

	byInst := map[string]*instanceAcc{}
	getInst := func(raw string) *instanceAcc {
		norm := normalizeDNSName(raw)
		if !strings.HasSuffix(norm, "."+ServiceDomain) {
			return nil
		}
		acc, ok := byInst[norm]
		if !ok {
			acc = &instanceAcc{instance: norm}
			byInst[norm] = acc
		}
		return acc
	}

	// Collect A records by normalized hostname, distinguishing missing vs invalid-only A records.
	rawAByHost := map[string][]net.IP{}
	for _, rr := range recs {
		if (rr.Class & 0x7fff) != ClassIN {
			continue
		}
		name := normalizeDNSName(rr.Name)
		switch rr.Type {
		case TypePTR:
			if name != ServiceDomain {
				continue
			}
			if acc := getInst(rr.Target); acc != nil {
				acc.hasPTR = true
				acc.ptrTTL = rr.TTL
				if rr.TTL == 0 {
					acc.goodbye = true
				} else if acc.minPosTTL == 0 || rr.TTL < acc.minPosTTL {
					acc.minPosTTL = rr.TTL
				}
			}
		case TypeSRV:
			if acc := getInst(name); acc != nil {
				cp := rr
				acc.srv = &cp
				if rr.TTL == 0 {
					acc.goodbye = true
				} else if acc.minPosTTL == 0 || rr.TTL < acc.minPosTTL {
					acc.minPosTTL = rr.TTL
				}
			}
		case TypeTXT:
			if acc := getInst(name); acc != nil {
				cp := rr
				acc.txt = &cp
				if rr.TTL == 0 {
					acc.goodbye = true
				} else if acc.minPosTTL == 0 || rr.TTL < acc.minPosTTL {
					acc.minPosTTL = rr.TTL
				}
			}
		case TypeA:
			if rr.TTL > 0 && rr.IPv4 != nil {
				rawAByHost[name] = append(rawAByHost[name], rr.IPv4)
			}
		}
	}

	if len(byInst) == 0 {
		return nil, false
	}

	selfID := s.selfNodeID()
	now := s.now()
	var updated []Peer
	changed := false

	s.cacheMu.Lock()
	for instName, acc := range byInst {
		if acc.goodbye {
			for k, existing := range s.peers {
				if strings.EqualFold(existing.Instance, instName) {
					delete(s.peers, k)
					changed = true
				}
			}
			if acc.txt != nil {
				if parsed, ok := parseTXTRecords(acc.txt.TXT); ok {
					k := peerCacheKey(parsed.Service, parsed.NodeID)
					if _, exists := s.peers[k]; exists {
						delete(s.peers, k)
						changed = true
					}
				}
			}
			continue
		}
		if acc.srv == nil || acc.txt == nil || acc.srv.Port == 0 {
			continue
		}
		parsed, ok := parseTXTRecords(acc.txt.TXT)
		if !ok {
			continue
		}
		// Cross-check instance NodeID if instance follows "<svc>-<16hex>._mygo._tcp.local."
		if _, instID, hasInstID := ParseInstanceName(instName); hasInstID && instID != parsed.NodeID {
			continue
		}
		if !selfID.IsZero() && parsed.NodeID == selfID {
			continue
		}

		targetName := normalizeDNSName(acc.srv.Target)
		rawIPs := rawAByHost[targetName]
		selectedIPs := selectPeerIPs(rawIPs, srcIP, localIfaces, s.cfg.AllowLoopback)
		if len(selectedIPs) == 0 {
			continue
		}

		ttlSec := acc.minPosTTL
		if ttlSec == 0 {
			ttlSec = DefaultTTLSeconds
		}
		ttlDur := time.Duration(ttlSec) * time.Second
		if s.cacheTTL > 0 && ttlDur > s.cacheTTL {
			ttlDur = s.cacheTTL
		}

		ipv4Strs := make([]string, len(selectedIPs))
		for i, ip := range selectedIPs {
			ipv4Strs[i] = ip.String()
		}
		host := ipv4Strs[0]
		peer := Peer{
			NodeID:      parsed.NodeID,
			Service:     parsed.Service,
			AppID:       parsed.AppID,
			DisplayName: parsed.DisplayName,
			Platform:    parsed.Platform,
			Host:        host,
			IPv4s:       ipv4Strs,
			Port:        acc.srv.Port,
			Addr:        net.JoinHostPort(host, strconv.Itoa(int(acc.srv.Port))),
			TargetHost:  targetName,
			Instance:    instName,
			Meta:        cloneStringMap(parsed.Meta),
			TTLSeconds:  ttlSec,
			SeenAt:      now,
			ExpiresAt:   now.Add(ttlDur),
		}

		key := peerCacheKey(peer.Service, peer.NodeID)
		prev, existed := s.peers[key]
		s.peers[key] = peer
		if !existed || !peersEqualSemantically(prev, peer) {
			changed = true
		}
		updated = append(updated, clonePeer(peer))
	}
	s.cacheMu.Unlock()

	return updated, changed
}

// selectPeerIPs chooses valid LAN IPv4 addresses for a discovered peer.
// If A records were provided, ONLY valid LAN A records are considered (rejecting peers
// advertising solely Fake-IP / CGNAT / sentinel / loopback addresses), ordered to prefer
// the A record matching raddr.IP or its subnet. If A records were missing completely,
// falls back to srcIP when srcIP itself is a valid LAN IPv4.
func selectPeerIPs(rawAs []net.IP, srcIP net.IP, localIfaces []LANInterface, allowLoopback bool) []net.IP {
	if len(rawAs) == 0 {
		if v4 := srcIP.To4(); v4 != nil && IsValidLANIPv4(v4, allowLoopback) {
			cp := make(net.IP, 4)
			copy(cp, v4)
			return []net.IP{cp}
		}
		return nil
	}

	seen := map[string]bool{}
	var valid []net.IP
	for _, raw := range rawAs {
		v4 := raw.To4()
		if v4 == nil || !IsValidLANIPv4(v4, allowLoopback) {
			continue
		}
		k := v4.String()
		if seen[k] {
			continue
		}
		seen[k] = true
		cp := make(net.IP, 4)
		copy(cp, v4)
		valid = append(valid, cp)
	}
	if len(valid) == 0 {
		return nil
	}
	srcV4 := srcIP.To4()
	if srcV4 == nil {
		return valid
	}
	sort.SliceStable(valid, func(i, j int) bool {
		ri := ipAffinityRank(valid[i], srcV4, localIfaces)
		rj := ipAffinityRank(valid[j], srcV4, localIfaces)
		return ri < rj
	})
	return valid
}

// ipAffinityRank ranks candidate peer IPv4s relative to packet source IP srcV4:
// 0 = exact match to srcV4, 1 = same local interface subnet as srcV4,
// 2 = same /24 prefix as srcV4, 3 = other valid LAN IPv4.
func ipAffinityRank(cand, srcV4 net.IP, localIfaces []LANInterface) int {
	if cand.Equal(srcV4) {
		return 0
	}
	for _, lif := range localIfaces {
		if len(lif.Mask) == 4 && len(lif.IP) == 4 {
			netMask := net.IPNet{IP: lif.IP.Mask(lif.Mask), Mask: lif.Mask}
			if netMask.Contains(srcV4) && netMask.Contains(cand) {
				return 1
			}
		}
	}
	if cand[0] == srcV4[0] && cand[1] == srcV4[1] && cand[2] == srcV4[2] {
		return 2
	}
	return 3
}

// orderIPsForPeer orders our local LAN interface IPv4s with the subnet matching peerIP first.
func orderIPsForPeer(lanIfaces []LANInterface, peerIP net.IP) []net.IP {
	if len(lanIfaces) == 0 {
		return nil
	}
	ips := make([]net.IP, 0, len(lanIfaces))
	for _, lif := range lanIfaces {
		if v4 := lif.IP.To4(); v4 != nil {
			cp := make(net.IP, 4)
			copy(cp, v4)
			ips = append(ips, cp)
		}
	}
	peerV4 := peerIP.To4()
	if peerV4 == nil || len(ips) <= 1 {
		return ips
	}
	sort.SliceStable(ips, func(i, j int) bool {
		return ipAffinityRank(ips[i], peerV4, lanIfaces) < ipAffinityRank(ips[j], peerV4, lanIfaces)
	})
	return ips
}

// lanInterfaces returns currently active proxy-clean LAN interfaces.
func (s *Service) lanInterfaces() []LANInterface {
	if s.cfg.InterfaceSnapshots != nil {
		snaps, err := s.cfg.InterfaceSnapshots()
		if err != nil {
			return nil
		}
		return FilterLANInterfaces(snaps, s.cfg.AllowLoopback)
	}
	// When running in loopback-only unicast test mode without explicit snapshot override,
	// stay strictly on 127.0.0.1/8 so tests never emit packets onto physical LAN NICs.
	if s.cfg.AllowLoopback && !s.isMulticast && s.mcastAddr.IP.IsLoopback() {
		return []LANInterface{{
			Name: "lo",
			IP:   net.IPv4(127, 0, 0, 1).To4(),
			Mask: net.CIDRMask(8, 32),
		}}
	}
	snaps, err := netaddr.InterfaceSnapshots()
	if err != nil {
		return nil
	}
	return FilterLANInterfaces(snaps, s.cfg.AllowLoopback)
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

// targetServiceMatches reports whether svc matches QueryOptions service constraints.
func (s *Service) targetServiceMatches(svc string, opts QueryOptions) bool {
	if opts.ServiceMatcher != nil {
		return opts.ServiceMatcher(svc)
	}
	if strings.TrimSpace(opts.ServiceFilter) == "" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(svc), strings.TrimSpace(opts.ServiceFilter))
}

// notifyPeerChange invokes Config.OnPeerChange outside locks with a fresh peer snapshot.
func (s *Service) notifyPeerChange() {
	if s.cfg.OnPeerChange == nil {
		return
	}
	s.cfg.OnPeerChange(s.Peers(""))
}

func peerCacheKey(service string, id nodeid.NodeID) string {
	return strings.ToLower(strings.TrimSpace(service)) + "|" + id.Hex()
}

func peersEqualSemantically(a, b Peer) bool {
	if a.NodeID != b.NodeID || a.Service != b.Service || a.AppID != b.AppID ||
		a.DisplayName != b.DisplayName || a.Platform != b.Platform ||
		a.Host != b.Host || a.Port != b.Port || len(a.IPv4s) != len(b.IPv4s) ||
		len(a.Meta) != len(b.Meta) {
		return false
	}
	for i := range a.IPv4s {
		if a.IPv4s[i] != b.IPv4s[i] {
			return false
		}
	}
	for k, v := range a.Meta {
		if b.Meta[k] != v {
			return false
		}
	}
	return true
}

func sortPeers(peers []Peer) {
	sort.SliceStable(peers, func(i, j int) bool {
		a, b := peers[i], peers[j]
		aName := strings.ToLower(firstNonEmptyStr(a.DisplayName, a.Service, a.NodeID.Hex()))
		bName := strings.ToLower(firstNonEmptyStr(b.DisplayName, b.Service, b.NodeID.Hex()))
		if aName != bName {
			return aName < bName
		}
		if a.Service != b.Service {
			return a.Service < b.Service
		}
		return a.NodeID.Hex() < b.NodeID.Hex()
	})
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func cloneAdvertisement(ad Advertisement) Advertisement {
	cp := ad
	cp.Meta = cloneStringMap(ad.Meta)
	return cp
}

func clonePeer(p Peer) Peer {
	cp := p
	if len(p.IPv4s) > 0 {
		cp.IPv4s = append([]string(nil), p.IPv4s...)
	}
	cp.Meta = cloneStringMap(p.Meta)
	return cp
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
