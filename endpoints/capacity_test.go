package endpoints

import (
	"fmt"
	"slices"
	"testing"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

// TestCapacityRanking checks the cap after deduplication, ranking and network selection.
func TestCapacityRanking(t *testing.T) {
	var remote []netaddr.Endpoint
	for i := range 24 {
		remote = append(remote, netaddr.Endpoint{Addr: fmt.Sprintf("10.0.1.%d:443", i+1), NetworkID: "one", Reachable: true, RTTMs: i + 1})
	}
	remote = append(remote, netaddr.Endpoint{Addr: "preferred.invalid:443", Source: netaddr.SourcePeerManual},
		netaddr.Endpoint{Addr: remote[0].Addr, NetworkID: "two"},
		netaddr.Endpoint{Addr: "10.0.1.25:443", NetworkID: "one", Reachable: true, RTTMs: 1})
	var first []Candidate
	for range 2 {
		ranked := (PeerEndpoints{Remote: remote, ActiveAddr: "10.0.1.24:443"}).Ranked()
		if len(ranked) != 24 || ranked[0].Tier != TierPeerManual || !slices.ContainsFunc(ranked, func(c Candidate) bool { return c.NetworkID == "two" }) || !slices.ContainsFunc(ranked, func(c Candidate) bool { return c.Addr == "10.0.1.25:443" }) {
			t.Error("lost a manual, alternate-network or better route")
		}
		if first != nil && !slices.Equal(first, ranked) {
			t.Error("candidate selection depends on input order")
		}
		first = ranked
		slices.Reverse(remote)
	}
}
