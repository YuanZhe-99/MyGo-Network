package netaddr

import (
	"context"
	"errors"
	"net"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
)

// TestLookupSystemIPBlockedResolver exercises the public lookup with an uninterruptible OS call.
func TestLookupSystemIPBlockedResolver(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		oldCache, oldLookup := systemAnswers, lookupOSIP
		systemAnswers = newSystemAnswers()
		defer func() { systemAnswers, lookupOSIP = oldCache, oldLookup }()
		var calls atomic.Int32
		first, others := make(chan struct{}), make(chan struct{})
		releaseFirst := sync.OnceFunc(func() { close(first) })
		releaseOthers := sync.OnceFunc(func() { close(others) })
		defer func() {
			releaseFirst()
			releaseOthers()
			synctest.Wait()
		}()
		lookupOSIP = func(_ context.Context, host string) ([]net.IP, error) {
			switch calls.Add(1) {
			case 1:
				if host != "first.invalid" {
					t.Errorf("unexpected lookup key %q", host)
				}
				<-first
			case 2, 3:
				<-others
			default:
				return []net.IP{net.IPv4(192, 0, 2, 2)}, nil
			}
			return []net.IP{net.IPv4(192, 0, 2, 1)}, nil
		}
		pending := make(chan error, 1)
		go func() {
			_, err := LookupSystemIP(t.Context(), " FIRST.invalid ")
			pending <- err
		}()
		synctest.Wait()
		for _, host := range []string{"first.invalid", "second.invalid", "third.invalid", "queued.invalid"} {
			ctx, cancel := context.WithTimeout(t.Context(), time.Millisecond)
			_, err := LookupSystemIP(ctx, host)
			cancel()
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Fatalf("blocked lookup returned %v", err)
			}
		}
		InvalidateLocalCache()
		if err := <-pending; !errors.Is(err, context.Canceled) {
			t.Fatalf("obsolete lookup returned %v", err)
		}
		time.Sleep(9 * time.Second)
		if calls.Load() != 3 {
			t.Fatalf("started %d OS calls", calls.Load())
		}
		releaseOthers()
		synctest.Wait()
		check := func() {
			t.Helper()
			ips, err := LookupSystemIP(t.Context(), "first.invalid")
			if err != nil || len(ips) != 1 || !ips[0].Equal(net.IPv4(192, 0, 2, 2)) || calls.Load() != 4 {
				t.Fatalf("replacement lookup: %v, %v, calls=%d", ips, err, calls.Load())
			}
			ips[0][0] ^= 1
		}
		check()
		releaseFirst()
		synctest.Wait()
		check()
	})
}
