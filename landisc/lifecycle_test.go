package landisc

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// TestScopedRoutes checks duplicate names, zone selection and native IPv6 filtering.
func TestScopedRoutes(t *testing.T) {
	links := []LANInterface{{Name: "wifi", Index: 5, IP: net.ParseIP("fd12::1"), Mask: net.CIDRMask(64, 128)}, {Name: "wifi", Index: 6, IP: net.ParseIP("fd13::1"), Mask: net.CIDRMask(64, 128)}, {Name: "wifi", Index: 5, IP: net.ParseIP("192.168.1.1"), Mask: net.CIDRMask(24, 32)}}
	s := New(Config{})
	defer s.Close()
	paths := s.routes(links)
	if len(paths) != 3 || paths[1].dst.Zone != "5" || paths[2].dst.Zone != "6" || len(paths[2].links) != 1 {
		t.Fatal(paths)
	}
	if paths[1].accepts(&net.UDPAddr{IP: net.ParseIP("fe80::1"), Zone: "6"}) {
		t.Fatal("wrong zone")
	}
	for _, ip := range []string{"::", "::1", "fe80::1", "ff02::fb", "::ffff:192.168.1.1", "2001:db8::1"} {
		if IsValidLANIPv6(net.ParseIP(ip), false) {
			t.Fatal(ip)
		}
	}
	ad := testAdvertisement()
	rs, _ := BuildAnnouncementRecords(ad, []net.IP{net.ParseIP("fd12::2"), net.ParseIP("fd13::2")}, 120)
	peers, _ := s.ingestResponse(Message{Answers: rs}, net.ParseIP("fd12::2"), paths[1].links)
	if len(peers) != 1 || len(peers[0].IPv6s) != 1 {
		t.Fatal("cross-link address", peers)
	}
}

// TestSharedQueryCancellation checks independent waiters and retry suppression.
func TestSharedQueryCancellation(t *testing.T) {
	c := packetSink(t)
	s := New(Config{MulticastAddr: c.LocalAddr().String(), AllowLoopback: true, QueryWindow: 450 * time.Millisecond})
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan error, 1)
	go func() { _, err := s.Query(ctx, ""); first <- err }()
	m, src := readPacket(t, c)
	if !m.IsQuery() {
		t.Fatal(m)
	}
	second := make(chan []Peer, 1)
	go func() { p, _ := s.Query(context.Background(), "test"); second <- p }()
	waitJoined(t, s)
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	rs, _ := BuildAnnouncementRecords(testAdvertisement(), []net.IP{src.IP}, 120)
	pkt, _ := EncodeResponse(0, rs, nil)
	if _, err := c.WriteToUDP(pkt, src); err != nil {
		t.Fatal(err)
	}
	if peers := <-second; len(peers) != 1 {
		t.Fatal(peers)
	}
	c.SetReadDeadline(time.Now().Add(20 * time.Millisecond))
	if n, _, err := c.ReadFromUDP(make([]byte, 512)); err == nil || n > 0 {
		t.Fatal("unexpected second query")
	}
}

// testAdvertisement supplies a valid DNS-SD instance for packet tests.
func testAdvertisement() Advertisement {
	id, _ := nodeid.Parse("1234 5678 90ab cdef")
	return Advertisement{NodeID: id, Service: "test", Port: 4242}
}

// packetSink captures actual datagrams without touching a physical interface.
func packetSink(t *testing.T) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp4", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

// readPacket decodes a datagram with a bounded wait.
func readPacket(t *testing.T, c *net.UDPConn) (Message, *net.UDPAddr) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	b := make([]byte, 4096)
	n, src, err := c.ReadFromUDP(b)
	if err != nil {
		t.Fatal(err)
	}
	m, err := DecodeMessage(b[:n])
	if err != nil {
		t.Fatal(err)
	}
	return m, src
}

// TestAdvertisementGeneration checks duplicate updates, link loss and restoration.
func TestAdvertisementGeneration(t *testing.T) {
	sink := packetSink(t)
	snaps, _ := loopbackOnlySnapshots()
	s := New(Config{MulticastAddr: sink.LocalAddr().String(), BindAddr: "127.0.0.1:0", AllowLoopback: true, InterfaceSnapshots: func() ([]netaddr.InterfaceSnapshot, error) { return snaps, nil }})
	defer s.Close()
	ad := testAdvertisement()
	set := func() {
		t.Helper()
		if err := s.SetAdvertising(&ad); err != nil {
			t.Fatal(err)
		}
	}
	set()
	readPacket(t, sink)
	remote := ad
	remote.NodeID, _ = nodeid.Parse("abcd abcd abcd abcd")
	rs, _ := BuildAnnouncementRecords(remote, []net.IP{net.IPv4(127, 0, 0, 1)}, 120)
	s.ingestResponse(Message{Answers: rs}, net.IPv4(127, 0, 0, 1), FilterLANInterfaces(snaps, true))
	if len(s.Peers("")) != 1 {
		t.Fatal("missing initial lease")
	}
	ad.Service = " test "
	set()
	snaps = nil
	set()
	m, _ := readPacket(t, sink)
	if len(m.Answers) == 0 || m.Answers[0].TTL != 0 || s.IsAdvertising() || len(s.Peers("")) != 0 {
		t.Fatal("duplicate announcement or missing link withdrawal")
	}
	snaps, _ = loopbackOnlySnapshots()
	set()
	m, _ = readPacket(t, sink)
	if m.Answers[0].TTL == 0 || !s.IsAdvertising() {
		t.Fatal("link did not resume")
	}
}

// TestIPv6LoopbackQuery exercises a real IPv6-only transport and AAAA wire response.
func TestIPv6LoopbackQuery(t *testing.T) {
	c, err := net.ListenUDP("udp6", &net.UDPAddr{IP: net.IPv6loopback})
	if err != nil {
		t.Skip(err)
	}
	cfg := Config{MulticastAddr: c.LocalAddr().String(), AllowLoopback: true}
	c.Close()
	s := New(cfg)
	defer s.Close()
	ad := testAdvertisement()
	if err := s.SetAdvertising(&ad); err != nil {
		t.Fatal(err)
	}
	q := New(cfg)
	defer q.Close()
	peers, err := q.QueryWithOptions(context.Background(), QueryOptions{TargetNodeID: ad.NodeID})
	if err != nil || len(peers) != 1 || peers[0].Addr != "[::1]:4242" || len(peers[0].IPv6s) != 1 || len(peers[0].IPv4s) != 0 {
		t.Fatalf("IPv6 result %+v %v", peers, err)
	}
}

// TestDualStackScope verifies link isolation, deduplication and address withdrawal.
func TestDualStackScope(t *testing.T) {
	v4, v6 := net.ParseIP("192.168.1.2"), net.ParseIP("fd12::2")
	links := []LANInterface{{Name: "en", Index: 1, IP: v4}, {Name: "en", Index: 1, IP: v6}, {Name: "en", Index: 2, IP: net.ParseIP("fd13::2")}}
	ips := linkIPs(links, links[0])
	if len(ips) != 2 {
		t.Fatal(ips)
	}
	recs, err := BuildAnnouncementRecords(testAdvertisement(), append(ips, v6), 120)
	if err != nil || len(recs) != 5 {
		t.Fatal(recs, err)
	}
	s := New(Config{})
	defer s.Close()
	ingest := func(rs []ResourceRecord) bool {
		t.Helper()
		b, err := EncodeResponse(0, rs, nil)
		if err != nil {
			t.Fatal(err)
		}
		m, err := DecodeMessage(b)
		if err != nil {
			t.Fatal(err)
		}
		_, changed := s.ingestResponse(m, v4, links[:2])
		return changed
	}
	if !ingest(recs) || ingest(recs) {
		t.Fatal("dual stack duplicates")
	}
	p := s.Peers("")[0]
	if len(p.IPv6s) != 1 || p.IPv6s[0] != v6.String() || len(p.IPv4s) != 1 {
		t.Fatal(p)
	}
	p.IPv6s[0] = ""
	if s.Peers("")[0].IPv6s[0] == "" {
		t.Fatal("aliased IPv6 cache")
	}
	recs[4].TTL = 0
	if !ingest(recs[4:]) || len(s.Peers("")[0].IPv6s) != 0 {
		t.Fatal("stale AAAA")
	}
}

// TestAddressFamilyLease verifies separate address packets, expiry and stale goodbyes.
func TestAddressFamilyLease(t *testing.T) {
	now := time.Now()
	s := New(Config{Now: func() time.Time { return now }})
	defer s.Close()
	ad := testAdvertisement()
	v4, v6 := net.ParseIP("192.168.2.2"), net.ParseIP("fd12::2")
	inject := func(rs []ResourceRecord) {
		t.Helper()
		b, err := EncodeResponse(0, rs, nil)
		if err != nil {
			t.Fatal(err)
		}
		m, err := DecodeMessage(b)
		if err != nil {
			t.Fatal(err)
		}
		s.ingestResponse(m, v4, nil)
	}
	rs, _ := BuildAnnouncementRecords(ad, []net.IP{v4, v6}, 120)
	rs[3].TTL = 1
	inject(rs[:4])
	inject(rs[4:])
	p := s.Peers("")
	if len(p) != 1 || len(p[0].IPv6s) != 1 || len(p[0].IPv4s) != 1 {
		t.Fatal(p)
	}
	now = now.Add(2 * time.Second)
	p = s.Peers("")
	if len(p) != 1 || p[0].Host != v6.String() || len(p[0].IPv4s) != 0 {
		t.Fatal(p)
	}
	old, _ := BuildAnnouncementRecords(ad, []net.IP{v6}, 0)
	ad.Port++
	current, _ := BuildAnnouncementRecords(ad, []net.IP{v6}, 120)
	inject(current)
	inject(old)
	if p = s.Peers(""); len(p) != 1 || p[0].Port != ad.Port {
		t.Fatal("late goodbye removed new instance", p)
	}
}

// TestLegacyResponse checks wire ID, question echo, TTL and cache flags.
func TestLegacyResponse(t *testing.T) {
	ad := testAdvertisement()
	b, _ := EncodeQuery(17, ServiceDomain, TypePTR, false)
	q, _ := DecodeMessage(b)
	a, x, u := replyRecords(q, ad, []net.IP{net.ParseIP("fd12::1")}, true)
	if !u {
		t.Fatal("multicast legacy reply")
	}
	pkt, err := encodeReply(q, a, x, true)
	if err != nil {
		t.Fatal(err)
	}
	m, err := DecodeMessage(pkt)
	if err != nil || m.ID != 17 || len(m.Questions) != 1 || len(m.Additionals) != 3 {
		t.Fatal(m, err)
	}
	for _, rr := range m.AllRecords() {
		if rr.CacheFlush || rr.TTL > 10 {
			t.Fatal(rr)
		}
	}
}

// TestPendingWindowSuspension verifies one shared socket and a cancellation barrier.
func TestPendingWindowSuspension(t *testing.T) {
	c := packetSink(t)
	s := New(Config{MulticastAddr: c.LocalAddr().String(), AllowLoopback: true, QueryWindow: time.Minute})
	defer s.Close()
	done := make(chan struct{}, 2)
	for range 2 {
		go func() { s.Query(context.Background(), ""); done <- struct{}{} }()
	}
	_, src := readPacket(t, c)
	waitJoined(t, s)
	if err := s.SetSuspended(true); err != nil {
		t.Fatal(err)
	}
	rebound, err := net.ListenUDP("udp4", src)
	if err != nil {
		t.Fatal(err)
	}
	rebound.Close()
	for range 2 {
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("query survived suspension")
		}
	}
}

// waitJoined waits for both subscribers to enter a single window.
func waitJoined(t *testing.T, s *Service) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		s.mu.Lock()
		joined := s.scan != nil && s.scan.waiters == 2
		s.mu.Unlock()
		if joined {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("no shared scan")
}

// TestCallbackCanCloseResponder catches a reader waiting for its own exit.
func TestCallbackCanCloseResponder(t *testing.T) {
	c := packetSink(t)
	done := make(chan error, 1)
	var s *Service
	s = New(Config{MulticastAddr: c.LocalAddr().String(), BindAddr: "127.0.0.1:0", AllowLoopback: true, OnPeerChange: func([]Peer) { done <- s.Close() }})
	ad := testAdvertisement()
	if err := s.SetAdvertising(&ad); err != nil {
		t.Fatal(err)
	}
	_, src := readPacket(t, c)
	ad.NodeID, _ = nodeid.Parse("abcd abcd abcd abcd")
	rs, _ := BuildAnnouncementRecords(ad, []net.IP{src.IP}, 120)
	pkt, _ := EncodeResponse(0, rs, nil)
	if _, err := c.WriteToUDP(pkt, src); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil || s.IsAdvertising() {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("callback blocked on reader")
	}
}

// TestReplySuppression covers legacy, QU, QM and half-TTL known answers.
func TestReplySuppression(t *testing.T) {
	ad := testAdvertisement()
	rs, _ := BuildAnnouncementRecords(ad, nil, 120)
	for _, tc := range []struct {
		port          int
		qu            bool
		ttl           uint32
		unicast, send bool
	}{{12345, false, 0, true, true}, {5353, true, 0, true, true}, {5353, false, 59, false, true}, {5353, false, 60, false, false}} {
		b, _ := EncodeQuery(42, ServiceDomain, TypePTR, tc.qu)
		m, _ := DecodeMessage(b)
		m.Answers = rs[:1]
		m.Answers[0].TTL = tc.ttl
		a, _, u := replyRecords(m, ad, []net.IP{net.ParseIP("fd12::1")}, tc.port != DefaultPort)
		if (len(a) > 0) != tc.send || tc.send && u != tc.unicast {
			t.Fatal(tc, a, u)
		}
	}
}

// TestConflictDefense checks reflected traffic, conflicting records and rate limiting.
func TestConflictDefense(t *testing.T) {
	ad := testAdvertisement()
	rs, _ := BuildAnnouncementRecords(ad, nil, 120)
	m := Message{Answers: rs}
	if conflicts(m, ad) {
		t.Fatal("reflected announcement")
	}
	rs[1].Port++
	if !conflicts(m, ad) {
		t.Fatal("missed conflicting SRV")
	}
	rs[1].TTL = 0
	if conflicts(m, ad) {
		t.Fatal("defended a goodbye")
	}
	l := listener{limits: map[string]time.Time{}}
	if !l.allow("one", time.Minute) || l.allow("one", time.Minute) || !l.allow("two", time.Minute) {
		t.Fatal("incorrect reply limits")
	}
}
