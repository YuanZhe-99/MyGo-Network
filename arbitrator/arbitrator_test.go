package arbitrator

import (
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netkey"
)

func TestArbitratorMatchDebounceAndLegacyFlag(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	arb := New(Options{
		Debounce: 3 * time.Second,
		Now:      func() time.Time { return now },
	})

	cfgs := []NetworkConfig{
		{ID: "app-home", Name: "home-net", Secret: "s3cr3t"},
		{ID: "app-work", Name: "work-net", Secret: "other"},
		{ID: "kyokai-legacy", Name: "home-net", Secret: "s3cr3t", KeepLegacyHostBroadcast: true},
	}
	homePub := netkey.EasyTierKey("home-net", "s3cr3t").PublicID()

	// 1. No hub initially -> all immediately RunStandalone (no debounce delay).
	ev0 := arb.Evaluate(cfgs, nil)
	for _, e := range ev0 {
		if e.Decision != RunStandalone || e.DebouncePending {
			t.Fatalf("initial offline eval unexpected: %+v", e)
		}
	}

	// 2. Hub connects matching home-net -> app-home delegates; app-work stays standalone;
	//    kyokai-legacy keeps standalone broadcast while noting HubMatched=true.
	hubOnline := &bridge.Status{
		Networks: []bridge.NetworkStatus{
			{ID: "hub-et-1", Kind: "easytier", Name: "home-net", PublicNetID: homePub, Connected: true},
		},
	}
	ev1 := arb.Evaluate(cfgs, hubOnline)
	if ev1[0].Decision != DelegatedToHub || !ev1[0].HubMatched || ev1[0].MatchedHubNetworkID != "hub-et-1" {
		t.Fatalf("ev1[0] = %+v, want DelegatedToHub", ev1[0])
	}
	if ev1[1].Decision != RunStandalone || ev1[1].HubMatched {
		t.Fatalf("ev1[1] = %+v, want RunStandalone unmatched", ev1[1])
	}
	if ev1[2].Decision != RunStandalone || !ev1[2].HubMatched || !ev1[2].LegacyBroadcastActive {
		t.Fatalf("ev1[2] = %+v, want legacy broadcast RunStandalone with HubMatched", ev1[2])
	}

	// 3. Hub disconnects -> app-home holds DelegatedToHub during 3s debounce window.
	ev2 := arb.Evaluate(cfgs, nil)
	if ev2[0].Decision != DelegatedToHub || !ev2[0].DebouncePending {
		t.Fatalf("at t=0 disconnect: %+v, want DelegatedToHub + DebouncePending", ev2[0])
	}
	now = now.Add(2500 * time.Millisecond)
	ev3 := arb.Evaluate(cfgs, nil)
	if ev3[0].Decision != DelegatedToHub || !ev3[0].DebouncePending {
		t.Fatalf("at t=2.5s disconnect: %+v, want DelegatedToHub + DebouncePending", ev3[0])
	}

	// 4. Hub reconnects before 3s expires -> debounce cancelled cleanly.
	ev4 := arb.Evaluate(cfgs, hubOnline)
	if ev4[0].Decision != DelegatedToHub || ev4[0].DebouncePending || !ev4[0].HubMatched {
		t.Fatalf("after reconnect: %+v, want clean DelegatedToHub", ev4[0])
	}

	// 5. Hub disconnects again and stays down for >= 3s -> falls back to RunStandalone.
	_ = arb.Evaluate(cfgs, nil)
	now = now.Add(3 * time.Second)
	ev5 := arb.Evaluate(cfgs, nil)
	if ev5[0].Decision != RunStandalone || ev5[0].DebouncePending {
		t.Fatalf("at t=3s disconnect: %+v, want RunStandalone", ev5[0])
	}
}

func TestArbitratorPrecomputedPublicNetID(t *testing.T) {
	now := time.Unix(1_700_000_100, 0)
	arb := New(Options{
		Debounce: 3 * time.Second,
		Now:      func() time.Time { return now },
	})

	precomputed := netkey.EasyTierKey("sealed-rust-net", "stays-inside-secrets-bin").PublicID()
	cfgs := []NetworkConfig{
		{
			ID:          "ffi-delegated",
			PublicNetID: "  " + precomputed + "  ",
		},
		{
			ID:                      "ffi-legacy",
			PublicNetID:             precomputed,
			KeepLegacyHostBroadcast: true,
		},
		{
			ID:          "ffi-unmatched",
			PublicNetID: "deadbeef000000000000000000000000",
		},
	}

	hubOnline := &bridge.Status{
		Networks: []bridge.NetworkStatus{
			{ID: "hub-et-ffi", Kind: "easytier", Name: "sealed-rust-net", PublicNetID: precomputed, Connected: true},
		},
	}

	ev1 := arb.Evaluate(cfgs, hubOnline)
	if ev1[0].Decision != DelegatedToHub || !ev1[0].HubMatched || ev1[0].PublicNetID != precomputed || ev1[0].MatchedHubNetworkID != "hub-et-ffi" {
		t.Fatalf("precomputed match failed: %+v", ev1[0])
	}
	if ev1[1].Decision != RunStandalone || !ev1[1].HubMatched || !ev1[1].LegacyBroadcastActive {
		t.Fatalf("precomputed legacy broadcast failed: %+v", ev1[1])
	}
	if ev1[2].Decision != RunStandalone || ev1[2].HubMatched {
		t.Fatalf("precomputed unmatched failed: %+v", ev1[2])
	}

	// Verify disconnect debounce also applies to precomputed PublicNetID configs.
	ev2 := arb.Evaluate(cfgs, nil)
	if ev2[0].Decision != DelegatedToHub || !ev2[0].DebouncePending {
		t.Fatalf("expected debounce pending on disconnect, got %+v", ev2[0])
	}
	now = now.Add(3 * time.Second)
	ev3 := arb.Evaluate(cfgs, nil)
	if ev3[0].Decision != RunStandalone || ev3[0].DebouncePending {
		t.Fatalf("expected RunStandalone after debounce expiry, got %+v", ev3[0])
	}
}
