package peerdisc_test

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/landisc"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
)

// TestSnapshotWithdrawalAndEndpointEvidence checks the lifetime and scope of evidence.
func TestSnapshotWithdrawalAndEndpointEvidence(t *testing.T) {
	id, _ := nodeid.Parse("fedc ba98 7654 3210")
	now := time.Now()
	e := peerdisc.New(peerdisc.Config{Service: "sync", Now: func() time.Time { return now }})
	in := peerdisc.Input{BridgePeers: []bridge.PeerRecord{{NodeID: id, SameHostVerified: true, IPv4s: []string{"10.0.0.2"}, Services: []bridge.ServiceRegistration{{Service: "sync", Port: 5001}}}}, LANPeers: []landisc.Peer{{NodeID: id, Host: "192.168.1.2", Port: 5002, Service: "sync"}, {NodeID: id, Host: "192.168.1.2", Port: 5003, Service: "other"}}}
	e.BuildSnapshot(in)
	eps, err := e.ResolveNodeID(t.Context(), id, nil, in)
	if err != nil || len(eps) != 2 {
		t.Fatalf("endpoints %v, %v", eps, err)
	}
	for _, ep := range eps {
		if ep.Port == 5003 || ep.Port == 5002 && (ep.Verified || ep.Evidence != peerdisc.EvidenceHint) {
			t.Fatalf("incorrect evidence %+v", ep)
		}
	}
	if _, err = e.ResolveNodeID(t.Context(), id, nil, peerdisc.Input{}); !errors.Is(err, peerdisc.ErrPeerNotFound) {
		t.Fatalf("withdrawal returned %v", err)
	}
	now = now.Add(peerdisc.DefaultPositiveCacheTTL)
	if len(e.LastSnapshot().Peers) != 0 {
		t.Fatal("expired snapshot")
	}
	e.BuildSnapshot(in)
	e.InvalidateCache()
	if len(e.LastSnapshot().Peers) != 0 {
		t.Fatal("invalidated snapshot")
	}
}

// TestBridgeActivityAndPortRecovery exercises a real serialized targeted refresh.
func TestBridgeActivityAndPortRecovery(t *testing.T) {
	id, _ := nodeid.Parse("fedc ba98 7654 3210")
	record := func(port uint16) bridge.PeerRecord {
		return bridge.PeerRecord{NodeID: id, SameHostVerified: true, IPv4s: []string{"10.0.0.2"}, Services: []bridge.ServiceRegistration{{Service: "sync", Port: port}}}
	}
	h := &mockResolveHandler{servicePeers: []bridge.PeerRecord{record(5002)}}
	srv := bridge.NewServer(h, bridge.DefaultUserPermissions())
	var calls atomic.Int32
	cli := bridge.NewClient(func(context.Context) (net.Conn, error) {
		calls.Add(1)
		c, s := net.Pipe()
		go srv.ServeConn(t.Context(), s, bridge.Caller{TrustedAndroid: true})
		return c, nil
	})
	e := peerdisc.New(peerdisc.Config{Service: "sync", BridgeClient: cli})
	for _, client := range []*bridge.Client{nil, cli} {
		e.SetSuspended(true)
		_, _ = e.ResolveNodeID(t.Context(), id, client, peerdisc.Input{})
		e.SetSuspended(false)
		_, _ = e.ResolveNodeID(t.Context(), id, client, peerdisc.Input{DisableBridge: true})
		_, _ = e.ResolveNodeID(t.Context(), id, client, peerdisc.Input{PassiveOnly: true})
	}
	if calls.Load() != 0 {
		t.Fatal("unauthorized IPC")
	}
	in := peerdisc.Input{BridgePeers: []bridge.PeerRecord{record(5001)}}
	old, err := e.ResolveNodeID(t.Context(), id, nil, peerdisc.Input{BridgePeers: in.BridgePeers, PassiveOnly: true})
	if err != nil || len(old) != 1 {
		t.Fatalf("initial resolution %v %v", old, err)
	}
	eps, err := e.ResolveAfterFailure(t.Context(), id, nil, in, old)
	if err != nil || len(eps) != 1 || eps[0].Port != 5002 || calls.Load() != 1 {
		t.Fatalf("retry %v, %v, calls %d", eps, err, calls.Load())
	}
	passive := in
	passive.PassiveOnly = true
	if eps, err = e.ResolveNodeID(t.Context(), id, nil, passive); len(eps) != 0 || !errors.Is(err, peerdisc.ErrPeerNotFound) {
		t.Fatalf("failed path reused %v, %v", eps, err)
	}
	eps, err = e.ResolveNodeID(t.Context(), id, nil, in)
	if err != nil || len(eps) != 1 || eps[0].Port != 5002 {
		t.Fatalf("stale registration blocked refresh %v, %v", eps, err)
	}
	empty := bridge.NewServer(&mockResolveHandler{}, bridge.DefaultUserPermissions())
	withdrawn := bridge.NewClient(func(context.Context) (net.Conn, error) {
		c, s := net.Pipe()
		go empty.ServeConn(t.Context(), s, bridge.Caller{TrustedAndroid: true})
		return c, nil
	})
	e.InvalidateCache()
	if eps, err = e.ResolveNodeID(t.Context(), id, withdrawn, in); len(eps) != 0 || !errors.Is(err, peerdisc.ErrPeerNotFound) {
		t.Fatalf("withdrawn path reused %v, %v", eps, err)
	}
}

// TestDynamicPortSupersedesPositiveCache keeps a saved port from hiding a new advertisement.
func TestDynamicPortSupersedesPositiveCache(t *testing.T) {
	id, _ := nodeid.Parse("fedc ba98 7654 3210")
	var calls atomic.Int32
	e := peerdisc.New(peerdisc.Config{
		Service: "sync", DefaultPorts: []uint16{5001},
		ProbeEndpoint: func(context.Context, func(context.Context, string, string) (net.Conn, error), string) (peerdisc.ProbedIdentity, error) {
			calls.Add(1)
			return peerdisc.ProbedIdentity{NodeID: id, Service: "sync"}, nil
		},
	})
	in := peerdisc.Input{StandalonePeers: []peerdisc.StandalonePeer{{
		NetworkID: "one", IPv4: "10.0.0.2", Ports: []uint16{5001},
		Hostname: peerdisc.FormatMeshHostname("sync", id.Hex(), 5001),
	}}}
	e.Refresh(t.Context(), in)
	in.StandalonePeers[0].Hostname = peerdisc.FormatMeshHostname("sync", id.Hex(), 5002)
	eps, err := e.ResolveNodeID(t.Context(), id, nil, in)
	if err != nil || len(eps) != 1 || eps[0].Port != 5002 || eps[0].Evidence != peerdisc.EvidenceService || calls.Load() != 2 {
		t.Fatalf("updated port %v, %v, calls %d", eps, err, calls.Load())
	}
}

// TestProcessProbeLimit checks concurrent refreshes on independent engines.
func TestProcessProbeLimit(t *testing.T) {
	var running, peak, calls atomic.Int32
	var wg sync.WaitGroup
	gate := make(chan struct{})
	ready := make(chan struct{}, 12)
	for range 12 {
		e := peerdisc.New(peerdisc.Config{DefaultPorts: []uint16{5001}, ProbeEndpoint: func(ctx context.Context, _ func(context.Context, string, string) (net.Conn, error), _ string) (peerdisc.ProbedIdentity, error) {
			calls.Add(1)
			n := running.Add(1)
			defer running.Add(-1)
			for {
				prev := peak.Load()
				if n <= prev || peak.CompareAndSwap(prev, n) {
					break
				}
			}
			ready <- struct{}{}
			select {
			case <-gate:
			case <-ctx.Done():
			}
			return peerdisc.ProbedIdentity{}, errors.New("unreachable")
		}})
		wg.Go(func() {
			e.Refresh(t.Context(), peerdisc.Input{StandalonePeers: []peerdisc.StandalonePeer{{IPv4: "10.0.0.2"}}})
		})
	}
	for range peerdisc.DefaultMaxConcurrency {
		select {
		case <-ready:
		case <-time.After(3 * time.Second):
			close(gate)
			wg.Wait()
			t.Fatal("missing probes")
		}
	}
	close(gate)
	wg.Wait()
	if calls.Load() != 12 || peak.Load() > peerdisc.DefaultMaxConcurrency {
		t.Fatalf("calls %d, peak %d", calls.Load(), peak.Load())
	}
}

// TestLastWaiterCancellation checks that cancellation never seeds a negative cache entry.
func TestLastWaiterCancellation(t *testing.T) {
	started, stopped := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	e := peerdisc.New(peerdisc.Config{DefaultPorts: []uint16{5001}, ProbeEndpoint: func(ctx context.Context, _ func(context.Context, string, string) (net.Conn, error), _ string) (peerdisc.ProbedIdentity, error) {
		if calls.Add(1) == 1 {
			close(started)
			<-ctx.Done()
			close(stopped)
		}
		return peerdisc.ProbedIdentity{}, context.Canceled
	}})
	in := peerdisc.Input{StandalonePeers: []peerdisc.StandalonePeer{{IPv4: "10.0.0.2"}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() { e.Refresh(ctx, in); close(done) }()
	for _, ch := range []chan struct{}{started, stopped, done} {
		select {
		case <-ch:
			cancel()
		case <-time.After(3 * time.Second):
			t.Fatal("cancellation stalled")
		}
	}
	e.Refresh(t.Context(), in)
	if calls.Load() != 2 {
		t.Fatal("cancelled probe suppressed retry")
	}
}

// TestProbeScopeAndPermission checks isolation for identical addresses and unknown peers.
func TestProbeScopeAndPermission(t *testing.T) {
	id, _ := nodeid.Parse("fedc ba98 7654 3210")
	var calls atomic.Int32
	e := peerdisc.New(peerdisc.Config{Service: "sync", DefaultPorts: []uint16{5001}, ProbeEndpoint: func(context.Context, func(context.Context, string, string) (net.Conn, error), string) (peerdisc.ProbedIdentity, error) {
		calls.Add(1)
		return peerdisc.ProbedIdentity{NodeID: id, Service: "sync"}, nil
	}})
	in := peerdisc.Input{BridgePeers: []bridge.PeerRecord{{IPv4s: []string{"10.0.0.2"}, NetworkIDs: []string{"one"}}}}
	_, _ = e.ResolveNodeID(t.Context(), id, nil, in)
	if calls.Load() != 0 {
		t.Fatal("automatic sweep")
	}
	e.Refresh(t.Context(), in)
	in.BridgePeers[0].NetworkIDs = []string{"two"}
	if len(e.BuildSnapshot(in).Peers) != 0 {
		t.Fatal("probe crossed networks")
	}
	e.Refresh(t.Context(), in)
	if calls.Load() != 2 {
		t.Fatalf("calls %d", calls.Load())
	}
}

// TestPermitAndIdentityConflict enforces activity permission and rejects mismatched identities.
func TestPermitAndIdentityConflict(t *testing.T) {
	id, _ := nodeid.Parse("fedc ba98 7654 3210")
	other, _ := nodeid.Parse("abcd ef01 2345 6789")
	var permitted atomic.Bool
	var calls atomic.Int32
	e := peerdisc.New(peerdisc.Config{Service: "sync", AllowActive: permitted.Load, ProbeEndpoint: func(context.Context, func(context.Context, string, string) (net.Conn, error), string) (peerdisc.ProbedIdentity, error) {
		if calls.Add(1) == 1 {
			return peerdisc.ProbedIdentity{NodeID: other, AppAuthenticated: true}, nil
		}
		return peerdisc.ProbedIdentity{NodeID: id, Service: "sync", AppAuthenticated: true}, nil
	}})
	in := peerdisc.Input{StandalonePeers: []peerdisc.StandalonePeer{{Hostname: peerdisc.FormatMeshHostname("sync", id.Hex(), 5001), IPv4: "10.0.0.2"}}}
	e.Refresh(t.Context(), in)
	eps, err := e.ResolveNodeID(t.Context(), id, nil, in)
	if calls.Load() != 0 || err != nil || len(eps) != 1 || eps[0].Verified {
		t.Fatalf("passive %v, %v", eps, err)
	}
	permitted.Store(true)
	if eps, err = e.ResolveNodeID(t.Context(), id, nil, in); len(eps) != 0 || !errors.Is(err, peerdisc.ErrPeerNotFound) {
		t.Fatalf("identity conflict %v, %v", eps, err)
	}
	e.InvalidateCache()
	if eps, err = e.ResolveNodeID(t.Context(), id, nil, in); err != nil || len(eps) != 1 || !eps[0].Verified || eps[0].Evidence != peerdisc.EvidenceApplication {
		t.Fatalf("application evidence %v, %v", eps, err)
	}
}
