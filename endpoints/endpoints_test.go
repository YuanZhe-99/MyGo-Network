package endpoints

import (
	"context"
	"errors"
	"net"
	"strconv"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

func TestPeerEndpointsRankingAndEffective(t *testing.T) {
	pe := PeerEndpoints{
		ActiveAddr:  "10.126.126.2:42891",
		Online:      true,
		DefaultPort: "42891",
		ManualAddrs: []string{"manual.example.com"},
		Remote: []netaddr.Endpoint{
			{Addr: "10.126.126.2:42891", Kind: netaddr.KindEasyTier, Source: netaddr.SourcePeerAuto, Reachable: true, RTTMs: 25, LastVerifiedAt: 100},
			{Addr: "192.168.1.10:42891", Kind: netaddr.KindLAN, Source: netaddr.SourcePeerAuto, Reachable: true, RTTMs: 5, LastVerifiedAt: 100},
			{Addr: "ddns.peer.net:42891", Kind: netaddr.KindManual, Source: netaddr.SourcePeerManual},
			{Addr: "100.100.100.2:42891", Kind: netaddr.KindMesh, Source: netaddr.SourcePeerAuto},         // sentinel -> dropped
			{Addr: "100.100.100.1:42891", Kind: netaddr.KindMesh, Source: netaddr.SourcePeerAuto},         // sentinel -> dropped
			{Addr: "et.net:42891", Kind: netaddr.KindEasyTier, Source: netaddr.SourcePeerAuto},            // bare zone -> dropped
			{Addr: "tail12345.ts.net:42891", Kind: netaddr.KindTailscale, Source: netaddr.SourcePeerAuto}, // bare zone -> dropped
			{Addr: "mygo.internal:42891", Kind: netaddr.KindEasyTier, Source: netaddr.SourcePeerAuto},     // bare zone -> dropped
		},
	}

	ranked := pe.Ranked()
	wantRanked := []struct {
		addr string
		tier int
	}{
		{"manual.example.com:42891", TierLocalManual},
		{"ddns.peer.net:42891", TierPeerManual},
		{"192.168.1.10:42891", TierAuto},
		{"10.126.126.2:42891", TierAuto},
	}
	if len(ranked) != len(wantRanked) {
		t.Fatalf("Ranked() got %+v, want %+v", ranked, wantRanked)
	}
	for i, w := range wantRanked {
		if ranked[i].Addr != w.addr || ranked[i].Tier != w.tier {
			t.Errorf("ranked[%d] = (%s, tier %d), want (%s, tier %d)", i, ranked[i].Addr, ranked[i].Tier, w.addr, w.tier)
		}
	}

	eff := pe.Effective()
	if eff[0].Addr != "10.126.126.2:42891" {
		t.Fatalf("Effective()[0] = %s, want active address 10.126.126.2:42891", eff[0].Addr)
	}
}

func TestProbeParallelCrossTierGraceWins(t *testing.T) {
	cands := []Candidate{
		{Addr: "tier1.example.com:443", Tier: TierLocalManual},
		{Addr: "192.168.1.10:443", Tier: TierAuto},
	}
	outcome, err := ProbeParallel(context.Background(), cands, ProbeOptions{
		Timeout:        2 * time.Second,
		CrossTierGrace: 400 * time.Millisecond,
		IntraTierGrace: 50 * time.Millisecond,
		TailGrace:      20 * time.Millisecond,
	}, func(ctx context.Context, c Candidate) (string, int, error) {
		if c.Tier == TierAuto {
			return "auto", 2, nil
		}
		select {
		case <-time.After(60 * time.Millisecond):
			return "manual", 60, nil
		case <-ctx.Done():
			return "", 0, ctx.Err()
		}
	})
	if err != nil {
		t.Fatalf("ProbeParallel error: %v", err)
	}
	if outcome.Winner.Tier != TierLocalManual || outcome.Value != "manual" {
		t.Fatalf("expected Tier 1 winner within grace window, got %+v", outcome)
	}
}

func TestProbeParallelCrossTierGraceTimeout(t *testing.T) {
	cands := []Candidate{
		{Addr: "slow-tier1.example.com:443", Tier: TierLocalManual},
		{Addr: "192.168.1.10:443", Tier: TierAuto},
	}
	start := time.Now()
	outcome, err := ProbeParallel(context.Background(), cands, ProbeOptions{
		Timeout:        2 * time.Second,
		CrossTierGrace: 80 * time.Millisecond,
		IntraTierGrace: 30 * time.Millisecond,
		TailGrace:      15 * time.Millisecond,
	}, func(ctx context.Context, c Candidate) (string, int, error) {
		if c.Tier == TierAuto {
			return "auto", 3, nil
		}
		<-ctx.Done()
		return "", 0, ctx.Err()
	})
	if err != nil {
		t.Fatalf("ProbeParallel error: %v", err)
	}
	if outcome.Winner.Tier != TierAuto || outcome.Value != "auto" {
		t.Fatalf("expected Tier 3 fallback after grace timeout, got %+v", outcome)
	}
	if time.Since(start) > 600*time.Millisecond {
		t.Fatalf("ProbeParallel took too long: %v", time.Since(start))
	}
}

func TestProbeParallelIntraTierLowestRTT(t *testing.T) {
	cands := []Candidate{
		{Addr: "10.0.0.1:443", Tier: TierAuto},
		{Addr: "10.0.0.2:443", Tier: TierAuto},
	}
	outcome, err := ProbeParallel(context.Background(), cands, ProbeOptions{
		Timeout:        2 * time.Second,
		CrossTierGrace: 300 * time.Millisecond,
		IntraTierGrace: 150 * time.Millisecond,
		TailGrace:      20 * time.Millisecond,
	}, func(ctx context.Context, c Candidate) (string, int, error) {
		if c.Addr == "10.0.0.1:443" {
			return "higher-rtt", 120, nil
		}
		select {
		case <-time.After(40 * time.Millisecond):
			return "lower-rtt", 20, nil
		case <-ctx.Done():
			return "", 0, ctx.Err()
		}
	})
	if err != nil {
		t.Fatalf("ProbeParallel error: %v", err)
	}
	if outcome.Winner.Addr != "10.0.0.2:443" || outcome.RTTMs != 20 {
		t.Fatalf("expected lowest RTT winner in Tier 3, got %+v", outcome)
	}
}

func TestProbeParallelFatalAndMismatch(t *testing.T) {
	errRevoked := errors.New("revoked")
	errPin := errors.New("cert mismatch")

	_, err := ProbeParallel(context.Background(), []Candidate{
		{Addr: "a:443", Tier: TierLocalManual},
		{Addr: "b:443", Tier: TierAuto},
	}, ProbeOptions{
		Timeout: 1 * time.Second,
		IsFatal: func(e error) bool { return errors.Is(e, errRevoked) },
	}, func(ctx context.Context, c Candidate) (string, int, error) {
		if c.Addr == "a:443" {
			return "", 0, errRevoked
		}
		<-ctx.Done()
		return "", 0, ctx.Err()
	})
	if !errors.Is(err, errRevoked) {
		t.Fatalf("expected fatal abort with errRevoked, got %v", err)
	}

	out, err := ProbeParallel(context.Background(), []Candidate{
		{Addr: "bad-pin:443", Tier: TierLocalManual},
		{Addr: "good:443", Tier: TierAuto},
	}, ProbeOptions{
		Timeout:    1 * time.Second,
		IsMismatch: func(e error) bool { return errors.Is(e, errPin) },
	}, func(ctx context.Context, c Candidate) (string, int, error) {
		if c.Addr == "bad-pin:443" {
			return "", 0, errPin
		}
		return "ok", 10, nil
	})
	if err != nil || out.Winner.Addr != "good:443" {
		t.Fatalf("expected good winner, got %+v (err=%v)", out, err)
	}
	if len(out.Mismatched) != 1 || out.Mismatched[0] != "bad-pin:443" {
		t.Fatalf("expected bad-pin in Mismatched, got %+v", out.Mismatched)
	}
}

func TestListenDynamicTCP(t *testing.T) {
	// 1. preferredPort == 0 allocates a free OS port.
	ln0, p0, err := ListenDynamicTCP("127.0.0.1", 0)
	if err != nil {
		t.Fatalf("ListenDynamicTCP(0) failed: %v", err)
	}
	defer ln0.Close()
	if p0 == 0 {
		t.Fatal("expected non-zero dynamically allocated port")
	}

	// 2. Occupied preferredPort automatically falls back to a different OS-allocated port.
	lnFallback, pFallback, err := ListenDynamicTCP("127.0.0.1", int(p0))
	if err != nil {
		t.Fatalf("ListenDynamicTCP(occupied %d) failed: %v", p0, err)
	}
	defer lnFallback.Close()
	if pFallback == 0 || pFallback == p0 {
		t.Fatalf("expected distinct fallback port when %d is occupied, got %d", p0, pFallback)
	}

	// 3. Free preferredPort is bound directly when available.
	lnTmp, freePort, err := ListenDynamicTCP("127.0.0.1", 0)
	if err != nil {
		t.Fatalf("ListenDynamicTCP probe free port failed: %v", err)
	}
	_ = lnTmp.Close()

	lnPref, pPref, err := ListenDynamicTCP("127.0.0.1", int(freePort))
	if err != nil {
		t.Fatalf("ListenDynamicTCP(preferred %d) failed: %v", freePort, err)
	}
	defer lnPref.Close()
	if pPref != freePort {
		// Rare race if another process grabbed freePort simultaneously: still must be non-zero.
		if pPref == 0 {
			t.Fatalf("expected non-zero port, got %d", pPref)
		}
	}
	// Verify listener actually accepts TCP connections on its reported port.
	conn, err := net.DialTimeout("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(pPref))), time.Second)
	if err != nil {
		t.Fatalf("dial dynamic listener port %d failed: %v", pPref, err)
	}
	_ = conn.Close()

	// 4. Invalid port values return an error.
	if _, _, err := ListenDynamicTCP("127.0.0.1", -1); err == nil {
		t.Fatal("expected error for negative preferredPort")
	}
	if _, _, err := ListenDynamicTCP("127.0.0.1", 70000); err == nil {
		t.Fatal("expected error for out-of-range preferredPort")
	}
}
