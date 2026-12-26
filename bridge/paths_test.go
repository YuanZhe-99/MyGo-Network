package bridge

import "testing"

// TestPathSnapshotOwnership prevents status comparison and subscribers from mutating the published state.
func TestPathSnapshotOwnership(t *testing.T) {
	x := []PeerRecord{{Paths: []PeerPath{{NetworkID: "one", IPv4: "10.0.0.2", Services: []ServiceRegistration{{Service: "sync", Port: 4321, Meta: map[string]string{"key": "value"}}}}}}}
	y := clonePeerRecords(x)
	y[0].Paths[0].RTTMs = 100
	if !samePeerRoutes(x, y) || x[0].Paths[0].RTTMs != 0 {
		t.Fatal("volatile path metric affected topology")
	}
	y[0].Paths[0].Services[0].Meta["key"] = "other"
	if samePeerRoutes(x, y) || x[0].Paths[0].Services[0].Meta["key"] != "value" {
		t.Fatal("service metadata shared")
	}
}
