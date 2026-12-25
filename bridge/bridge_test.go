package bridge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/netkey"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

type mockHandler struct {
	mu           sync.Mutex
	nodeID       nodeid.NodeID
	services     map[string][]ServiceRegistration
	leases       map[string]LeaseRequest
	disconnected chan string
	watchEvents  []WatchEvent
	inboundCh    chan struct {
		hdr  ForwardHeader
		data string
	}
}

func newMockHandler() *mockHandler {
	id, _ := nodeid.Parse("e4a9 1c08 7b3d 2f10")
	return &mockHandler{
		nodeID:       id,
		services:     map[string][]ServiceRegistration{},
		leases:       map[string]LeaseRequest{},
		disconnected: make(chan string, 16),
		inboundCh: make(chan struct {
			hdr  ForwardHeader
			data string
		}, 4),
	}
}

func (m *mockHandler) Status(_ context.Context, _ Caller) (Status, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pubID := netkey.EasyTierKey("home", "never-exposed-secret").PublicID()
	return Status{
		Protocol:      Protocol,
		NodeID:        m.nodeID,
		HelperEnabled: true,
		NetworkMode:   "fusion",
		Dataplane:     DataplaneUserspaceSOCKS5,
		Socks5Addr:    "127.0.0.1:10808",
		DNSAddr:       "100.100.100.53:53",
		CallerRouted:  true,
		Networks: []NetworkStatus{{
			ID:             "et-1",
			Kind:           "easytier",
			Name:           "home",
			PublicNetID:    pubID,
			Connected:      true,
			SelfIPv4:       "10.126.126.2",
			MagicDNSDomain: "desk.et.net",
			ScopedDomain:   "desk.home.mygo.internal",
		}},
	}, nil
}

func (m *mockHandler) Peers(_ context.Context, _ Caller) ([]PeerRecord, error) {
	peerID, _ := nodeid.Parse("1122 3344 5566 7788")
	return []PeerRecord{{
		NodeID:           peerID,
		DisplayName:      "nas",
		SameHostVerified: true,
		IPv4s:            []string{"10.126.126.9"},
		ScopedDomain:     "nas.home.mygo.internal",
		RTTMs:            12,
		Services: []ServiceRegistration{{
			AppID:   "com.yuanzhe.kyokai",
			Service: "kyokai-host",
			Port:    47310,
			Protos:  []string{"udp"},
			Meta:    map[string]string{"kyokai_legacy_id": "482916735"},
		}},
	}}, nil
}

func (m *mockHandler) Resolve(ctx context.Context, caller Caller, q ResolveQuery) ([]PeerRecord, error) {
	all, _ := m.Peers(ctx, caller)
	var out []PeerRecord
	for _, p := range all {
		if !q.NodeID.IsZero() && p.NodeID != q.NodeID {
			continue
		}
		if q.MetaKey != "" {
			matched := false
			for _, s := range p.Services {
				if s.Meta[q.MetaKey] == q.MetaValue {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		out = append(out, p)
	}
	return out, nil
}

func (m *mockHandler) Watch(ctx context.Context, _ Caller, send func(WatchEvent) error) error {
	for _, ev := range m.watchEvents {
		if err := send(ev); err != nil {
			return err
		}
	}
	<-ctx.Done()
	return ctx.Err()
}

func (m *mockHandler) RegisterService(_ context.Context, _ Caller, connID string, reg ServiceRegistration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.services[connID] = append(m.services[connID], reg)
	return nil
}

func (m *mockHandler) UnregisterService(_ context.Context, _ Caller, connID string, _ ServiceRegistration) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.services, connID)
	return nil
}

func (m *mockHandler) AcquireLease(_ context.Context, _ Caller, connID string, req LeaseRequest) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.leases[connID] = req
	return nil
}

func (m *mockHandler) ReleaseLease(_ context.Context, _ Caller, connID string, _ string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.leases, connID)
	return nil
}

func (m *mockHandler) HandleSOCKS5(_ context.Context, _ Caller, conn net.Conn) error {
	buf := make([]byte, 32)
	n, err := conn.Read(buf)
	if err != nil {
		return err
	}
	_, err = conn.Write(append([]byte("socks5:"), buf[:n]...))
	return err
}

func (m *mockHandler) HandleListenAccept(ctx context.Context, _ Caller, _ string, _ ListenRequest, conn net.Conn) error {
	select {
	case item := <-m.inboundCh:
		if err := WriteForwardAck(conn, item.hdr); err != nil {
			return err
		}
		_, err := conn.Write([]byte(item.data))
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *mockHandler) HandleForward(_ context.Context, _ Caller, hdr ForwardHeader, conn net.Conn) error {
	_, err := conn.Write([]byte("fwd:" + hdr.Service))
	return err
}

func (m *mockHandler) OnDisconnect(connID string) {
	m.mu.Lock()
	delete(m.services, connID)
	delete(m.leases, connID)
	m.mu.Unlock()
	select {
	case m.disconnected <- connID:
	default:
	}
}

func (m *mockHandler) activeCounts() (int, int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.services), len(m.leases)
}

func TestLiveUnixSocketAndDisconnectCleanup(t *testing.T) {
	// Use a short 0700 temp dir so macOS stays below the 103-byte sun_path limit
	// and Linux/macOS satisfy localipc's strict 0700 socket directory check.
	sockDir, err := os.MkdirTemp("", "mgb-")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(sockDir) })
	if err := os.Chmod(sockDir, 0o700); err != nil {
		t.Fatalf("Chmod(0700) failed: %v", err)
	}
	sockPath := filepath.Join(sockDir, "b.sock")
	h := newMockHandler()
	h.watchEvents = []WatchEvent{{Kind: "status", Status: &Status{NodeID: h.nodeID, Dataplane: DataplaneTUN}}}

	ln, err := Listen(ListenOptions{
		Path:        sockPath,
		Mode:        0o600,
		Permissions: DefaultUserPermissions(),
	})
	if err != nil {
		t.Fatalf("Listen(%s) failed: %v", sockPath, err)
	}
	srv := NewServer(h, DefaultUserPermissions())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	doneSrv := make(chan error, 1)
	go func() { doneSrv <- srv.Serve(ctx, ln) }()

	cli := NewSocketClient(sockPath)
	st, err := cli.Status(ctx)
	if err != nil {
		t.Fatalf("Status failed: %v", err)
	}
	if st.NodeIDFormatted != "e4a9 1c08 7b3d 2f10" || !st.HelperEnabled || len(st.Networks) != 1 {
		t.Fatalf("unexpected Status: %+v", st)
	}
	// Guarantee zero secret exposure in serialized wire status.
	rawJSON, _ := json.Marshal(st)
	if strings.Contains(string(rawJSON), "never-exposed-secret") {
		t.Fatalf("secret leaked in Status JSON: %s", rawJSON)
	}

	peers, err := cli.Resolve(ctx, ResolveQuery{MetaKey: "kyokai_legacy_id", MetaValue: "482916735"})
	if err != nil || len(peers) != 1 || peers[0].NodeIDFormatted != "1122 3344 5566 7788" {
		t.Fatalf("Resolve by meta failed: peers=%+v err=%v", peers, err)
	}

	svcSess, err := cli.RegisterServiceSession(ctx, ServiceRegistration{
		AppID:   "com.example.mygoapp",
		AppName: "MyGo Sample App",
		Service: "sample-peer",
		Port:    42891,
		Protos:  []string{"tcp"},
		Meta:    map[string]string{"proto": "v2"},
	})
	if err != nil {
		t.Fatalf("RegisterServiceSession failed: %v", err)
	}
	leaseSess, err := cli.AcquireLease(ctx, LeaseRequest{
		AppID:   "com.yuanzhe.androfuse",
		AppName: "AndroFuse",
		Reason:  "inbound-wakeup",
	})
	if err != nil {
		t.Fatalf("AcquireLease failed: %v", err)
	}
	if sc, lc := h.activeCounts(); sc != 1 || lc != 1 {
		t.Fatalf("expected 1 service & 1 lease active, got (%d, %d)", sc, lc)
	}

	// Abruptly close underlying connections (simulating process crash) and verify auto-cleanup.
	_ = svcSess.conn.Close()
	_ = leaseSess.conn.Close()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sc, lc := h.activeCounts(); sc == 0 && lc == 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sc, lc := h.activeCounts(); sc != 0 || lc != 0 {
		t.Fatalf("expected auto-cleanup after EOF, still active (%d, %d)", sc, lc)
	}

	// Verify Watch stream delivery and cancellation.
	wctx, wcancel := context.WithCancel(ctx)
	var gotEv WatchEvent
	errCh := make(chan error, 1)
	go func() {
		errCh <- cli.Watch(wctx, func(ev WatchEvent) {
			gotEv = ev
			wcancel()
		})
	}()
	if err := <-errCh; !errors.Is(err, context.Canceled) {
		t.Fatalf("Watch ended with %v, want context.Canceled", err)
	}
	if gotEv.Kind != "status" || gotEv.Status == nil || gotEv.Status.Dataplane != DataplaneTUN {
		t.Fatalf("unexpected Watch event: %+v", gotEv)
	}

	cancel()
	if err := <-doneSrv; err != nil {
		t.Fatalf("Serve returned error: %v", err)
	}
}

func TestHijackSOCKS5InboundAndForwardOverPipe(t *testing.T) {
	h := newMockHandler()
	srv := NewServer(h, DefaultUserPermissions())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pipeDial := func(_ context.Context) (net.Conn, error) {
		cli, serverConn := net.Pipe()
		go srv.ServeConn(ctx, serverConn, Caller{UID: 10200, AppID: "com.yuanzhe.androfuse", TrustedAndroid: true})
		return cli, nil
	}
	cli := NewClient(pipeDial)

	// 1. SOCKS5 hijack.
	sconn, err := cli.OpenSOCKS5(ctx)
	if err != nil {
		t.Fatalf("OpenSOCKS5 failed: %v", err)
	}
	_, _ = sconn.Write([]byte("raw-bytes"))
	buf := make([]byte, 32)
	n, err := sconn.Read(buf)
	_ = sconn.Close()
	if err != nil || string(buf[:n]) != "socks5:raw-bytes" {
		t.Fatalf("OpenSOCKS5 hijack got %q (err=%v)", string(buf[:n]), err)
	}

	// 2. ListenInbound net.Listener wrapper.
	remoteID, _ := nodeid.Parse("aaaa bbbb cccc dddd")
	h.inboundCh <- struct {
		hdr  ForwardHeader
		data string
	}{
		hdr: ForwardHeader{
			Service:      "androfuse",
			Proto:        "tcp",
			LocalPort:    5555,
			RemoteAddr:   "10.126.126.8:44321",
			RemoteNodeID: remoteID,
			NetworkID:    "et-1",
		},
		data: "inbound-hello",
	}
	inLn := cli.ListenInbound(ctx, ListenRequest{AppID: "com.yuanzhe.androfuse", Service: "androfuse", Port: 5555, Proto: "tcp"})
	defer inLn.Close()
	inConn, err := inLn.Accept()
	if err != nil {
		t.Fatalf("ListenInbound.Accept failed: %v", err)
	}
	payload, _ := io.ReadAll(inConn)
	_ = inConn.Close()
	if string(payload) != "inbound-hello" || inConn.RemoteAddr().String() != "10.126.126.8:44321" {
		t.Fatalf("inbound stream got (%q, %s)", string(payload), inConn.RemoteAddr())
	}

	// 3. Explicit OpenForward.
	fconn, fhdr, err := cli.OpenForward(ctx, ForwardHeader{
		Service:    "sample-peer",
		Proto:      "tcp",
		LocalPort:  42891,
		RemoteAddr: "100.64.0.9:51234",
	})
	if err != nil {
		t.Fatalf("OpenForward failed: %v", err)
	}
	fPayload, _ := io.ReadAll(fconn)
	_ = fconn.Close()
	if string(fPayload) != "fwd:sample-peer" || fhdr.Service != "sample-peer" {
		t.Fatalf("OpenForward got (%q, %+v)", string(fPayload), fhdr)
	}
}

func TestProtocolDefaultDenyAndValidation(t *testing.T) {
	h := newMockHandler()
	srv := NewServer(h, DefaultUserPermissions())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	sendRaw := func(raw string) Response {
		cli, sconn := net.Pipe()
		go srv.ServeConn(ctx, sconn, Caller{TrustedAndroid: true})
		defer cli.Close()
		_, _ = cli.Write([]byte(raw + "\n"))
		dec := json.NewDecoder(cli)
		var resp Response
		if err := dec.Decode(&resp); err != nil {
			t.Fatalf("Decode response for %q: %v", raw, err)
		}
		return resp
	}

	if r := sendRaw(`{"protocol":"mygo-netbridge/v1","version":1,"op":"admin.delete_all"}`); r.OK || r.Code != CodeForbidden {
		t.Fatalf("unknown op should be denied with forbidden, got %+v", r)
	}
	if r := sendRaw(`{"protocol":"wrong","version":1,"op":"status"}`); r.OK || r.Code != CodeInvalid {
		t.Fatalf("wrong protocol should fail with invalid, got %+v", r)
	}
	if r := sendRaw(`{"protocol":"mygo-netbridge/v1","version":1,"op":"service.register","service":{"app_id":"a","service":"s","port":0}}`); r.OK || r.Code != CodeInvalid {
		t.Fatalf("zero port service should fail with invalid, got %+v", r)
	}
}
