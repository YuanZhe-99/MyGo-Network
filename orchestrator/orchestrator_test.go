package orchestrator

import (
	"context"
	"errors"
	"io"
	"net"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
)

// closeFunc adapts a test teardown callback.
type closeFunc func() error

// Close invokes the teardown callback.
func (f closeFunc) Close() error { return f() }

// TestIndependentNetworks checks that a blocked close fences only its own network.
func TestIndependentNetworks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		unblock := make(chan struct{})
		m := New(func(_ context.Context, i Instance) (io.Closer, error) {
			return closeFunc(func() error {
				if i.NetworkID == "a" {
					<-unblock
				}
				return nil
			}), nil
		})
		a, b, c := local("a", "mesh"), local("b", "mesh"), local("c", "other")
		m.Apply(1, []Intent{a})
		synctest.Wait()
		m.Apply(2, []Intent{b, c})
		synctest.Wait()
		if m.Status("a").Phase != Stopping || m.Status("b").Phase != Idle || m.Status("c").Phase != Running {
			t.Fatal(m.Status("a"), m.Status("b"), m.Status("c"))
		}
		c.Suspended = true
		m.Apply(3, []Intent{b, c})
		synctest.Wait()
		if m.Status("c").Phase != Idle {
			t.Fatal(m.Status("c"))
		}
		close(unblock)
		synctest.Wait()
		if m.Status("b").Phase != Running {
			t.Fatal(m.Status("b"))
		}
		m.Apply(4, nil)
		synctest.Wait()
	})
}

// TestFailureFeedback covers partial startup, cleanup failure and generation-scoped retries.
func TestFailureFeedback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		startErr, stopErr := errors.New("startup"), errors.New("shutdown")
		starts, closes := 0, 0
		m := New(func(context.Context, Instance) (io.Closer, error) {
			starts++
			h := closeFunc(func() error {
				closes++
				if closes == 1 {
					return stopErr
				}
				return nil
			})
			if starts == 1 {
				return h, startErr
			}
			return h, nil
		})
		in := local("a", "mesh")
		m.Apply(1, []Intent{in})
		synctest.Wait()
		failed := m.Status("a")
		if failed.Phase != StopFailed || failed.Err != stopErr {
			t.Fatal(failed)
		}
		m.Apply(2, []Intent{in})
		synctest.Wait()
		if starts != 1 || closes != 1 || !m.Retry(failed.Instance) {
			t.Fatal(starts, closes)
		}
		synctest.Wait()
		if got := m.Status("a"); got.Phase != Failed || got.Err != startErr {
			t.Fatal(got)
		}
		if !m.Retry(failed.Instance) {
			t.Fatal("retry rejected")
		}
		synctest.Wait()
		if starts != 2 || m.Fail(failed.Instance, startErr) || m.Retry(failed.Instance) {
			t.Fatal(m.Status("a"))
		}
		if !m.Fail(m.Status("a").Instance, startErr) {
			t.Fatal("lost exit")
		}
		synctest.Wait()
		if m.Status("a").Phase != Failed || closes != 3 {
			t.Fatal(m.Status("a"))
		}
		in.Config++
		m.Apply(3, []Intent{in})
		synctest.Wait()
		if starts != 3 {
			t.Fatal(starts)
		}
		m.Apply(4, nil)
		synctest.Wait()
	})
}

// TestReentrantChange submits intent during startup and again from Close.
func TestReentrantChange(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var m *Manager
		in := local("a", "mesh")
		m = New(func(_ context.Context, i Instance) (io.Closer, error) {
			if i.Config == 0 {
				in.Config = 1
				m.Apply(2, []Intent{in})
				return closeFunc(func() error { in.Config = 2; m.Apply(3, []Intent{in}); return nil }), nil
			}
			if i.Config != 2 {
				t.Error(i)
			}
			return closeFunc(func() error { return nil }), nil
		})
		if m.Apply(1, []Intent{in, in}) || !m.Apply(1, []Intent{in}) {
			t.Fatal("invalid snapshot consumed revision")
		}
		synctest.Wait()
		if got := m.Status("a"); got.Phase != Running || got.Instance.Config != 2 {
			t.Fatal(got)
		}
		m.Apply(4, nil)
		synctest.Wait()
	})
}

// TestTrack verifies that Close releases only its own instance's dependency.
func TestTrack(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		m := New(func(context.Context, Instance) (io.Closer, error) { return closeFunc(func() error { return nil }), nil })
		in := local("a", "mesh")
		m.Apply(1, []Intent{in})
		synctest.Wait()
		client, server := net.Pipe()
		defer server.Close()
		conn := m.Track(m.Status("a").Instance, client)
		if conn == nil {
			t.Fatal("admission failed")
		}
		in.Evaluation.Decision = arbitrator.DelegatedToHub
		m.Apply(2, []Intent{in})
		if m.Status("a").Active != 1 {
			t.Fatal(m.Status("a"))
		}
		conn.Close()
		conn.Close()
		synctest.Wait()
		if m.Status("a").Phase != Idle {
			t.Fatal(m.Status("a"))
		}
	})
}

// local builds a caller-approved standalone intent.
func local(id, public string) Intent {
	return Intent{Enabled: true, Evaluation: arbitrator.Evaluation{NetworkID: id, PublicNetID: public, Decision: arbitrator.RunStandalone}}
}

// TestOwnership checks aliases, rekeying, stale snapshots and independent path events.
func TestOwnership(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var starts, closes int
		m := New(func(_ context.Context, i Instance) (io.Closer, error) {
			if i.NetworkID != "a" && starts == 0 {
				t.Error(i)
			}
			if starts != closes {
				t.Error("overlapping owners")
			}
			starts++
			return closeFunc(func() error { closes++; return nil }), nil
		})
		a, b := local("a", "mesh"), local("b", "MESH")
		a.Evaluation.HubMatched = true
		a.Evaluation.MatchedHubNetworkID = "remote"
		var wg sync.WaitGroup
		for range 100 {
			wg.Go(func() { m.Apply(1, []Intent{b, a}) })
		}
		wg.Wait()
		synctest.Wait()
		if m.Status("b").Mode != Duplicate || m.Status("a").Phase != Running {
			t.Fatal(m.Status("b"))
		}
		<-m.Changes()
		for rev := uint64(2); rev <= 1001; rev++ {
			m.Apply(rev, []Intent{a, b})
		}
		select {
		case <-m.Changes():
			t.Fatal("equivalent input generated work")
		default:
		}
		m.UpdatePaths(4, 0)
		m.UpdatePaths(3, 7)
		if dns, routes := m.Paths(); dns != 4 || routes != 7 {
			t.Fatal(dns, routes)
		}
		if m.Apply(1000, nil) || starts != 1 {
			t.Fatal(starts)
		}
		m.Apply(1002, []Intent{b})
		synctest.Wait()
		if starts != 2 || closes != 1 || m.Status("b").Phase != Running {
			t.Fatal(starts, closes)
		}
		b.Evaluation.PublicNetID = "other"
		m.Apply(1003, []Intent{b})
		synctest.Wait()
		m.Apply(1004, nil)
		synctest.Wait()
		if starts != 3 || closes != 3 {
			t.Fatal(starts, closes)
		}
	})
}

// TestCanceledStart rejects a late successful handle even after an immediate wake.
func TestCanceledStart(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var m *Manager
		var starts, closes int
		in := local("a", "mesh")
		release := make(chan struct{})
		m = New(func(ctx context.Context, i Instance) (io.Closer, error) {
			starts++
			if starts == 1 {
				m.Status(i.NetworkID)
				<-ctx.Done()
				<-release
			} else if closes != 1 {
				t.Error("started before stale cleanup")
			}
			return closeFunc(func() error { m.Status(i.NetworkID); closes++; return nil }), nil
		})
		m.Apply(1, []Intent{in})
		synctest.Wait()
		in.Suspended = true
		m.Apply(2, []Intent{in})
		synctest.Wait()
		if m.Status("a").Mode != Suspended {
			t.Fatal(m.Status("a"))
		}
		in.Suspended = false
		m.Apply(3, []Intent{in})
		synctest.Wait()
		if starts != 1 {
			t.Fatal(starts)
		}
		close(release)
		synctest.Wait()
		if starts != 2 || m.Status("a").Phase != Running {
			t.Fatal(m.Status("a"))
		}
		m.Apply(4, nil)
		synctest.Wait()
	})
}

// TestActivity checks generation-bound admission and the last dependent stream.
func TestActivity(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		closes := 0
		m := New(func(context.Context, Instance) (io.Closer, error) {
			return closeFunc(func() error { closes++; return nil }), nil
		})
		in := local("a", "mesh")
		m.Apply(1, []Intent{in})
		synctest.Wait()
		old := m.Status("a").Instance
		first, last := m.Acquire(old), m.Acquire(old)
		if first == nil || last == nil {
			t.Fatal("missing leases")
		}
		in.Evaluation.Decision = arbitrator.DelegatedToHub
		m.Apply(2, []Intent{in})
		if m.Acquire(old) != nil || m.Status("a").Mode != Delegated {
			t.Fatal(m.Status("a"))
		}
		first()
		first()
		in.Evaluation.DebouncePending = true
		m.Apply(3, []Intent{in})
		synctest.Wait()
		if closes != 0 || m.Status("a").Mode != Waiting {
			t.Fatal(m.Status("a"))
		}
		last()
		synctest.Wait()
		if closes != 1 || m.Status("a").Phase != Idle {
			t.Fatal(m.Status("a"))
		}
		in = local("a", "mesh")
		m.Apply(4, []Intent{in})
		synctest.Wait()
		if m.Acquire(old) != nil {
			t.Fatal("stale admission")
		}
		release := m.Acquire(m.Status("a").Instance)
		in.Enabled = false
		m.Apply(5, []Intent{in})
		synctest.Wait()
		if closes != 2 {
			t.Fatal(closes)
		}
		release()
	})
}
