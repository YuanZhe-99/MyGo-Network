package peerdisc

import (
	"context"
	"net"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// TestSharedProbeCancellation checks independent waiters and generation cancellation.
func TestSharedProbeCancellation(t *testing.T) {
	id, _ := nodeid.Parse("fedc ba98 7654 3210")
	var calls atomic.Int32
	stopped := make(chan struct{}, 2)
	e := New(Config{Service: "sync", ProbeTimeout: 10 * time.Second, ProbeEndpoint: func(ctx context.Context, _ func(context.Context, string, string) (net.Conn, error), _ string) (ProbedIdentity, error) {
		calls.Add(1)
		<-ctx.Done()
		stopped <- struct{}{}
		return ProbedIdentity{NodeID: id}, nil
	}})
	in := Input{StandalonePeers: []StandalonePeer{{Hostname: FormatMeshHostname("sync", id.Hex(), 5001), IPv4: "10.0.0.2"}}}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{}, 2)
	go func() { e.Refresh(ctx, in); done <- struct{}{} }()
	go func() { _, _ = e.ResolveNodeID(t.Context(), id, nil, in); done <- struct{}{} }()
	timeout := time.After(3 * time.Second)
	for {
		e.mu.RLock()
		n := 0
		for _, f := range e.flights {
			n = len(f.waiters)
		}
		e.mu.RUnlock()
		if n == 2 && calls.Load() == 1 {
			break
		}
		select {
		case <-timeout:
			t.Fatal("requests did not join")
		default:
			runtime.Gosched()
		}
	}
	cancel()
	select {
	case <-done:
	case <-timeout:
		t.Fatal("waiter did not exit")
	}
	select {
	case <-stopped:
		t.Fatal("shared probe cancelled")
	default:
	}
	e.InvalidateCache()
	select {
	case <-stopped:
	case <-timeout:
		t.Fatal("probe survived invalidation")
	}
	select {
	case <-done:
	case <-timeout:
		t.Fatal("resolve survived invalidation")
	}
	previous := e.LastSnapshot()
	current := e.BuildSnapshot(in)
	if len(previous.Peers) != 0 || len(current.Peers) != 1 || current.Peers[0].ProbedVerified {
		t.Fatal("stale generation published")
	}
}

// TestCacheCapacity bounds a burst of unexpired entries.
func TestCacheCapacity(t *testing.T) {
	e := New(Config{})
	now := time.Now()
	for i := 0; i < 600; i++ {
		e.storeCacheLocked(probeKey{addr: strconv.Itoa(i)}, probeCacheEntry{expiresAt: now.Add(time.Minute)})
	}
	if len(e.probeCache) != 512 {
		t.Fatalf("cache size %d", len(e.probeCache))
	}
}
