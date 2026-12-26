package bridge_test

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

// TestManagerCanceledWake checks both cold admission and renewal of a live grace period.
func TestManagerCanceledWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newManagerTestHub(bridge.DataplaneTUN)
		cli, _ := newPipeBridgeClient(t, h, nil)
		m := bridge.NewManager(bridge.ManagerConfig{Client: cli})
		defer m.Close()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		check := func() {
			t.Helper()
			if st, err := m.EnsureAwake(ctx); st != nil || !errors.Is(err, context.Canceled) {
				t.Fatal("canceled wake accepted")
			}
			synctest.Wait()
		}
		check()
		if !m.IsSuspended() || h.watchStarts.Load() != 0 {
			t.Fatal("canceled wake started a watch")
		}
		m.SetForeground(true)
		synctest.Wait()
		m.SetForeground(false)
		time.Sleep(bridge.DefaultIdleGrace - time.Millisecond)
		check()
		time.Sleep(time.Millisecond)
		synctest.Wait()
		if !m.IsSuspended() {
			t.Fatal("canceled wake extended grace")
		}
	})
}

// delayedStatusHub sends peers separately before the first live status.
type delayedStatusHub struct {
	*managerTestHub
	resume chan struct{}
}

// Watch holds back an unchanged status to exercise the freshness barrier.
func (h *delayedStatusHub) Watch(ctx context.Context, caller bridge.Caller, send func(bridge.WatchEvent) error) error {
	if err := send(bridge.WatchEvent{Kind: "peers", Peers: []bridge.PeerRecord{}}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-h.resume:
		return h.managerTestHub.Watch(ctx, caller, send)
	}
}

// TestManagerResumeNeedsStatus covers concurrent waiters and a peers-only first frame.
func TestManagerResumeNeedsStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := &delayedStatusHub{newManagerTestHub(bridge.DataplaneTUN), make(chan struct{})}
		cli, _ := newPipeBridgeClient(t, h, nil)
		svc := bridge.ServiceRegistration{AppID: "example", Service: "sync", Port: 1234}
		m := bridge.NewManager(bridge.ManagerConfig{Client: cli, Service: &svc, BackgroundPolicy: bridge.BackgroundPassiveInbound})
		defer m.Close()
		synctest.Wait()
		if !m.Snapshot().ServiceRegistered || m.Status() == nil {
			t.Fatal("passive registration missing")
		}
		results := make(chan bool, 2)
		for range 2 {
			go func() {
				st, err := m.EnsureAwake(t.Context())
				results <- st != nil && err == nil
			}()
			synctest.Wait()
		}
		if len(results) != 0 || m.Snapshot().Connected || m.Status() != nil {
			t.Fatal("passive status reused before live status")
		}
		close(h.resume)
		synctest.Wait()
		if len(results) != 2 || !<-results || !<-results || !m.Snapshot().ServiceRegistered {
			t.Fatal("fresh status did not release both callers")
		}
	})
}

// TestManagerTerminalCleanup verifies socket ordering, parent cancellation and reentry.
func TestManagerTerminalCleanup(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var open, idle, closed atomic.Int32
		cli, _ := newPipeBridgeClientWithCounter(t, newManagerTestHub(bridge.DataplaneTUN), nil, &open)
		var m *bridge.Manager
		m = bridge.NewManager(bridge.ManagerConfig{Client: cli, InitialForeground: true,
			OnIdleSuspend: func() { idle.Add(1) },
			OnClose: func() {
				if open.Load() != 0 {
					t.Error("terminal cleanup preceded socket closure")
				}
				m.Close()
				closed.Add(1)
			},
		})
		ctx, cancel := context.WithCancel(t.Context())
		m.Start(ctx)
		synctest.Wait()
		if open.Load() == 0 {
			t.Fatal("watch missing")
		}
		cancel()
		m.WaitClosed()
		m.Close()
		if closed.Load() != 1 || idle.Load() != 0 {
			t.Fatal("unexpected terminal hook count")
		}
	})
}

// TestManagerCloseDuringArbitration rejects the pending update from the same dispatch.
func TestManagerCloseDuringArbitration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var m *bridge.Manager
		m = bridge.NewManager(bridge.ManagerConfig{
			Arbitrate: func(*bridge.Status) bool { m.Close(); return true },
			OnUpdate:  func(bridge.ManagerSnapshot) { t.Error("obsolete update delivered") },
		})
		m.TriggerArbitrate()
		m.WaitClosed()
	})
}

// TestManagerCloseInsideWake checks that a wake hook can revoke its own session.
func TestManagerCloseInsideWake(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		h := newManagerTestHub(bridge.DataplaneTUN)
		cli, _ := newPipeBridgeClient(t, h, nil)
		var m *bridge.Manager
		m = bridge.NewManager(bridge.ManagerConfig{Client: cli, OnWake: func() { m.Close() }})
		m.SetForeground(true)
		m.WaitClosed()
		if h.watchStarts.Load() != 0 {
			t.Fatal("revoked watch opened")
		}
	})
}

// TestManagerCloseInsideWorkerHooks covers hooks on the reconciler and teardown workers.
func TestManagerCloseInsideWorkerHooks(t *testing.T) {
	for _, hook := range []string{"filter", "idle", "update"} {
		t.Run(hook, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				cli, _ := newPipeBridgeClient(t, newManagerTestHub(bridge.DataplaneAndroidUserspace), nil)
				var m *bridge.Manager
				cfg := bridge.ManagerConfig{Client: cli, IdleGrace: -1}
				switch hook {
				case "filter":
					cfg.Service = &bridge.ServiceRegistration{AppID: "example", Service: "sync", Port: 1234}
					cfg.OnInbound = func(c net.Conn) { c.Close() }
					cfg.ListenFilter = func(bridge.Status) bool { m.Close(); return true }
				case "idle":
					cfg.OnIdleSuspend = func() { m.Close() }
				case "update":
					cfg.OnUpdate = func(bridge.ManagerSnapshot) { m.Close() }
				}
				m = bridge.NewManager(cfg)
				m.SetForeground(true)
				if hook == "idle" {
					synctest.Wait()
					m.SetForeground(false)
				}
				m.WaitClosed()
			})
		})
	}
}
