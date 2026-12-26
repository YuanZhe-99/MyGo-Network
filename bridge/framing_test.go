package bridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestSmallFrameAllocation verifies small control messages borrow the reader buffer.
func TestSmallFrameAllocation(t *testing.T) {
	src := strings.NewReader("")
	r := bufio.NewReader(src)
	if r.Size() > 8192 {
		t.Fatal("oversized idle buffer")
	}
	allocs := testing.AllocsPerRun(1000, func() {
		src.Reset("{\"ok\":true}\n")
		r.Reset(src)
		if _, err := readLine(r); err != nil {
			t.Fatal(err)
		}
	})
	if allocs != 0 {
		t.Fatalf("small frame allocations %v", allocs)
	}
}

// TestSegmentedNDJSON checks the inclusive line limit and read-ahead across an upgrade.
func TestSegmentedNDJSON(t *testing.T) {
	for _, size := range []int{4096, 4097, maxRequestBytes, maxRequestBytes + 1} {
		r := bufio.NewReader(strings.NewReader(strings.Repeat(" ", size-1) + "\nstream"))
		b, err := readLine(r)
		if size > maxRequestBytes {
			if !errors.Is(err, bufio.ErrBufferFull) {
				t.Fatal(err)
			}
			continue
		}
		if err != nil || len(b) != size {
			t.Fatalf("size=%d len=%d err=%v", size, len(b), err)
		}
		rest, _ := io.ReadAll(r)
		if string(rest) != "stream" {
			t.Fatal("lost prefix")
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cli := NewClient(func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			_, _ = bufio.NewReader(b).ReadString('\n')
			_, _ = io.WriteString(b, strings.Repeat(" ", 5000)+"{\"ok\":true}\nstream")
		}()
		return a, nil
	})
	conn, err := cli.OpenSOCKS5(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	data, err := io.ReadAll(conn)
	if err != nil || string(data) != "stream" {
		t.Fatal("lost pipelined data", err)
	}
}

// TestConcurrentBufferedUpgrades checks request read-ahead on independent streams.
func TestConcurrentBufferedUpgrades(t *testing.T) {
	srv := NewServer(newMockHandler(), DefaultUserPermissions())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	header, err := json.Marshal(Request{Protocol: Protocol, Version: ProtocolVersion, Op: OpProxySOCKS5})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 16 {
		wg.Go(func() {
			a, b := net.Pipe()
			defer a.Close()
			go srv.ServeConn(ctx, b, Caller{})
			deadline, _ := ctx.Deadline()
			_ = a.SetDeadline(deadline)
			payload := strings.Repeat("x", i+1)
			if _, err := io.WriteString(a, strings.Repeat(" ", 5000)+string(header)+"\n"+payload); err != nil {
				t.Error(err)
				return
			}
			r := bufio.NewReader(a)
			if _, err := readLine(r); err != nil {
				t.Error(err)
				return
			}
			data, err := io.ReadAll(r)
			if err != nil || string(data) != "socks5:"+payload {
				t.Errorf("stream %d lost prefix, err=%v", i, err)
			}
		})
	}
	wg.Wait()
}

// TestSegmentedFrameTruncatedEOF rejects incomplete control frames, even at the size boundary.
func TestSegmentedFrameTruncatedEOF(t *testing.T) {
	for _, size := range []int{1, 4096, 4097, maxRequestBytes - 1, maxRequestBytes} {
		if line, err := readLine(bufio.NewReader(strings.NewReader(strings.Repeat("x", size)))); err == nil || line != nil {
			t.Fatalf("accepted %d bytes without newline", size)
		}
	}
}

// BenchmarkIdleWatchHeap measures retained bytes after large frames while the streams remain open.
func BenchmarkIdleWatchHeap(b *testing.B) {
	const count = 16
	frame := []byte(strings.Repeat(" ", maxRequestBytes-128) + `{"ok":true,"event":{"kind":"update","status":{}}}` + "\n")
	for b.Loop() {
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		ctx, cancel := context.WithTimeout(b.Context(), 10*time.Second)
		ready := make(chan struct{}, count)
		var wg sync.WaitGroup
		for range count {
			a, c := net.Pipe()
			wg.Go(func() {
				defer c.Close()
				_, _ = bufio.NewReader(c).ReadString('\n')
				_, _ = c.Write(frame)
				<-ctx.Done()
			})
			wg.Go(func() {
				defer a.Close()
				cli := NewClient(func(context.Context) (net.Conn, error) { return a, nil })
				_ = cli.Watch(ctx, func(WatchEvent) { ready <- struct{}{} })
			})
		}
		for range count {
			select {
			case <-ready:
			case <-ctx.Done():
				cancel()
				wg.Wait()
				b.Fatal("watch failed to receive a frame")
			}
		}
		runtime.GC()
		runtime.ReadMemStats(&after)
		b.ReportMetric(float64(int64(after.HeapAlloc)-int64(before.HeapAlloc))/count, "retained-B/watch")
		cancel()
		wg.Wait()
	}
}

// BenchmarkBridgeStatus measures short-lived client and server allocations together.
func BenchmarkBridgeStatus(b *testing.B) {
	srv := NewServer(newMockHandler(), DefaultUserPermissions())
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cli := NewClient(func(context.Context) (net.Conn, error) {
		a, c := net.Pipe()
		go srv.ServeConn(ctx, c, Caller{})
		return a, nil
	})
	b.ReportAllocs()
	for b.Loop() {
		if _, err := cli.Status(ctx); err != nil {
			b.Fatal(err)
		}
	}
}

// TestWatchLegacyEmptySet checks both directions of v1 compatibility.
func TestWatchLegacyEmptySet(t *testing.T) {
	h := newMockHandler()
	h.watchEvents = []WatchEvent{{Kind: "update", Peers: []PeerRecord{}}}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	a, b := net.Pipe()
	defer a.Close()
	go NewServer(h, DefaultUserPermissions()).ServeConn(ctx, b, Caller{})
	if err := writeRequest(a, Request{Op: OpWatch}); err != nil {
		t.Fatal(err)
	}
	var resp Response
	if err := json.NewDecoder(a).Decode(&resp); err != nil || resp.Event == nil || resp.Event.Peers == nil {
		t.Fatal("legacy reader missed explicit withdrawal", err)
	}
	cli := NewClient(func(context.Context) (net.Conn, error) {
		c, s := net.Pipe()
		go func() {
			defer s.Close()
			_, _ = bufio.NewReader(s).ReadString('\n')
			_, _ = io.WriteString(s, `{"ok":true,"event":{"kind":"update","status":{}}}`+"\n")
		}()
		return c, nil
	})
	var seen bool
	_ = cli.Watch(ctx, func(ev WatchEvent) { seen = ev.Peers != nil && len(ev.Peers) == 0 })
	if !seen {
		t.Fatal("legacy update did not withdraw peers")
	}
}

// TestListenRejectsDatagrams keeps service advertisements independent of stream support.
func TestListenRejectsDatagrams(t *testing.T) {
	r := ListenRequest{AppID: "example", Service: "sync", Port: 1234, Proto: "udp"}
	if !errors.Is(ValidateListenRequest(&r), ErrInvalidRequest) {
		t.Fatal("datagram accepted as stream")
	}
}

// TestWatchNegotiatedSnapshots checks revision ordering and refuses unnegotiated deltas.
func TestWatchNegotiatedSnapshots(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cli := NewClient(func(context.Context) (net.Conn, error) {
		a, b := net.Pipe()
		go func() {
			defer b.Close()
			var req Request
			if json.NewDecoder(b).Decode(&req) != nil || !req.WatchSnapshots {
				return
			}
			for _, ev := range []WatchEvent{{Revision: 1, Kind: "snapshot", Full: true}, {Revision: 1, Kind: "status"}, {Revision: 2, Kind: "update", Status: &Status{}}, {Revision: 3, Kind: "update", Peers: []PeerRecord{{DisplayName: "partial"}}}} {
				if writeResponse(b, Response{OK: true, Event: &ev}) != nil {
					return
				}
			}
		}()
		return a, nil
	})
	var events []WatchEvent
	err := cli.Watch(ctx, func(ev WatchEvent) { events = append(events, ev) })
	if !errors.Is(err, errors.ErrUnsupported) || len(events) != 2 || events[0].Peers == nil || events[1].Peers != nil {
		t.Fatalf("unexpected events %d, err %v", len(events), err)
	}
}
