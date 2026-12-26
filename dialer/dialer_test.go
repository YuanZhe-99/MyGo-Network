package dialer

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

// TestProxyUDPResolvesOnlyAtProxy ensures a scoped target is never resolved before the SOCKS handshake.
func TestProxyUDPResolvesOnlyAtProxy(t *testing.T) {
	d := New(Config{ForceProxy: true, OpenProxyConn: func(context.Context) (net.Conn, error) { return nil, net.ErrClosed }, SystemLookupIP: func(context.Context, string) ([]net.IP, error) { t.Error("unscoped DNS"); return nil, net.ErrClosed }})
	_, _ = d.DialContext(t.Context(), "udp", "node.private.test:5000")
	_, _, _ = d.DialUDP(t.Context(), "node.private.test:5000")
}

// TestVPNExclusion checks that only an excluded caller needs a proxy on Android VPN.
func TestVPNExclusion(t *testing.T) {
	for _, routed := range []bool{false, true} {
		if RequiresProxy(bridge.Status{Dataplane: bridge.DataplaneAndroidVPN, CallerRouted: routed}) == routed {
			t.Fatal("incorrect VPN decision")
		}
	}
}

// TestPrivateDNSNoSystemFallback checks that private DNS answers cannot be replaced by ordinary system answers.
func TestPrivateDNSNoSystemFallback(t *testing.T) {
	dns, stop := startMiniDNS(t, map[string]string{"box.zone.ts.net.": "10.1.2.3", "box.et.net.": "10.1.2.4"})
	defer stop()
	d := New(Config{TailscaleDNSAddr: dns, EasyTierDNSAddr: dns, SystemLookupIP: func(context.Context, string) ([]net.IP, error) {
		t.Error("sent a private name to the system")
		return []net.IP{net.ParseIP("192.168.2.1")}, nil
	}})
	for host, want := range map[string]string{"box.zone.ts.net": "10.1.2.3", "box.et.net": "10.1.2.4"} {
		ips, err := d.resolveRealIPs(t.Context(), host, "")
		if err != nil || len(ips) != 1 || ips[0].String() != want {
			t.Error("unexpected DNS result", host, ips, err)
		}
	}
	if ips, err := d.resolveRealIPs(t.Context(), "box.home.mygo.internal", ""); err == nil || len(ips) > 0 {
		t.Error("accepted scope without a resolver")
	}
}

// TestScopedDNSFirst verifies that a known overlay is never sent to the default resolver first.
func TestScopedDNSFirst(t *testing.T) {
	dns, stop := startMiniDNS(t, map[string]string{"box.home.mygo.internal.": "10.1.2.3"})
	defer stop()
	queried := false
	d := New(Config{HubDNSAddr: dns, SystemLookupIP: func(context.Context, string) ([]net.IP, error) {
		queried = true
		return []net.IP{net.ParseIP("10.9.9.9")}, nil
	}})
	got, err := d.resolveRealIPs(t.Context(), "box.home.mygo.internal", dns)
	if err != nil || queried || len(got) != 1 || got[0].String() != "10.1.2.3" {
		t.Fatalf("unexpected resolver selection %v %v system=%v", got, err, queried)
	}
}

// TestExplicitProxySkipsBridgeStatus ensures a fixed proxy does not consult the optional bridge.
func TestExplicitProxySkipsBridgeStatus(t *testing.T) {
	called := false
	cli := bridge.NewClient(func(context.Context) (net.Conn, error) { called = true; return nil, net.ErrClosed })
	d := New(Config{Bridge: cli, ForceProxy: true, OpenProxyConn: func(context.Context) (net.Conn, error) { return nil, net.ErrClosed }})
	_, _, active := d.resolveProxyAndDNS(t.Context(), "10.9.9.9")
	if called || !active {
		t.Fatal("explicit routing unexpectedly probed the assistant")
	}
}

func TestFakeIPBlocked(t *testing.T) {
	d := New(Config{
		SystemLookupIP: func(_ context.Context, host string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("198.18.0.42")}, nil
		},
	})

	if _, err := d.DialContext(context.Background(), "tcp", "198.18.0.1:42891"); !errors.Is(err, ErrFakeIPBlocked) {
		t.Fatalf("literal Fake-IP err = %v, want ErrFakeIPBlocked", err)
	}
	if _, err := d.DialContext(context.Background(), "tcp", "hijacked.example.com:42891"); !errors.Is(err, ErrFakeIPBlocked) {
		t.Fatalf("DNS Fake-IP err = %v, want ErrFakeIPBlocked", err)
	}
	if _, _, err := d.DialUDP(context.Background(), "198.19.1.2:42891"); !errors.Is(err, ErrFakeIPBlocked) {
		t.Fatalf("UDP Fake-IP err = %v, want ErrFakeIPBlocked", err)
	}
}

func TestDirectDNSFallbackBypassesFakeIP(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_, _ = c.Write([]byte("pong"))
	}()

	dnsAddr, stopDNS := startMiniDNS(t, map[string]string{
		"nas.home.mygo.internal.": "127.0.0.1",
	})
	defer stopDNS()

	_, port, _ := net.SplitHostPort(ln.Addr().String())
	d := New(Config{
		HubDNSAddr: dnsAddr,
		SystemLookupIP: func(_ context.Context, _ string) ([]net.IP, error) {
			return []net.IP{net.ParseIP("198.18.0.99")}, nil
		},
	})

	conn, err := d.DialContext(context.Background(), "tcp", net.JoinHostPort("nas.home.mygo.internal", port))
	if err != nil {
		t.Fatalf("DialContext with Hub DNS fallback failed: %v", err)
	}
	defer conn.Close()
	got, _ := io.ReadAll(conn)
	if string(got) != "pong" {
		t.Fatalf("got %q, want pong", string(got))
	}
}

func TestSOCKS5TCPConnectOverCustomOpener(t *testing.T) {
	var seenHost string
	var seenPort uint16

	opener := func(_ context.Context) (net.Conn, error) {
		cli, srv := net.Pipe()
		go func() {
			defer srv.Close()
			if !serveMockSOCKS5(t, srv, func(cmd byte, host string, port uint16) bool {
				seenHost = host
				seenPort = port
				return cmd == 0x01
			}, false) {
				return
			}
			buf := make([]byte, 32)
			n, err := srv.Read(buf)
			if err == nil {
				_, _ = srv.Write(bytes.ToUpper(buf[:n]))
			}
		}()
		return cli, nil
	}

	d := New(Config{
		OpenProxyConn: opener,
		ForceProxy:    true,
	})

	conn, err := d.DialContext(context.Background(), "tcp", "nas.office.mygo.internal:42891")
	if err != nil {
		t.Fatalf("DialContext SOCKS5 TCP failed: %v", err)
	}
	defer conn.Close()

	if _, err := conn.Write([]byte("hello-mygo")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	buf := make([]byte, 32)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if string(buf[:n]) != "HELLO-MYGO" {
		t.Fatalf("got %q, want HELLO-MYGO", string(buf[:n]))
	}
	if seenHost != "nas.office.mygo.internal" || seenPort != 42891 {
		t.Fatalf("proxy saw %s:%d, want nas.office.mygo.internal:42891", seenHost, seenPort)
	}
}

func TestSOCKS5UDPStandardRelay(t *testing.T) {
	relay, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 0})
	if err != nil {
		t.Fatalf("ListenUDP: %v", err)
	}
	defer relay.Close()
	relayAP := relay.LocalAddr().(*net.UDPAddr).AddrPort()

	go func() {
		buf := make([]byte, 2048)
		for {
			n, src, err := relay.ReadFromUDP(buf)
			if err != nil {
				return
			}
			ip, host, port, payload, err := ParseSOCKS5UDPFrame(buf[:n])
			if err != nil {
				continue
			}
			replyFrame, err := EncodeSOCKS5UDPFrame(ip, host, port, append([]byte("echo:"), payload...))
			if err != nil {
				continue
			}
			_, _ = relay.WriteToUDP(replyFrame, src)
		}
	}()

	opener := func(_ context.Context) (net.Conn, error) {
		cli, srv := net.Pipe()
		go func() {
			defer srv.Close()
			if err := acceptSOCKS5UDPAssociate(srv, relayAP); err != nil {
				return
			}
			var tmp [1]byte
			_, _ = srv.Read(tmp[:])
		}()
		return cli, nil
	}

	target := netip.MustParseAddrPort("10.126.126.2:47310")
	udpConn, err := DialSOCKS5UDP(context.Background(), opener, target)
	if err != nil {
		t.Fatalf("DialSOCKS5UDP failed: %v", err)
	}
	defer udpConn.Close()
	if udpConn.StreamMode() {
		t.Fatal("expected standard UDP relay mode, not stream mode")
	}

	if _, err := udpConn.Write([]byte("ping-udp")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	_ = udpConn.SetReadDeadline(time.Now().Add(2 * time.Second))
	buf := make([]byte, 128)
	n, from, err := udpConn.ReadFromAddr(buf)
	if err != nil {
		t.Fatalf("ReadFromAddr: %v", err)
	}
	if string(buf[:n]) != "echo:ping-udp" || from != target {
		t.Fatalf("got (%q, %s), want (echo:ping-udp, %s)", string(buf[:n]), from, target)
	}
}

func TestSOCKS5UDPPortlessStreamMode(t *testing.T) {
	opener := func(_ context.Context) (net.Conn, error) {
		cli, srv := net.Pipe()
		go func() {
			defer srv.Close()
			if err := acceptSOCKS5UDPAssociate(srv, netip.AddrPortFrom(netip.IPv4Unspecified(), 0)); err != nil {
				return
			}
			for {
				raw, err := ReadStreamUDPFrame(srv)
				if err != nil {
					return
				}
				ip, host, port, payload, err := ParseSOCKS5UDPFrame(raw)
				if err != nil {
					return
				}
				if !ip.IsValid() {
					ip = netip.MustParseAddr("10.126.126.9")
				}
				resp, err := EncodeSOCKS5UDPFrame(ip, "", port, append([]byte("stream:"), payload...))
				if err != nil {
					return
				}
				if err := WriteStreamUDPFrame(srv, resp); err != nil {
					return
				}
				_ = host
			}
		}()
		return cli, nil
	}

	d := New(Config{
		OpenProxyConn: opener,
		ForceProxy:    true,
	})
	pc, dst, err := d.DialUDP(context.Background(), "10.126.126.9:47310")
	if err != nil {
		t.Fatalf("DialUDP portless stream mode failed: %v", err)
	}
	defer pc.Close()

	sc, ok := pc.(*SOCKS5UDPConn)
	if !ok || !sc.StreamMode() {
		t.Fatalf("expected *SOCKS5UDPConn in StreamMode, got %T", pc)
	}
	if _, err := pc.WriteTo([]byte("quic-pkt"), dst); err != nil {
		t.Fatalf("WriteTo: %v", err)
	}
	buf := make([]byte, 128)
	n, from, err := pc.ReadFrom(buf)
	if err != nil {
		t.Fatalf("ReadFrom: %v", err)
	}
	if string(buf[:n]) != "stream:quic-pkt" || from.String() != "10.126.126.9:47310" {
		t.Fatalf("got (%q, %s)", string(buf[:n]), from)
	}
}

type bridgeSOCKS5Handler struct {
	t *testing.T
}

func (h *bridgeSOCKS5Handler) Status(context.Context, bridge.Caller) (bridge.Status, error) {
	return bridge.Status{
		Protocol:  bridge.Protocol,
		Dataplane: bridge.DataplaneAndroidUserspace,
		Networks: []bridge.NetworkStatus{{
			ID:        "et-1",
			Kind:      "easytier",
			Connected: true,
			SelfIPv4:  "10.126.126.2",
		}},
	}, nil
}
func (h *bridgeSOCKS5Handler) Peers(context.Context, bridge.Caller) ([]bridge.PeerRecord, error) {
	return nil, nil
}
func (h *bridgeSOCKS5Handler) Resolve(context.Context, bridge.Caller, bridge.ResolveQuery) ([]bridge.PeerRecord, error) {
	return nil, nil
}
func (h *bridgeSOCKS5Handler) Watch(ctx context.Context, _ bridge.Caller, _ func(bridge.WatchEvent) error) error {
	<-ctx.Done()
	return ctx.Err()
}
func (h *bridgeSOCKS5Handler) RegisterService(context.Context, bridge.Caller, string, bridge.ServiceRegistration) error {
	return nil
}
func (h *bridgeSOCKS5Handler) UnregisterService(context.Context, bridge.Caller, string, bridge.ServiceRegistration) error {
	return nil
}
func (h *bridgeSOCKS5Handler) AcquireLease(context.Context, bridge.Caller, string, bridge.LeaseRequest) error {
	return nil
}
func (h *bridgeSOCKS5Handler) ReleaseLease(context.Context, bridge.Caller, string, string) error {
	return nil
}
func (h *bridgeSOCKS5Handler) HandleSOCKS5(_ context.Context, _ bridge.Caller, conn net.Conn) error {
	if !serveMockSOCKS5(h.t, conn, func(cmd byte, host string, port uint16) bool {
		return cmd == 0x01 && host == "nas.home.mygo.internal" && port == 42891
	}, false) {
		return nil
	}
	_, _ = conn.Write([]byte("via-android-userspace-bridge"))
	return nil
}
func (h *bridgeSOCKS5Handler) HandleListenAccept(context.Context, bridge.Caller, string, bridge.ListenRequest, net.Conn) error {
	return errors.ErrUnsupported
}
func (h *bridgeSOCKS5Handler) HandleForward(context.Context, bridge.Caller, bridge.ForwardHeader, net.Conn) error {
	return errors.ErrUnsupported
}
func (h *bridgeSOCKS5Handler) OnDisconnect(string) {}

func TestDialerAutoProxiesViaBridgeAndroidUserspace(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := bridge.NewServer(&bridgeSOCKS5Handler{t: t}, bridge.DefaultUserPermissions())
	cli := bridge.NewClient(func(_ context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go srv.ServeConn(ctx, b, bridge.Caller{UID: 10300, AppID: "com.example.mygoapp", TrustedAndroid: true})
		return a, nil
	})

	d := New(Config{Bridge: cli})
	conn, err := d.DialContext(ctx, "tcp", "nas.home.mygo.internal:42891")
	if err != nil {
		t.Fatalf("DialContext via bridge android_userspace failed: %v", err)
	}
	defer conn.Close()
	got, _ := io.ReadAll(conn)
	if string(got) != "via-android-userspace-bridge" {
		t.Fatalf("got %q, want via-android-userspace-bridge", string(got))
	}
}

func serveMockSOCKS5(t *testing.T, srv net.Conn, onReq func(cmd byte, host string, port uint16) bool, portlessUDP bool) bool {
	t.Helper()
	var hdr [2]byte
	if _, err := io.ReadFull(srv, hdr[:]); err != nil || hdr[0] != 0x05 {
		return false
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(srv, methods); err != nil {
		return false
	}
	if _, err := srv.Write([]byte{0x05, 0x00}); err != nil {
		return false
	}
	var req [4]byte
	if _, err := io.ReadFull(srv, req[:]); err != nil {
		return false
	}
	var host string
	switch req[3] {
	case 0x01:
		var a [4]byte
		_, _ = io.ReadFull(srv, a[:])
		host = netip.AddrFrom4(a).String()
	case 0x03:
		var l [1]byte
		_, _ = io.ReadFull(srv, l[:])
		b := make([]byte, int(l[0]))
		_, _ = io.ReadFull(srv, b)
		host = string(b)
	}
	var pbuf [2]byte
	_, _ = io.ReadFull(srv, pbuf[:])
	port := binary.BigEndian.Uint16(pbuf[:])
	if !onReq(req[1], host, port) {
		_, _ = srv.Write([]byte{0x05, 0x07, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return false
	}
	if portlessUDP {
		_, _ = srv.Write([]byte{0x05, 0x00, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		return true
	}
	_, _ = srv.Write([]byte{0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0x10, 0x00})
	return true
}

func acceptSOCKS5UDPAssociate(srv net.Conn, bnd netip.AddrPort) error {
	var hdr [2]byte
	if _, err := io.ReadFull(srv, hdr[:]); err != nil {
		return err
	}
	methods := make([]byte, int(hdr[1]))
	if _, err := io.ReadFull(srv, methods); err != nil {
		return err
	}
	if _, err := srv.Write([]byte{0x05, 0x00}); err != nil {
		return err
	}
	var req [10]byte
	if _, err := io.ReadFull(srv, req[:]); err != nil {
		return err
	}
	a4 := bnd.Addr().Unmap().As4()
	reply := []byte{0x05, 0x00, 0x00, 0x01, a4[0], a4[1], a4[2], a4[3], 0, 0}
	binary.BigEndian.PutUint16(reply[8:10], bnd.Port())
	_, err := srv.Write(reply)
	return err
}

func startMiniDNS(t *testing.T, aRecords map[string]string) (string, func()) {
	t.Helper()
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	go func() {
		buf := make([]byte, 1500)
		for {
			n, addr, err := pc.ReadFrom(buf)
			if err != nil {
				return
			}
			req := buf[:n]
			if len(req) < 12 {
				continue
			}
			off := 12
			var labels []string
			for off < len(req) {
				l := int(req[off])
				off++
				if l == 0 {
					break
				}
				if off+l > len(req) {
					break
				}
				labels = append(labels, string(req[off:off+l]))
				off += l
			}
			if off+4 > len(req) {
				continue
			}
			qend := off + 4
			qtype := binary.BigEndian.Uint16(req[off : off+2])
			qname := strings.ToLower(strings.Join(labels, ".") + ".")
			ipStr := ""
			if qtype == 1 {
				ipStr = aRecords[qname]
			}
			resp := make([]byte, 0, 256)
			resp = append(resp, req[:2]...)
			if ipStr == "" {
				resp = binary.BigEndian.AppendUint16(resp, 0x8183)
				resp = binary.BigEndian.AppendUint16(resp, 1)
				resp = binary.BigEndian.AppendUint16(resp, 0)
				resp = binary.BigEndian.AppendUint16(resp, 0)
				resp = binary.BigEndian.AppendUint16(resp, 0)
				resp = append(resp, req[12:qend]...)
			} else {
				ip := net.ParseIP(ipStr).To4()
				resp = binary.BigEndian.AppendUint16(resp, 0x8180)
				resp = binary.BigEndian.AppendUint16(resp, 1)
				resp = binary.BigEndian.AppendUint16(resp, 1)
				resp = binary.BigEndian.AppendUint16(resp, 0)
				resp = binary.BigEndian.AppendUint16(resp, 0)
				resp = append(resp, req[12:qend]...)
				resp = append(resp, 0xc0, 0x0c, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x00, 0x3c, 0x00, 0x04)
				resp = append(resp, ip...)
			}
			_, _ = pc.WriteTo(resp, addr)
		}
	}()
	return pc.LocalAddr().String(), func() { _ = pc.Close() }
}
