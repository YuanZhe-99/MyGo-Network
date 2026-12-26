package netaddr

import (
	"context"
	"errors"
	"fmt"
	"net"
	"runtime"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// TestWindowsResolverThreads holds three native calls after their callers leave.
// A kernel event supplies a deterministic stall without changing DNS policy.
func TestWindowsResolverThreads(t *testing.T) {
	gate, err := windows.CreateEvent(nil, 1, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CloseHandle(gate)
	oldCache, oldLookup := systemAnswers, lookupOSIP
	systemAnswers = newSystemAnswers()
	defer func() { systemAnswers, lookupOSIP = oldCache, oldLookup }()
	entered := make(chan uint32, 3)
	finished := make(chan error, 3)
	var calls atomic.Int32
	lookupOSIP = func(ctx context.Context, host string) ([]net.IP, error) {
		if host == "localhost" {
			return oldLookup(ctx, host)
		}
		if calls.Add(1) > 3 {
			return nil, errors.New("native concurrency exceeded")
		}
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		entered <- windows.GetCurrentThreadId()
		status, err := windows.WaitForSingleObject(gate, 10000)
		if err == nil && status != windows.WAIT_OBJECT_0 {
			err = fmt.Errorf("wait status %d", status)
		}
		finished <- err
		return nil, err
	}
	defer windows.SetEvent(gate)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	results := make(chan error, 3)
	for i := range 3 {
		go func() { _, err := LookupSystemIP(ctx, fmt.Sprintf("slot%d.invalid", i)); results <- err }()
	}
	threads := make(map[uint32]windows.Handle)
	for range 3 {
		select {
		case id := <-entered:
			h, err := windows.OpenThread(windows.THREAD_QUERY_LIMITED_INFORMATION, false, id)
			if err != nil {
				t.Fatal(err)
			}
			defer windows.CloseHandle(h)
			threads[id] = h
		case <-time.After(3 * time.Second):
			t.Fatal("native work did not start")
		}
	}
	if len(threads) != 3 {
		t.Fatal("expected distinct native threads")
	}
	cancel()
	for range 3 {
		if err := <-results; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	times := windows.NewLazySystemDLL("kernel32.dll").NewProc("GetThreadTimes")
	cpu := func() time.Duration {
		var total uint64
		for _, h := range threads {
			var fields [4]uint64
			ok, _, err := times.Call(uintptr(h), uintptr(unsafe.Pointer(&fields[0])), uintptr(unsafe.Pointer(&fields[1])), uintptr(unsafe.Pointer(&fields[2])), uintptr(unsafe.Pointer(&fields[3])))
			if ok == 0 {
				t.Fatal(err)
			}
			total += fields[2] + fields[3]
		}
		return time.Duration(total) * 100 * time.Nanosecond
	}
	start := cpu()
	for pass := range 3 {
		InvalidateLocalCache()
		wait, stop := context.WithTimeout(t.Context(), 100*time.Millisecond)
		batch := make(chan error, 64)
		for i := range 64 {
			go func() { _, err := LookupSystemIP(wait, fmt.Sprintf("q%d.invalid", i%32)); batch <- err }()
		}
		for range 64 {
			if err := <-batch; !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("pass %d: %v", pass, err)
			}
		}
		stop()
	}
	t.Logf("blocked threads=%d calls=%d waiters=192 worker CPU=%v", len(threads), calls.Load(), cpu()-start)
	if calls.Load() != 3 {
		t.Error("cancellation freed an occupied native slot")
	}
	if err := windows.SetEvent(gate); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if err := <-finished; err != nil {
			t.Error(err)
		}
	}
	ips, err := LookupSystemIP(t.Context(), "localhost")
	if err != nil || len(ips) == 0 {
		t.Fatalf("system lookup did not recover: %v", err)
	}
}
