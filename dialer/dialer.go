// Package dialer provides an overlay-aware TCP and UDP dialer that blocks proxy
// Fake-IPs (198.18.0.0/15), falls back to direct MagicDNS / Hub DNS resolution,
// and transparently tunnels TCP (SOCKS5 CONNECT) and UDP (SOCKS5 UDP ASSOCIATE,
// both standard UDP relay and portless stream-framed UDP over Unix socket /
// Android Os.socketpair).
package dialer

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

var (
	// ErrFakeIPBlocked reports that a target IP or DNS result fell exclusively
	// inside proxy Fake-IP space (198.18.0.0/15).
	ErrFakeIPBlocked = errors.New("dialer: address blocked as proxy Fake-IP (198.18.0.0/15)")
	// ErrNoProxy reports that proxied dialing was requested without any configured proxy opener.
	ErrNoProxy = errors.New("dialer: no SOCKS5 proxy configured")
	// ErrUDPNotSupported reports that the SOCKS5 proxy rejected UDP ASSOCIATE.
	ErrUDPNotSupported = errors.New("dialer: SOCKS5 proxy does not support UDP ASSOCIATE")
)

// ProxyConnOpener opens one raw transport stream to a SOCKS5 endpoint (for
// example a loopback TCP connection to 127.0.0.1:10808 or bridge.Client.OpenSOCKS5
// over a Unix socket / Android Binder Os.socketpair).
type ProxyConnOpener func(ctx context.Context) (net.Conn, error)

// Config configures an overlay-aware Dialer.
type Config struct {
	Base             *net.Dialer
	Bridge           *bridge.Client
	ProxyAddr        string
	OpenProxyConn    ProxyConnOpener
	HubDNSAddr       string
	TailscaleDNSAddr string
	EasyTierDNSAddr  string
	SystemLookupIP   func(ctx context.Context, host string) ([]net.IP, error)
	ForceProxy       bool
	ShouldProxy      func(host string) bool
}

// Dialer connects to direct LAN/WAN targets and overlay virtual targets while
// defending against Fake-IP hijacks and transparently choosing direct vs SOCKS5.
type Dialer struct {
	base           *net.Dialer
	bridgeClient   *bridge.Client
	proxyAddr      string
	openProxyConn  ProxyConnOpener
	hubDNSAddr     string
	tsDNSAddr      string
	etDNSAddr      string
	systemLookupIP func(ctx context.Context, host string) ([]net.IP, error)
	forceProxy     bool
	shouldProxy    func(host string) bool

	statusMu     sync.Mutex
	cachedStatus *bridge.Status
	cachedAt     time.Time
}

// New constructs an overlay-aware Dialer with sensible defaults.
func New(cfg Config) *Dialer {
	base := cfg.Base
	if base == nil {
		base = &net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	}
	tsDNS := strings.TrimSpace(cfg.TailscaleDNSAddr)
	if tsDNS == "" {
		tsDNS = netaddr.TailscaleQuad100Addr
	}
	etDNS := strings.TrimSpace(cfg.EasyTierDNSAddr)
	if etDNS == "" {
		etDNS = netaddr.EasyTierMagicDNSAddr
	}
	lookup := cfg.SystemLookupIP
	if lookup == nil {
		lookup = defaultLookupIP
	}
	return &Dialer{
		base:           base,
		bridgeClient:   cfg.Bridge,
		proxyAddr:      strings.TrimSpace(cfg.ProxyAddr),
		openProxyConn:  cfg.OpenProxyConn,
		hubDNSAddr:     strings.TrimSpace(cfg.HubDNSAddr),
		tsDNSAddr:      tsDNS,
		etDNSAddr:      etDNS,
		systemLookupIP: lookup,
		forceProxy:     cfg.ForceProxy,
		shouldProxy:    cfg.ShouldProxy,
	}
}

// TCPProxyOpener returns a ProxyConnOpener that dials a local SOCKS5 TCP endpoint.
func TCPProxyOpener(proxyAddr string, base *net.Dialer) ProxyConnOpener {
	if base == nil {
		base = &net.Dialer{Timeout: 8 * time.Second, KeepAlive: 30 * time.Second}
	}
	return func(ctx context.Context) (net.Conn, error) {
		return base.DialContext(ctx, "tcp", proxyAddr)
	}
}

// DialContext connects to addr over TCP or UDP, blocking proxy Fake-IPs,
// applying direct MagicDNS / Hub DNS fallback, and tunneling over SOCKS5
// (TCP CONNECT or UDP ASSOCIATE) whenever proxy routing applies.
// Inputs: ctx, network ("tcp"/"tcp4"/"tcp6"/"udp"/"udp4"/"udp6"), and host:port addr.
// Returns: a connected net.Conn (*SOCKS5UDPConn for proxied UDP), or an error.
func (d *Dialer) DialContext(ctx context.Context, network, addr string) (net.Conn, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	portNum, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || portNum == 0 {
		return nil, fmt.Errorf("dialer: invalid port %q", portStr)
	}
	port := uint16(portNum)

	if ip := net.ParseIP(host); ip != nil && netaddr.IsFakeIP(ip) {
		return nil, fmt.Errorf("%w: %s", ErrFakeIPBlocked, host)
	}

	opener, hubDNS, proxyActive := d.resolveProxyAndDNS(ctx, host)
	switch network {
	case "tcp", "tcp4", "tcp6":
		if proxyActive {
			if opener == nil {
				return nil, ErrNoProxy
			}
			return DialSOCKS5TCP(ctx, opener, host, port)
		}
		return d.dialDirect(ctx, network, host, portStr, hubDNS)

	case "udp", "udp4", "udp6":
		if proxyActive {
			if opener == nil {
				return nil, ErrNoProxy
			}
			var target netip.AddrPort
			if ip, err := netip.ParseAddr(host); err == nil {
				target = netip.AddrPortFrom(ip.Unmap(), port)
			} else if ips, err := d.resolveRealIPs(ctx, host, hubDNS); err == nil && len(ips) > 0 {
				if a, ok := netip.AddrFromSlice(ips[0]); ok {
					target = netip.AddrPortFrom(a.Unmap(), port)
				}
			}
			conn, err := DialSOCKS5UDP(ctx, opener, target)
			if err != nil {
				return nil, err
			}
			if !target.IsValid() {
				conn.setDefaultHost(host, port)
			}
			return conn, nil
		}
		return d.dialDirect(ctx, network, host, portStr, hubDNS)

	default:
		return nil, fmt.Errorf("dialer: unsupported network %q", network)
	}
}

// DialUDP opens a UDP net.PacketConn and resolved destination net.Addr for target,
// transparently returning *SOCKS5UDPConn when overlay SOCKS5 proxying is active.
func (d *Dialer) DialUDP(ctx context.Context, target string) (net.PacketConn, net.Addr, error) {
	host, portStr, err := net.SplitHostPort(target)
	if err != nil {
		return nil, nil, err
	}
	portNum, err := strconv.ParseUint(portStr, 10, 16)
	if err != nil || portNum == 0 {
		return nil, nil, fmt.Errorf("dialer: invalid port %q", portStr)
	}
	port := uint16(portNum)
	if ip := net.ParseIP(host); ip != nil && netaddr.IsFakeIP(ip) {
		return nil, nil, fmt.Errorf("%w: %s", ErrFakeIPBlocked, host)
	}

	opener, hubDNS, proxyActive := d.resolveProxyAndDNS(ctx, host)
	if proxyActive {
		if opener == nil {
			return nil, nil, ErrNoProxy
		}
		var dst netip.AddrPort
		if ip, err := netip.ParseAddr(host); err == nil {
			dst = netip.AddrPortFrom(ip.Unmap(), port)
		} else if ips, err := d.resolveRealIPs(ctx, host, hubDNS); err == nil && len(ips) > 0 {
			if a, ok := netip.AddrFromSlice(ips[0]); ok {
				dst = netip.AddrPortFrom(a.Unmap(), port)
			}
		}
		sc, err := DialSOCKS5UDP(ctx, opener, dst)
		if err != nil {
			return nil, nil, err
		}
		if dst.IsValid() {
			return sc, net.UDPAddrFromAddrPort(dst), nil
		}
		sc.setDefaultHost(host, port)
		return sc, hostPortAddr{network: "udp", host: host, port: port}, nil
	}

	ips, err := d.resolveRealIPs(ctx, host, hubDNS)
	if err != nil {
		return nil, nil, err
	}
	dst := &net.UDPAddr{IP: ips[0], Port: int(port)}
	pc, err := net.ListenPacket("udp", ":0")
	if err != nil {
		return nil, nil, err
	}
	return pc, dst, nil
}

// dialDirect resolves host with Fake-IP filtering and MagicDNS/Hub-DNS fallback,
// then dials the first reachable real IP via d.base.
func (d *Dialer) dialDirect(ctx context.Context, network, host, portStr, hubDNS string) (net.Conn, error) {
	if ip := net.ParseIP(host); ip != nil {
		if netaddr.IsFakeIP(ip) {
			return nil, fmt.Errorf("%w: %s", ErrFakeIPBlocked, host)
		}
		return d.base.DialContext(ctx, network, net.JoinHostPort(ip.String(), portStr))
	}
	ips, err := d.resolveRealIPs(ctx, host, hubDNS)
	if err != nil {
		return nil, err
	}
	var lastErr error
	for _, ip := range ips {
		conn, derr := d.base.DialContext(ctx, network, net.JoinHostPort(ip.String(), portStr))
		if derr == nil {
			return conn, nil
		}
		lastErr = derr
	}
	return nil, lastErr
}

// resolveRealIPs resolves host via the system resolver, stripping Fake-IPs and
// falling back to direct Hub DNS / Tailscale Quad100 / EasyTier MagicDNS.
func (d *Dialer) resolveRealIPs(ctx context.Context, host, hubDNS string) ([]net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		if netaddr.IsFakeIP(ip) {
			return nil, fmt.Errorf("%w: %s", ErrFakeIPBlocked, host)
		}
		return []net.IP{ip}, nil
	}
	var realIPs []net.IP
	sawFake := false
	sysIPs, sysErr := d.systemLookupIP(ctx, host)
	for _, ip := range sysIPs {
		if netaddr.IsFakeIP(ip) {
			sawFake = true
			continue
		}
		if !netaddr.IsInvalidProxyOrReservedIP(ip) {
			realIPs = append(realIPs, ip)
		}
	}
	if len(realIPs) == 0 {
		lh := strings.ToLower(strings.TrimSuffix(host, "."))
		if hubDNS != "" && (strings.HasSuffix(lh, ".mygo.internal") || strings.HasSuffix(lh, ".et.net") || strings.HasSuffix(lh, ".ts.net")) {
			if ips, err := netaddr.LookupHostAt(ctx, hubDNS, lh); err == nil {
				realIPs = append(realIPs, ips...)
			}
		}
		if len(realIPs) == 0 {
			switch {
			case strings.HasSuffix(lh, ".ts.net"):
				if ips, err := netaddr.LookupHostAt(ctx, d.tsDNSAddr, lh); err == nil {
					realIPs = append(realIPs, ips...)
				}
			case strings.HasSuffix(lh, ".et.net"):
				if ips, err := netaddr.LookupHostAt(ctx, d.etDNSAddr, lh); err == nil {
					realIPs = append(realIPs, ips...)
				}
			}
		}
	}
	if len(realIPs) == 0 {
		if sawFake {
			return nil, fmt.Errorf("%w: %s", ErrFakeIPBlocked, host)
		}
		if sysErr != nil {
			return nil, sysErr
		}
		return nil, fmt.Errorf("dialer: cannot resolve host %s", host)
	}
	return realIPs, nil
}

// resolveProxyAndDNS selects the active ProxyConnOpener, Hub DNS address, and
// whether host should traverse the SOCKS5 proxy.
func (d *Dialer) resolveProxyAndDNS(ctx context.Context, host string) (ProxyConnOpener, string, bool) {
	hubDNS := d.hubDNSAddr
	opener := d.openProxyConn
	if opener == nil && d.proxyAddr != "" {
		opener = TCPProxyOpener(d.proxyAddr, d.base)
	}

	var st *bridge.Status
	if d.bridgeClient != nil {
		st = d.peekBridgeStatus(ctx)
		if st != nil {
			if hubDNS == "" && st.DNSAddr != "" {
				hubDNS = st.DNSAddr
			}
			if opener == nil {
				if st.Dataplane == bridge.DataplaneUserspaceSOCKS5 || st.Dataplane == bridge.DataplaneAndroidUserspace {
					opener = d.bridgeClient.OpenSOCKS5
				} else if st.Socks5Addr != "" {
					opener = TCPProxyOpener(st.Socks5Addr, d.base)
				}
			}
		}
	}

	if d.forceProxy {
		return opener, hubDNS, true
	}
	if opener == nil {
		return nil, hubDNS, false
	}
	if d.shouldProxy != nil {
		return opener, hubDNS, d.shouldProxy(host)
	}
	if st != nil && (st.Dataplane == bridge.DataplaneUserspaceSOCKS5 || st.Dataplane == bridge.DataplaneAndroidUserspace) {
		if isOverlayTarget(host, st) {
			return opener, hubDNS, true
		}
	}
	return opener, hubDNS, isDefaultOverlayHost(host)
}

// peekBridgeStatus returns a briefly cached bridge.Status (5s TTL) without blocking long.
func (d *Dialer) peekBridgeStatus(ctx context.Context) *bridge.Status {
	d.statusMu.Lock()
	if d.cachedStatus != nil && time.Since(d.cachedAt) < 5*time.Second {
		cp := *d.cachedStatus
		d.statusMu.Unlock()
		return &cp
	}
	d.statusMu.Unlock()

	sctx, cancel := context.WithTimeout(ctx, 400*time.Millisecond)
	defer cancel()
	st, err := d.bridgeClient.Status(sctx)
	if err != nil {
		return nil
	}
	d.statusMu.Lock()
	cp := st
	d.cachedStatus = &cp
	d.cachedAt = time.Now()
	d.statusMu.Unlock()
	return &st
}

// isDefaultOverlayHost reports whether host is an overlay FQDN or CGNAT IP.
func isDefaultOverlayHost(host string) bool {
	lh := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	if strings.HasSuffix(lh, ".mygo.internal") || strings.HasSuffix(lh, ".ts.net") || strings.HasSuffix(lh, ".et.net") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && netaddr.IsCGNATIP(ip) {
		return true
	}
	return false
}

// isOverlayTarget reports whether host targets an overlay network hosted by st.
func isOverlayTarget(host string, st *bridge.Status) bool {
	if isDefaultOverlayHost(host) {
		return true
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return false
	}
	// When the hub runs in userspace mode, private/ULA targets matching a
	// connected overlay subnet's prefix (e.g. 10.126.126.x) should traverse SOCKS5.
	v4 := ip.To4()
	if v4 != nil && st != nil {
		for _, n := range st.Networks {
			if !n.Connected || n.SelfIPv4 == "" {
				continue
			}
			selfIP := net.ParseIP(n.SelfIPv4).To4()
			if selfIP != nil && selfIP[0] == v4[0] && selfIP[1] == v4[1] && selfIP[2] == v4[2] {
				return true
			}
		}
	}
	return false
}

// defaultLookupIP performs a standard OS DNS lookup.
func defaultLookupIP(ctx context.Context, host string) ([]net.IP, error) {
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	out := make([]net.IP, 0, len(addrs))
	for _, a := range addrs {
		if a.IP != nil {
			out = append(out, a.IP)
		}
	}
	return out, nil
}

// DialSOCKS5TCP opens a SOCKS5 stream via open and executes RFC 1928 NO-AUTH +
// CMD=CONNECT (0x01) to host:port.
// Inputs: ctx, proxy stream opener, destination host (IP or domain), and port.
// Returns: the connected tunneled net.Conn, or an error.
func DialSOCKS5TCP(ctx context.Context, open ProxyConnOpener, host string, port uint16) (net.Conn, error) {
	if open == nil {
		return nil, ErrNoProxy
	}
	conn, err := open(ctx)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	if err := socks5Handshake(conn); err != nil {
		_ = conn.Close()
		return nil, err
	}
	if _, err := socks5Request(conn, 0x01, host, port); err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

// SOCKS5UDPConn wraps a SOCKS5 UDP ASSOCIATE session (RFC 1928 CMD=0x03) as
// both net.Conn and net.PacketConn. It supports:
//   - Standard RFC 1928 UDP relays (when BND.PORT != 0), AND
//   - Portless in-band stream-framed RFC 1928 UDP datagrams (when the server
//     replies BND.ADDR=0.0.0.0 and BND.PORT=0 on a hijacked Unix/socketpair stream).
type SOCKS5UDPConn struct {
	ctrl        net.Conn
	udp         *net.UDPConn
	relay       *net.UDPAddr
	streamMode  bool
	defaultDst  netip.AddrPort
	defaultHost string
	defaultPort uint16
	readMu      sync.Mutex
	writeMu     sync.Mutex
	once        sync.Once
}

// DialSOCKS5UDP opens a SOCKS5 UDP ASSOCIATE session via open.
// Inputs: ctx, proxy stream opener, and optional defaultTarget for Read/Write.
// Returns: a *SOCKS5UDPConn implementing net.Conn and net.PacketConn.
func DialSOCKS5UDP(ctx context.Context, open ProxyConnOpener, defaultTarget netip.AddrPort) (*SOCKS5UDPConn, error) {
	if open == nil {
		return nil, ErrNoProxy
	}
	ctrl, err := open(ctx)
	if err != nil {
		return nil, err
	}
	stop := context.AfterFunc(ctx, func() { _ = ctrl.Close() })
	defer stop()
	if dl, ok := ctx.Deadline(); ok {
		_ = ctrl.SetDeadline(dl)
	}
	if err := socks5Handshake(ctrl); err != nil {
		_ = ctrl.Close()
		return nil, err
	}
	bnd, err := socks5Request(ctrl, 0x03, "0.0.0.0", 0)
	if err != nil {
		_ = ctrl.Close()
		return nil, err
	}
	_ = ctrl.SetDeadline(time.Time{})

	// Portless stream-framed UDP mode (zero localhost ports, used over Unix socket / Android socketpair).
	if bnd.Port() == 0 && (!bnd.Addr().IsValid() || bnd.Addr().IsUnspecified()) {
		return &SOCKS5UDPConn{
			ctrl:       ctrl,
			streamMode: true,
			defaultDst: defaultTarget,
		}, nil
	}

	relayIP := bnd.Addr()
	if !relayIP.IsValid() || relayIP.IsUnspecified() {
		if ta, ok := ctrl.RemoteAddr().(*net.TCPAddr); ok {
			if a, ok := netip.AddrFromSlice(ta.IP); ok {
				relayIP = a.Unmap()
			}
		}
		if !relayIP.IsValid() {
			relayIP = netip.AddrFrom4([4]byte{127, 0, 0, 1})
		}
	}
	relayAddr := net.UDPAddrFromAddrPort(netip.AddrPortFrom(relayIP, bnd.Port()))
	laddr := &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0}
	if relayIP.Is6() {
		laddr = &net.UDPAddr{IP: net.IPv6loopback, Port: 0}
	}
	udp, err := net.ListenUDP("udp", laddr)
	if err != nil {
		_ = ctrl.Close()
		return nil, err
	}
	c := &SOCKS5UDPConn{
		ctrl:       ctrl,
		udp:        udp,
		relay:      relayAddr,
		defaultDst: defaultTarget,
	}
	// RFC 1928: closing the TCP control connection tears down the UDP association.
	go func() {
		var tmp [1]byte
		_, _ = ctrl.Read(tmp[:])
		_ = c.Close()
	}()
	return c, nil
}

// StreamMode reports whether this UDP association uses portless in-band stream framing.
func (c *SOCKS5UDPConn) StreamMode() bool { return c.streamMode }

// setDefaultHost records a domain-based default target when no IP was pre-resolved.
func (c *SOCKS5UDPConn) setDefaultHost(host string, port uint16) {
	c.defaultHost = host
	c.defaultPort = port
}

// WriteToAddr sends payload to an IP:port destination through the SOCKS5 UDP relay.
func (c *SOCKS5UDPConn) WriteToAddr(payload []byte, dst netip.AddrPort) (int, error) {
	frame, err := EncodeSOCKS5UDPFrame(dst.Addr(), "", dst.Port(), payload)
	if err != nil {
		return 0, err
	}
	return c.writeFrame(frame, len(payload))
}

// WriteToHost sends payload to a domain:port destination through the SOCKS5 UDP relay.
func (c *SOCKS5UDPConn) WriteToHost(payload []byte, host string, port uint16) (int, error) {
	var ip netip.Addr
	if parsed, err := netip.ParseAddr(host); err == nil {
		ip = parsed.Unmap()
		host = ""
	}
	frame, err := EncodeSOCKS5UDPFrame(ip, host, port, payload)
	if err != nil {
		return 0, err
	}
	return c.writeFrame(frame, len(payload))
}

// writeFrame dispatches one encoded RFC 1928 UDP frame over UDP relay or stream mode.
func (c *SOCKS5UDPConn) writeFrame(frame []byte, payloadLen int) (int, error) {
	if c.streamMode {
		c.writeMu.Lock()
		err := WriteStreamUDPFrame(c.ctrl, frame)
		c.writeMu.Unlock()
		if err != nil {
			return 0, err
		}
		return payloadLen, nil
	}
	if _, err := c.udp.WriteToUDP(frame, c.relay); err != nil {
		return 0, err
	}
	return payloadLen, nil
}

// ReadFromAddr receives one UDP datagram and its sender IP:port from the SOCKS5 relay.
func (c *SOCKS5UDPConn) ReadFromAddr(buf []byte) (int, netip.AddrPort, error) {
	var raw []byte
	var err error
	if c.streamMode {
		c.readMu.Lock()
		raw, err = ReadStreamUDPFrame(c.ctrl)
		c.readMu.Unlock()
		if err != nil {
			return 0, netip.AddrPort{}, err
		}
	} else {
		tmp := make([]byte, len(buf)+262)
		n, _, uerr := c.udp.ReadFromUDP(tmp)
		if uerr != nil {
			return 0, netip.AddrPort{}, uerr
		}
		raw = tmp[:n]
	}
	ip, _, port, payload, err := ParseSOCKS5UDPFrame(raw)
	if err != nil {
		return 0, netip.AddrPort{}, err
	}
	k := copy(buf, payload)
	return k, netip.AddrPortFrom(ip, port), nil
}

// Read receives one datagram payload into b (implements net.Conn).
func (c *SOCKS5UDPConn) Read(b []byte) (int, error) {
	n, _, err := c.ReadFromAddr(b)
	return n, err
}

// Write sends one datagram payload to the default destination (implements net.Conn).
func (c *SOCKS5UDPConn) Write(b []byte) (int, error) {
	if c.defaultDst.IsValid() {
		return c.WriteToAddr(b, c.defaultDst)
	}
	if c.defaultHost != "" && c.defaultPort > 0 {
		return c.WriteToHost(b, c.defaultHost, c.defaultPort)
	}
	return 0, errors.New("dialer: no default UDP destination")
}

// ReadFrom receives one datagram and its source net.Addr (implements net.PacketConn).
func (c *SOCKS5UDPConn) ReadFrom(p []byte) (int, net.Addr, error) {
	n, ap, err := c.ReadFromAddr(p)
	if err != nil {
		return 0, nil, err
	}
	return n, net.UDPAddrFromAddrPort(ap), nil
}

// WriteTo sends one datagram to addr (implements net.PacketConn).
func (c *SOCKS5UDPConn) WriteTo(p []byte, addr net.Addr) (int, error) {
	switch a := addr.(type) {
	case *net.UDPAddr:
		ip, ok := netip.AddrFromSlice(a.IP)
		if !ok {
			return 0, errors.New("dialer: invalid UDP destination IP")
		}
		return c.WriteToAddr(p, netip.AddrPortFrom(ip.Unmap(), uint16(a.Port)))
	case hostPortAddr:
		return c.WriteToHost(p, a.host, a.port)
	default:
		h, portStr, err := net.SplitHostPort(addr.String())
		if err != nil {
			return 0, err
		}
		pn, err := strconv.ParseUint(portStr, 10, 16)
		if err != nil {
			return 0, err
		}
		return c.WriteToHost(p, h, uint16(pn))
	}
}

// Close closes both the control connection and any local UDP relay socket.
func (c *SOCKS5UDPConn) Close() error {
	var err error
	c.once.Do(func() {
		if c.udp != nil {
			err = c.udp.Close()
		}
		if cerr := c.ctrl.Close(); err == nil {
			err = cerr
		}
	})
	return err
}

// LocalAddr returns the local socket address of the UDP relay or stream control channel.
func (c *SOCKS5UDPConn) LocalAddr() net.Addr {
	if c.udp != nil {
		return c.udp.LocalAddr()
	}
	return c.ctrl.LocalAddr()
}

// RemoteAddr returns the default remote destination address.
func (c *SOCKS5UDPConn) RemoteAddr() net.Addr {
	if c.defaultDst.IsValid() {
		return net.UDPAddrFromAddrPort(c.defaultDst)
	}
	return hostPortAddr{network: "udp", host: c.defaultHost, port: c.defaultPort}
}

// SetDeadline sets read and write deadlines on the underlying UDP or stream socket.
func (c *SOCKS5UDPConn) SetDeadline(t time.Time) error {
	if c.udp != nil {
		return c.udp.SetDeadline(t)
	}
	return c.ctrl.SetDeadline(t)
}

// SetReadDeadline sets the read deadline on the underlying UDP or stream socket.
func (c *SOCKS5UDPConn) SetReadDeadline(t time.Time) error {
	if c.udp != nil {
		return c.udp.SetReadDeadline(t)
	}
	return c.ctrl.SetReadDeadline(t)
}

// SetWriteDeadline sets the write deadline on the underlying UDP or stream socket.
func (c *SOCKS5UDPConn) SetWriteDeadline(t time.Time) error {
	if c.udp != nil {
		return c.udp.SetWriteDeadline(t)
	}
	return c.ctrl.SetWriteDeadline(t)
}

// EncodeSOCKS5UDPFrame encodes one RFC 1928 UDP datagram frame (RSV=0, FRAG=0, ATYP, ADDR, PORT, DATA).
func EncodeSOCKS5UDPFrame(ip netip.Addr, host string, port uint16, payload []byte) ([]byte, error) {
	out := make([]byte, 0, 10+len(host)+len(payload))
	out = append(out, 0x00, 0x00, 0x00)
	if ip.IsValid() {
		ip = ip.Unmap()
		if ip.Is4() {
			a4 := ip.As4()
			out = append(out, 0x01)
			out = append(out, a4[:]...)
		} else {
			a16 := ip.As16()
			out = append(out, 0x04)
			out = append(out, a16[:]...)
		}
	} else {
		if len(host) == 0 || len(host) > 255 {
			return nil, fmt.Errorf("dialer: invalid SOCKS5 UDP host %q", host)
		}
		out = append(out, 0x03, byte(len(host)))
		out = append(out, host...)
	}
	out = binary.BigEndian.AppendUint16(out, port)
	out = append(out, payload...)
	return out, nil
}

// ParseSOCKS5UDPFrame parses one RFC 1928 UDP datagram frame into IP/host, port, and payload.
func ParseSOCKS5UDPFrame(frame []byte) (netip.Addr, string, uint16, []byte, error) {
	if len(frame) < 7 {
		return netip.Addr{}, "", 0, nil, errors.New("dialer: short SOCKS5 UDP frame")
	}
	if frame[0] != 0 || frame[1] != 0 {
		return netip.Addr{}, "", 0, nil, errors.New("dialer: non-zero SOCKS5 UDP RSV")
	}
	if frame[2] != 0 {
		return netip.Addr{}, "", 0, nil, errors.New("dialer: fragmented SOCKS5 UDP datagrams unsupported")
	}
	off := 4
	var ip netip.Addr
	var host string
	switch frame[3] {
	case 0x01:
		if len(frame) < off+4+2 {
			return netip.Addr{}, "", 0, nil, errors.New("dialer: truncated IPv4 SOCKS5 UDP frame")
		}
		ip = netip.AddrFrom4([4]byte(frame[off : off+4]))
		off += 4
	case 0x04:
		if len(frame) < off+16+2 {
			return netip.Addr{}, "", 0, nil, errors.New("dialer: truncated IPv6 SOCKS5 UDP frame")
		}
		ip = netip.AddrFrom16([16]byte(frame[off : off+16]))
		off += 16
	case 0x03:
		if len(frame) < off+1 {
			return netip.Addr{}, "", 0, nil, errors.New("dialer: truncated domain SOCKS5 UDP frame")
		}
		dlen := int(frame[off])
		off++
		if len(frame) < off+dlen+2 {
			return netip.Addr{}, "", 0, nil, errors.New("dialer: truncated domain SOCKS5 UDP frame")
		}
		host = string(frame[off : off+dlen])
		off += dlen
	default:
		return netip.Addr{}, "", 0, nil, fmt.Errorf("dialer: unsupported SOCKS5 ATYP 0x%02x", frame[3])
	}
	port := binary.BigEndian.Uint16(frame[off : off+2])
	off += 2
	return ip, host, port, frame[off:], nil
}

// WriteStreamUDPFrame writes one uint16 big-endian length-prefixed RFC 1928 UDP
// frame onto a portless hijacked stream (used on Unix sockets / Android socketpair).
func WriteStreamUDPFrame(w io.Writer, frame []byte) error {
	if len(frame) == 0 || len(frame) > 65535 {
		return fmt.Errorf("dialer: invalid stream UDP frame length %d", len(frame))
	}
	var hdr [2]byte
	binary.BigEndian.PutUint16(hdr[:], uint16(len(frame)))
	buf := make([]byte, 2+len(frame))
	copy(buf[:2], hdr[:])
	copy(buf[2:], frame)
	_, err := w.Write(buf)
	return err
}

// ReadStreamUDPFrame reads one uint16 big-endian length-prefixed RFC 1928 UDP
// frame from a portless hijacked stream.
func ReadStreamUDPFrame(r io.Reader) ([]byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return nil, err
	}
	n := int(binary.BigEndian.Uint16(hdr[:]))
	if n == 0 {
		return nil, errors.New("dialer: zero-length stream UDP frame")
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, err
	}
	return buf, nil
}

// socks5Handshake performs RFC 1928 version 5 NO-AUTH negotiation.
func socks5Handshake(conn net.Conn) error {
	if _, err := conn.Write([]byte{0x05, 0x01, 0x00}); err != nil {
		return err
	}
	var resp [2]byte
	if _, err := io.ReadFull(conn, resp[:]); err != nil {
		return err
	}
	if resp[0] != 0x05 || resp[1] != 0x00 {
		return fmt.Errorf("dialer: socks5 auth rejected: %x", resp)
	}
	return nil
}

// socks5Request sends one RFC 1928 command and parses the bound reply address.
func socks5Request(conn net.Conn, cmd byte, host string, port uint16) (netip.AddrPort, error) {
	req := make([]byte, 0, 4+len(host)+3)
	req = append(req, 0x05, cmd, 0x00)
	if ip, err := netip.ParseAddr(host); err == nil {
		ip = ip.Unmap()
		if ip.Is4() {
			a4 := ip.As4()
			req = append(req, 0x01)
			req = append(req, a4[:]...)
		} else {
			a16 := ip.As16()
			req = append(req, 0x04)
			req = append(req, a16[:]...)
		}
	} else {
		if len(host) == 0 || len(host) > 255 {
			return netip.AddrPort{}, fmt.Errorf("dialer: invalid socks5 host %q", host)
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	req = binary.BigEndian.AppendUint16(req, port)
	if _, err := conn.Write(req); err != nil {
		return netip.AddrPort{}, err
	}
	var hdr [4]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return netip.AddrPort{}, err
	}
	if hdr[0] != 0x05 {
		return netip.AddrPort{}, fmt.Errorf("dialer: unexpected socks5 version %d", hdr[0])
	}
	if hdr[1] != 0x00 {
		if cmd == 0x03 && hdr[1] == 0x07 {
			return netip.AddrPort{}, ErrUDPNotSupported
		}
		return netip.AddrPort{}, fmt.Errorf("dialer: socks5 reply error code 0x%02x", hdr[1])
	}
	var bndIP netip.Addr
	switch hdr[3] {
	case 0x01:
		var a [4]byte
		if _, err := io.ReadFull(conn, a[:]); err != nil {
			return netip.AddrPort{}, err
		}
		bndIP = netip.AddrFrom4(a)
	case 0x04:
		var a [16]byte
		if _, err := io.ReadFull(conn, a[:]); err != nil {
			return netip.AddrPort{}, err
		}
		bndIP = netip.AddrFrom16(a)
	case 0x03:
		var l [1]byte
		if _, err := io.ReadFull(conn, l[:]); err != nil {
			return netip.AddrPort{}, err
		}
		dom := make([]byte, int(l[0]))
		if _, err := io.ReadFull(conn, dom); err != nil {
			return netip.AddrPort{}, err
		}
		if ip, err := netip.ParseAddr(string(dom)); err == nil {
			bndIP = ip.Unmap()
		}
	default:
		return netip.AddrPort{}, fmt.Errorf("dialer: unsupported socks5 reply atyp 0x%02x", hdr[3])
	}
	var pbuf [2]byte
	if _, err := io.ReadFull(conn, pbuf[:]); err != nil {
		return netip.AddrPort{}, err
	}
	bndPort := binary.BigEndian.Uint16(pbuf[:])
	if !bndIP.IsValid() {
		bndIP = netip.IPv4Unspecified()
	}
	return netip.AddrPortFrom(bndIP, bndPort), nil
}

// hostPortAddr implements net.Addr for unresolved domain:port UDP destinations.
type hostPortAddr struct {
	network string
	host    string
	port    uint16
}

// Network returns the transport network name.
func (a hostPortAddr) Network() string { return a.network }

// String returns the formatted host:port destination string.
func (a hostPortAddr) String() string { return net.JoinHostPort(a.host, strconv.Itoa(int(a.port))) }
