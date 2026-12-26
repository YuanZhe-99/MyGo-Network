package endpoints

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

// TestRankedOverlappingNetworks checks that active affinity cannot invent a third route.
func TestRankedOverlappingNetworks(t *testing.T) {
	const addr = "192.168.1.2:443"
	p := PeerEndpoints{ActiveAddr: addr, Online: true, ManualAddrs: []string{"manual.example:443"}, Remote: []netaddr.Endpoint{
		{Addr: addr, NetworkID: "b"}, {Addr: addr, NetworkID: "a"}, {Addr: addr, NetworkID: "a"},
	}}
	for _, got := range [][]Candidate{p.Ranked(), p.Effective()} {
		if len(got) != 3 || got[0].Tier != TierLocalManual || got[1].NetworkID != "a" || got[2].NetworkID != "b" {
			t.Fatalf("routes = %+v", got)
		}
	}
	p.ManualAddrs = []string{addr}
	if got := p.Ranked(); len(got) != 3 || got[0].Tier != TierLocalManual {
		t.Fatalf("manual overlap = %+v", got)
	}
}

// TestProbeParallelSingleDeadline checks the default deadline even for a stuck probe.
func TestProbeParallelSingleDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		returned := make(chan struct{})
		_, err := ProbeParallel(t.Context(), []Candidate{{}}, ProbeOptions{}, func(ctx context.Context, _ Candidate) (int, int, error) {
			defer close(returned)
			if _, ok := ctx.Deadline(); !ok {
				t.Error("missing deadline")
			}
			time.Sleep(2 * DefaultProbeTimeout)
			return 1, 1, nil
		})
		if !errors.Is(err, context.DeadlineExceeded) || time.Since(start) != DefaultProbeTimeout {
			t.Fatalf("elapsed %v, err %v", time.Since(start), err)
		}
		<-returned // Let the deliberately uncooperative callback exit inside this bubble.
	})
}

// TestProbeParallelCancellation checks cancellation with a successful provisional winner.
func TestProbeParallelCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		discarded := make(chan int, 2)
		policy := ProbePolicy[int]{Discard: func(v int) { discarded <- v }}
		_, err := ProbeParallelWithPolicy(ctx, []Candidate{{Tier: TierLocalManual}, {Tier: TierAuto}}, ProbeOptions{}, policy, func(_ context.Context, c Candidate) (int, int, error) {
			if c.Tier == TierLocalManual {
				time.Sleep(time.Millisecond)
				cancel()
				time.Sleep(time.Second)
			}
			return c.Tier, 1, nil
		})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v", err)
		}
		if <-discarded != TierAuto || <-discarded != TierLocalManual {
			t.Fatal("lost pending or late value")
		}
	})
}

// TestProbeParallelLimits checks bounded attempts, path budgets and manual precedence.
func TestProbeParallelLimits(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cands := make([]Candidate, 100)
		cands[98] = Candidate{NetworkID: "other"}
		cands[99] = Candidate{Tier: TierLocalManual}
		var active, calls, manual atomic.Int32
		policy := ProbePolicy[int]{MaxCandidates: 3, AttemptTimeout: time.Second}
		out, err := ProbeParallelWithPolicy(t.Context(), cands, ProbeOptions{}, policy, func(ctx context.Context, c Candidate) (int, int, error) {
			if active.Add(1) > 2 {
				t.Error("too many concurrent probes")
			}
			defer active.Add(-1)
			calls.Add(1)
			if c.Tier == TierLocalManual {
				manual.Add(1)
			}
			<-ctx.Done()
			return 0, 0, ctx.Err()
		})
		if !errors.Is(err, context.DeadlineExceeded) || calls.Load() != 3 || manual.Load() != 1 || len(out.Results) != 3 || out.Results[2].NetworkID != "other" {
			t.Fatalf("calls %d, results %+v, err %v", calls.Load(), out.Results, err)
		}
		if cands[0].Tier != 0 || cands[99].Tier != TierLocalManual {
			t.Fatal("modified caller candidates")
		}
	})
}

// TestProbeParallelSerialFallback rejects stale successes and stops before lower tiers.
func TestProbeParallelSerialFallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var discarded []int
		policy := ProbePolicy[int]{MaxConcurrent: 1, AttemptTimeout: time.Second, Discard: func(v int) { discarded = append(discarded, v) }}
		cands := []Candidate{{Tier: TierAuto}, {Tier: TierPeerManual}, {Tier: TierLocalManual}}
		out, err := ProbeParallelWithPolicy(t.Context(), cands, ProbeOptions{}, policy, func(ctx context.Context, c Candidate) (int, int, error) {
			if c.Tier == TierLocalManual {
				<-ctx.Done()
			}
			if c.Tier == TierAuto {
				t.Error("started a lower tier after success")
			}
			return c.Tier, 1, nil
		})
		if err != nil || out.Value != TierPeerManual || len(discarded) != 1 || discarded[0] != TierLocalManual {
			t.Fatalf("outcome %+v, discarded %v, err %v", out, discarded, err)
		}
	})
}

// TestProbeParallelFatalDiscard checks that a fatal result revokes a provisional success.
func TestProbeParallelFatalDiscard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		fatal := errors.New("fatal")
		opts := ProbeOptions{IsFatal: func(err error) bool { return errors.Is(err, fatal) }}
		discarded := make(chan int, 2)
		policy := ProbePolicy[int]{Discard: func(v int) { discarded <- v }}
		out, err := ProbeParallelWithPolicy(t.Context(), []Candidate{{Tier: TierLocalManual}, {Tier: TierAuto}}, opts, policy, func(_ context.Context, c Candidate) (int, int, error) {
			if c.Tier == TierLocalManual {
				time.Sleep(time.Millisecond)
				return c.Tier, 0, fatal
			}
			return c.Tier, 1, nil
		})
		if !errors.Is(err, fatal) || out.Value != 0 || len(discarded) != 2 {
			t.Fatalf("outcome %+v, err %v", out, err)
		}
		first, second := <-discarded, <-discarded
		if first == second {
			t.Fatalf("duplicate disposal of %d", first)
		}
	})
}

// TestProbeParallelDiscard checks ownership of failed, replaced and winning streams.
func TestProbeParallelDiscard(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var streams [3]net.Conn
		for i := range streams {
			a, b := net.Pipe()
			defer a.Close()
			defer b.Close()
			streams[i] = a
		}
		policy := ProbePolicy[net.Conn]{Discard: func(c net.Conn) { _ = c.Close() }}
		out, err := ProbeParallelWithPolicy(t.Context(), []Candidate{{Addr: "failed"}, {Addr: "slow"}, {Addr: "fast"}}, ProbeOptions{}, policy, func(_ context.Context, c Candidate) (net.Conn, int, error) {
			switch c.Addr {
			case "failed":
				return streams[0], 0, errors.New("failed")
			case "slow":
				return streams[1], 20, nil
			}
			time.Sleep(time.Millisecond)
			return streams[2], 1, nil
		})
		if err != nil || out.Value != streams[2] {
			t.Fatalf("winner %v, err %v", out.Winner, err)
		}
		for i, c := range streams {
			if open := c.SetDeadline(time.Time{}) == nil; open != (i == 2) {
				t.Fatalf("stream %d open = %v", i, open)
			}
		}
	})
}

// testPortStore models an atomic port update with injectable failures.
type testPortStore struct {
	port             uint16
	loadErr, saveErr error
	saves            int
}

// LoadPort returns the last committed port.
func (s *testPortStore) LoadPort() (uint16, error) { return s.port, s.loadErr }

// SavePort preserves the previous value on failure.
func (s *testPortStore) SavePort(port uint16) error {
	s.saves++
	if s.saveErr == nil {
		s.port = port
	}
	return s.saveErr
}

// TestListenStoredTCP checks listener ownership and rollback across readiness and save failures.
func TestListenStoredTCP(t *testing.T) {
	const host = "127.0.0.1"
	old, port, err := ListenDynamicTCP(host, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()
	t.Run("bind", func(t *testing.T) {
		s := &testPortStore{port: port}
		ln, p, err := ListenStoredTCP("[", 0, s, func(net.Listener) error { t.Error("ready after bind failure"); return nil })
		if ln != nil {
			defer ln.Close()
		}
		if err == nil || ln != nil || p != 0 || s.saves != 0 || s.port != port {
			t.Fatalf("port %d, store %+v, err %v", p, s, err)
		}
	})
	failure := errors.New("rejected")
	for _, stage := range []string{"load", "ready", "save", "success"} {
		t.Run(stage, func(t *testing.T) {
			s := &testPortStore{port: port}
			if stage == "load" {
				s.loadErr = failure
			}
			if stage == "save" {
				s.saveErr = failure
			}
			var held net.Listener
			ln, p, err := ListenStoredTCP(host, 0, s, func(l net.Listener) error {
				held = l
				if s.saves != 0 {
					t.Fatal("saved before ready")
				}
				if other, e := net.Listen("tcp", l.Addr().String()); e == nil {
					other.Close()
					t.Fatal("port not held")
				}
				if stage == "ready" {
					return failure
				}
				return nil
			})
			if ln != nil {
				defer ln.Close()
			}
			if stage == "success" {
				if err != nil || ln == nil || ln != held || p == 0 || p == port || p != s.port || s.saves != 1 {
					t.Fatalf("port %d, store %+v, err %v", p, s, err)
				}
				return
			}
			if !errors.Is(err, failure) || ln != nil || p != 0 || s.port != port || (stage == "load") != (held == nil) || (stage == "save") != (s.saves == 1) {
				t.Fatalf("port %d, store %+v, err %v", p, s, err)
			}
			if held != nil && !errors.Is(held.Close(), net.ErrClosed) {
				t.Fatal("listener leaked")
			}
		})
	}
}
