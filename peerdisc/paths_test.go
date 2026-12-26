package peerdisc_test

import (
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/landisc"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
	"github.com/YuanZhe-99/MyGo-Network/peerdisc"
	"testing"
	"time"
)

// TestIPv6OnlyResolution preserves a LAN AAAA record without requiring IPv4.
func TestIPv6OnlyResolution(t *testing.T) {
	id, _ := nodeid.Parse("abcde12345678900")
	e := peerdisc.New(peerdisc.Config{Service: "sync"})
	defer e.Close()
	eps, err := e.ResolveNodeID(t.Context(), id, nil, peerdisc.Input{PassiveOnly: true, LANPeers: []landisc.Peer{{NodeID: id, Service: "sync", Port: 12345, IPv6s: []string{"fd12::45", "fe80::1", "fd4d:7947:6f00::2"}}}})
	if err != nil || len(eps) != 1 || eps[0].Addr != "[fd12::45]:12345" {
		t.Fatalf("IPv6 resolution: %v %v", eps, err)
	}
}

// TestShortLANLease invalidates display snapshots when the first advertised address expires.
func TestShortLANLease(t *testing.T) {
	now := time.Now()
	e := peerdisc.New(peerdisc.Config{Service: "sync", Now: func() time.Time { return now }})
	defer e.Close()
	expiry := now.Add(time.Second)
	in := peerdisc.Input{LANPeers: []landisc.Peer{{NodeID: nodeid.NodeID{1}, Port: 45454, Service: "sync", IPv4s: []string{"192.168.3.9"}, ExpiresAt: expiry}}}
	s := e.BuildSnapshot(in)
	if len(s.Peers) != 1 || !s.ValidUntil.Equal(expiry) {
		t.Fatal("missing LAN lifetime")
	}
	now = expiry
	if len(e.LastSnapshot().Peers) != 0 || len(e.BuildSnapshot(in).Peers) != 0 {
		t.Fatal("expired address still visible")
	}
}

// TestScopedServiceResolution keeps identities on their registered ports for passive resolution.
func TestScopedServiceResolution(t *testing.T) {
	id, _ := nodeid.Parse("abcde12345678900")
	e := peerdisc.New(peerdisc.Config{Service: "sync"})
	defer e.Close()
	p := bridge.PeerRecord{NodeID: id, ScopedDomain: "box.home.mygo.internal", IPv4s: []string{"10.2.0.4"}, NetworkIDs: []string{"home"}}
	for i, label := range []string{"a", "b"} {
		p.Services = append(p.Services, bridge.ServiceRegistration{Service: "sync", Port: uint16(21000 + i), Meta: map[string]string{"instance": label}})
	}
	in := peerdisc.Input{PassiveOnly: true, BridgePeers: []bridge.PeerRecord{p}}
	eps, err := e.ResolveNodeID(nil, id, nil, in)
	if err != nil || len(eps) != 4 {
		t.Fatalf("expected IP and name per instance: %v %v", eps, err)
	}
	for _, ep := range eps {
		if ep.Meta["instance"] != map[uint16]string{21000: "a", 21001: "b"}[ep.Port] {
			t.Fatal("mixed registration", ep)
		}
	}
}

// TestPathAssociation rejects the Cartesian product of networks, addresses and ports.
func TestPathAssociation(t *testing.T) {
	id, _ := nodeid.Parse("abcde12345678900")
	service := func(port uint16) []bridge.ServiceRegistration {
		return []bridge.ServiceRegistration{{Service: "sync", Port: port}}
	}
	p := bridge.PeerRecord{NodeID: id, NetworkIDs: []string{"left", "right"}, IPv4s: []string{"10.1.1.1", "10.2.2.2"}, Services: service(5555)}
	e := peerdisc.New(peerdisc.Config{Service: "sync"})
	defer e.Close()
	in := peerdisc.Input{BridgePeers: []bridge.PeerRecord{p}, PassiveOnly: true}
	legacy, err := e.ResolveNodeID(t.Context(), id, nil, in)
	if err != nil || len(legacy) != 2 || legacy[0].NetworkID != "" || legacy[1].NetworkID != "" {
		t.Fatalf("invented route for old record: %v %v", legacy, err)
	}
	in.BridgePeers[0].Paths = []bridge.PeerPath{{NetworkID: "left", IPv4: "10.1.1.1", Services: service(21000)}, {NetworkID: "right", IPv4: "10.2.2.2", Services: service(22000)}}
	snap := e.BuildSnapshot(in)
	eps, err := e.ResolveNodeID(t.Context(), id, nil, in)
	if err != nil || len(eps) != 2 || len(snap.Peers) != 1 || len(snap.Peers[0].Endpoints) != 2 {
		t.Fatalf("unexpected paths %+v, %+v %v", snap, eps, err)
	}
	for _, ep := range eps {
		if ep.Addr != map[string]string{"left": "10.1.1.1:21000", "right": "10.2.2.2:22000"}[ep.NetworkID] {
			t.Fatalf("incorrect ownership %+v", ep)
		}
	}
}
