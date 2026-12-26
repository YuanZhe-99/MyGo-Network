package workcache

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestSharedRead verifies cancellation, negative caching and expiry with a simulated clock.
func TestSharedRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New[string, int](1, 1)
		var loads atomic.Int32
		fail := errors.New("absent")
		read := func(ctx context.Context, key string) error {
			_, err := c.Get(ctx, key, time.Minute, time.Minute, time.Second, func(ctx context.Context) (int, error) {
				loads.Add(1)
				select {
				case <-ctx.Done():
					return 0, ctx.Err()
				case <-time.After(time.Second):
					return 0, fail
				}
			})
			return err
		}
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		first, second := make(chan error, 1), make(chan error, 1)
		go func() { first <- read(ctx, "x") }()
		synctest.Wait()
		go func() { second <- read(t.Context(), "x") }()
		synctest.Wait()
		if err := read(t.Context(), "y"); !errors.Is(err, ErrBusy) {
			t.Fatalf("expected limit, got %v", err)
		}
		cancel()
		if !errors.Is(<-first, context.Canceled) || !errors.Is(<-second, fail) {
			t.Fatal("waiter cancellation affected shared result")
		}
		if !errors.Is(read(t.Context(), "x"), fail) || loads.Load() != 1 {
			t.Fatal("negative result was not reused")
		}
		time.Sleep(time.Second)
		if !errors.Is(read(t.Context(), "x"), fail) || loads.Load() != 2 {
			t.Fatal("negative result did not expire")
		}
	})
}

// TestUninterruptibleReadBudget simulates OS lookups that keep running after every caller has left.
func TestUninterruptibleReadBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New[int, int](128, 3)
		var started atomic.Int32
		hold := make(chan struct{})
		for i := range 30 {
			ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
			_, err := c.Get(ctx, i, time.Second, time.Second, time.Second, func(context.Context) (int, error) { started.Add(1); <-hold; return 1, nil })
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatal(err)
			}
		}
		if started.Load() != 3 {
			t.Fatalf("overlapping OS calls: %d", started.Load())
		}
		close(hold)
		synctest.Wait()
		if len(c.slots) != 0 || started.Load() != 3 {
			t.Fatal("canceled queue restarted")
		}
	})
}

// TestClearDuringRead ensures an obsolete generation cannot overwrite a replacement.
func TestClearDuringRead(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := New[string, int](1, 2)
		block := make(chan struct{})
		done := make(chan error, 1)
		go func() {
			_, err := c.Get(t.Context(), "x", time.Minute, time.Minute, 0, func(context.Context) (int, error) { <-block; return 1, nil })
			done <- err
		}()
		synctest.Wait()
		c.Clear()
		load := func(context.Context) (int, error) { return 2, nil }
		if v, e := c.Get(t.Context(), "x", time.Minute, time.Minute, 0, load); v != 2 || e != nil {
			t.Fatalf("new view: %d, %v", v, e)
		}
		close(block)
		if !errors.Is(<-done, context.Canceled) {
			t.Fatal("obsolete result returned")
		}
		if v, e := c.Get(t.Context(), "x", time.Minute, time.Minute, 0, nil); v != 2 || e != nil {
			t.Fatalf("lost new view: %d, %v", v, e)
		}
	})
}
