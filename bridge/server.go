package bridge

import (
	"bufio"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/YuanZhe-99/MyGo-Helper/localipc"
)

const (
	// maxRequestBytes caps a single NDJSON bridge request line to 1 MiB.
	maxRequestBytes = 1 << 20
	// writeTimeout bounds control-plane NDJSON response writes.
	writeTimeout = 5 * time.Second
)

// maxSocketPath is the OS sun_path byte limit excluding the terminating NUL.
var maxSocketPath = func() int {
	if runtime.GOOS == "darwin" {
		return 103
	}
	return 107
}()

// Caller identifies the authenticated peer attached to a bridge connection.
type Caller struct {
	PID            uint32
	UID            uint32
	GID            uint32
	SID            string
	AppID          string
	LocalPeer      localipc.Peer
	TrustedAndroid bool
}

// Handler implements hub-side mygo-netbridge/v1 operations.
// Notes: implementations must be safe for concurrent calls across connections
// and must never expose network secrets, raw configs, or admin mutations.
type Handler interface {
	// Status returns the current hub status snapshot for caller.
	Status(ctx context.Context, caller Caller) (Status, error)
	// Peers returns all known overlay peers visible to caller.
	Peers(ctx context.Context, caller Caller) ([]PeerRecord, error)
	// Resolve searches overlay peers matching q.
	Resolve(ctx context.Context, caller Caller, q ResolveQuery) ([]PeerRecord, error)
	// Watch streams coalesced status and peer updates until ctx ends or send fails.
	Watch(ctx context.Context, caller Caller, send func(WatchEvent) error) error
	// RegisterService registers a local sibling service bound to connID's lifetime.
	RegisterService(ctx context.Context, caller Caller, connID string, reg ServiceRegistration) error
	// UnregisterService removes a previously registered service owned by connID.
	UnregisterService(ctx context.Context, caller Caller, connID string, reg ServiceRegistration) error
	// AcquireLease acquires a standby keep-awake lease bound to connID's lifetime.
	AcquireLease(ctx context.Context, caller Caller, connID string, req LeaseRequest) error
	// ReleaseLease releases a standby keep-awake lease owned by connID.
	ReleaseLease(ctx context.Context, caller Caller, connID string, appID string) error
	// HandleSOCKS5 serves a raw RFC 1928 SOCKS5 TCP+UDP stream on the hijacked conn.
	HandleSOCKS5(ctx context.Context, caller Caller, conn net.Conn) error
	// HandleListenAccept blocks for an inbound virtual stream matching req, calls
	// WriteForwardAck(conn, hdr) once accepted, and bridges raw stream data over conn.
	HandleListenAccept(ctx context.Context, caller Caller, connID string, req ListenRequest, conn net.Conn) error
	// HandleForward serves an explicitly forwarded virtual stream on the hijacked conn.
	HandleForward(ctx context.Context, caller Caller, hdr ForwardHeader, conn net.Conn) error
	// OnDisconnect cleans up all services and leases owned by connID when the connection closes.
	OnDisconnect(connID string)
}

// RefreshResolver is an optional interface a Handler may implement to handle
// OpResolve requests with ResolveQuery.Refresh set separately from cached Resolve calls.
// Notes: When a Handler does not implement RefreshResolver, Server passes the full
// ResolveQuery (including Refresh) directly to Handler.Resolve.
type RefreshResolver interface {
	// ResolveRefresh executes an on-demand identity refresh sweep before resolving q.
	ResolveRefresh(ctx context.Context, caller Caller, q ResolveQuery) ([]PeerRecord, error)
}

// ListenOptions configures a desktop AF_UNIX bridge listener secured via MyGo-Helper/localipc.
type ListenOptions struct {
	Path        string
	Mode        os.FileMode
	DirMode     os.FileMode
	Group       int
	Permissions localipc.Permissions
}

// Listen creates and secures a local AF_UNIX listener for bridge.sock, removing
// stale sockets safely without disturbing a live hub instance.
// Inputs: opts specifying socket path, file mode, optional group, and peer permissions.
// Returns: an active net.Listener or an error if path length or ACL setup fails.
func Listen(opts ListenOptions) (net.Listener, error) {
	if opts.Path == "" {
		opts.Path = UserSocketPath()
	}
	if len(opts.Path) > maxSocketPath {
		return nil, fmt.Errorf("bridge: socket path is %d bytes, exceeding kernel limit %d: %s", len(opts.Path), maxSocketPath, opts.Path)
	}
	if opts.Mode == 0 {
		opts.Mode = 0o600
	}
	return (localipc.Socket{
		Path:       opts.Path,
		RuntimeDir: userRuntimeDir(),
		Mode:       opts.Mode,
		DirMode:    opts.DirMode,
		Group:      opts.Group,
		Secure: func(path string, mode os.FileMode, group int) error {
			return secureSocket(path, mode, group, opts.Permissions)
		},
	}).Listen()
}

// Server dispatches authenticated mygo-netbridge/v1 requests over desktop
// AF_UNIX listeners and Android Os.socketpair connections.
type Server struct {
	handler Handler
	perms   localipc.Permissions
	seq     atomic.Uint64
}

// NewServer constructs a bridge Server backed by h and desktop peer authorization perms.
func NewServer(h Handler, perms localipc.Permissions) *Server {
	return &Server{
		handler: h,
		perms:   perms,
	}
}

// Serve accepts connections from ln until ctx is cancelled, authenticating each
// Unix socket peer via MyGo-Helper/localipc before processing any request line.
// Side effects: closes ln on ctx cancellation and waits for active connection handlers to exit.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	go func() {
		<-ctx.Done()
		_ = ln.Close()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	for {
		conn, err := ln.Accept()
		accepted := time.Now()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}
			var ne net.Error
			if errors.As(err, &ne) && ne.Timeout() {
				continue
			}
			return err
		}
		wg.Add(1)
		go func(c net.Conn, at time.Time) {
			defer wg.Done()
			peer, err := localipc.PeerCredentials(c, at)
			if err != nil || s.perms.Grant(peer) == localipc.Denied {
				_ = c.Close()
				return
			}
			caller := Caller{
				PID:       peer.PID,
				UID:       peer.UID,
				GID:       peer.GID,
				SID:       peer.SID,
				LocalPeer: peer,
			}
			s.ServeConn(ctx, c, caller)
		}(conn, accepted)
	}
}

// ServeConn serves a single pre-authenticated bridge connection (used both by
// Serve after localipc verification and directly on Android after Binder
// certificate allowlist verification over Os.socketpair FDs).
// Side effects: closes conn on exit and invokes Handler.OnDisconnect(connID).
func (s *Server) ServeConn(ctx context.Context, conn net.Conn, caller Caller) {
	defer conn.Close()
	if s.handler == nil {
		return
	}
	connID := s.nextConnID()
	defer s.handler.OnDisconnect(connID)

	connCtx, cancelConn := context.WithCancel(ctx)
	defer cancelConn()

	done := make(chan struct{})
	defer close(done)
	go func() {
		select {
		case <-connCtx.Done():
			_ = conn.SetReadDeadline(time.Now())
		case <-done:
		}
	}()

	reader := bufio.NewReader(conn)
	for {
		if connCtx.Err() != nil {
			return
		}
		line, err := readLine(reader)
		if errors.Is(err, bufio.ErrBufferFull) {
			_ = writeResponse(conn, Response{
				OK:    false,
				Code:  CodeInvalid,
				Error: "request exceeds 1 MiB limit",
			})
			return
		}
		if err != nil {
			return
		}
		var req Request
		if err := json.Unmarshal(line, &req); err != nil {
			if writeErr := writeResponse(conn, Response{OK: false, Code: CodeInvalid, Error: "malformed JSON request"}); writeErr != nil {
				return
			}
			continue
		}
		if req.Protocol != Protocol || req.Version != ProtocolVersion {
			if writeErr := writeResponse(conn, Response{
				OK:    false,
				Code:  CodeInvalid,
				Error: fmt.Sprintf("unsupported protocol %q v%d", req.Protocol, req.Version),
			}); writeErr != nil {
				return
			}
			continue
		}
		if !IsKnownOp(req.Op) {
			if writeErr := writeResponse(conn, Response{
				OK:    false,
				Code:  CodeForbidden,
				Error: fmt.Sprintf("unknown operation %q", req.Op),
			}); writeErr != nil {
				return
			}
			continue
		}

		// Handle streaming / hijacked operations that consume the remainder of conn.
		switch req.Op {
		case OpWatch, OpWatchCapabilities:
			s.serveWatch(connCtx, conn, reader, caller, req)
			return
		case OpProxySOCKS5:
			serve := func(c net.Conn) error { return s.handler.HandleSOCKS5(connCtx, caller, c) }
			if req.Forward != nil {
				if !validProxyScope(*req.Forward) {
					_ = writeResponse(conn, Response{Code: CodeInvalid, Error: "invalid proxy network"})
					return
				}
				h, ok := s.handler.(ScopedSOCKS5Handler)
				if !ok {
					_ = writeResponse(conn, Response{Code: CodeUnsupported, Error: "scoped proxy unavailable"})
					return
				}
				prepared, err := h.PrepareSOCKS5(connCtx, caller, req.Forward.NetworkID)
				if err != nil {
					_ = writeResponse(conn, errorResponse(err))
					return
				}
				if prepared == nil {
					_ = writeResponse(conn, Response{Code: CodeUnsupported, Error: "network unavailable"})
					return
				}
				serve = prepared
			}
			if err := writeResponse(conn, Response{OK: true, Forward: req.Forward}); err != nil {
				return
			}
			_ = conn.SetDeadline(time.Time{})
			_ = serve(newBufferedConn(conn, reader))
			return
		case OpListenAccept:
			if err := ValidateListenRequest(req.Listen); err != nil {
				_ = writeResponse(conn, errorResponse(err))
				return
			}
			_ = conn.SetDeadline(time.Time{})
			listenCtx, cancelListen := context.WithCancel(connCtx)
			tc := newListenTrackingConn(conn, reader, cancelListen)
			err := s.handler.HandleListenAccept(listenCtx, caller, connID, *req.Listen, tc)
			tc.stopWatcher()
			cancelListen()
			if err != nil && !tc.wrote.Load() && connCtx.Err() == nil {
				_ = writeResponse(conn, errorResponse(err))
			}
			return
		case OpForward:
			if err := ValidateForwardHeader(req.Forward); err != nil {
				_ = writeResponse(conn, errorResponse(err))
				return
			}
			if err := writeResponse(conn, Response{OK: true, Forward: req.Forward}); err != nil {
				return
			}
			_ = conn.SetDeadline(time.Time{})
			_ = s.handler.HandleForward(connCtx, caller, *req.Forward, newBufferedConn(conn, reader))
			return
		}

		// Standard request/response control operations.
		resp := s.dispatchControl(connCtx, caller, connID, req)
		if err := writeResponse(conn, resp); err != nil {
			return
		}
	}
}

// dispatchControl executes one non-hijacking control request against the Handler.
func (s *Server) dispatchControl(ctx context.Context, caller Caller, connID string, req Request) Response {
	switch req.Op {
	case OpStatus:
		st, err := s.handler.Status(ctx, caller)
		if err != nil {
			return errorResponse(err)
		}
		if st.Protocol == "" {
			st.Protocol = Protocol
		}
		if st.NodeIDFormatted == "" && !st.NodeID.IsZero() {
			st.NodeIDFormatted = st.NodeID.Format()
		}
		s.advertiseCapabilities(&st)
		return Response{OK: true, Status: &st}

	case OpPeers:
		peers, err := s.handler.Peers(ctx, caller)
		if err != nil {
			return errorResponse(err)
		}
		normalizePeerRecords(peers)
		return Response{OK: true, Peers: peers}

	case OpResolve:
		var q ResolveQuery
		if req.Resolve != nil {
			q = *req.Resolve
		}
		var (
			peers []PeerRecord
			err   error
		)
		if q.Refresh {
			if rr, ok := s.handler.(RefreshResolver); ok {
				peers, err = rr.ResolveRefresh(ctx, caller, q)
			} else {
				peers, err = s.handler.Resolve(ctx, caller, q)
			}
		} else {
			peers, err = s.handler.Resolve(ctx, caller, q)
		}
		if err != nil {
			return errorResponse(err)
		}
		normalizePeerRecords(peers)
		return Response{OK: true, Peers: peers}

	case OpServiceRegisterScoped, OpLeaseAcquireScoped:
		h, ok := s.handler.(ScopedWakeHandler)
		if !ok {
			return Response{Code: CodeUnsupported, Error: "scoped wake unsupported"}
		}
		if !isSafeToken(req.WakeNetworkID, maxFieldLen) {
			return Response{Code: CodeInvalid, Error: "invalid wake network"}
		}
		if req.Op == OpServiceRegisterScoped {
			if err := ValidateServiceRegistration(req.Service); err != nil {
				return errorResponse(err)
			}
			if err := h.RegisterServiceForNetwork(ctx, caller, connID, *req.Service, req.WakeNetworkID); err != nil {
				return errorResponse(err)
			}
		} else {
			if err := ValidateLeaseRequest(req.Lease); err != nil {
				return errorResponse(err)
			}
			if err := h.AcquireLeaseForNetwork(ctx, caller, connID, *req.Lease, req.WakeNetworkID); err != nil {
				return errorResponse(err)
			}
		}
		return Response{OK: true}

	case OpServiceRegister:
		if err := ValidateServiceRegistration(req.Service); err != nil {
			return errorResponse(err)
		}
		if err := s.handler.RegisterService(ctx, caller, connID, *req.Service); err != nil {
			return errorResponse(err)
		}
		return Response{OK: true}

	case OpServiceUnregister:
		if err := ValidateServiceRegistration(req.Service); err != nil {
			return errorResponse(err)
		}
		if err := s.handler.UnregisterService(ctx, caller, connID, *req.Service); err != nil {
			return errorResponse(err)
		}
		return Response{OK: true}

	case OpLeaseAcquire:
		if err := ValidateLeaseRequest(req.Lease); err != nil {
			return errorResponse(err)
		}
		if err := s.handler.AcquireLease(ctx, caller, connID, *req.Lease); err != nil {
			return errorResponse(err)
		}
		return Response{OK: true}

	case OpLeaseRelease:
		if err := ValidateLeaseRequest(req.Lease); err != nil {
			return errorResponse(err)
		}
		if err := s.handler.ReleaseLease(ctx, caller, connID, req.Lease.AppID); err != nil {
			return errorResponse(err)
		}
		return Response{OK: true}

	default:
		return Response{OK: false, Code: CodeForbidden, Error: fmt.Sprintf("unknown operation %q", req.Op)}
	}
}

// ScopedWakeHandler accepts standby demand for a single network. Hosts must
// validate the network against current profiles and enforce the usual caller checks.
type ScopedWakeHandler interface {
	RegisterServiceForNetwork(context.Context, Caller, string, ServiceRegistration, string) error
	AcquireLeaseForNetwork(context.Context, Caller, string, LeaseRequest, string) error
}

// CapabilityWatcher optionally supplies initial status and routing changes without peer scans.
type CapabilityWatcher interface {
	WatchCapabilities(context.Context, Caller, func(Status) error) error
}

// advertiseCapabilities announces optional subscriptions implemented by this handler.
func (s *Server) advertiseCapabilities(st *Status) {
	if _, ok := s.handler.(CapabilityWatcher); ok && !hasCapability(*st, CapabilityWatchCapabilities) {
		st.Capabilities = append(st.Capabilities[:len(st.Capabilities):len(st.Capabilities)], CapabilityWatchCapabilities)
	}
	if _, ok := s.handler.(ScopedWakeHandler); ok && !hasCapability(*st, CapabilityScopedWake) {
		st.Capabilities = append(st.Capabilities[:len(st.Capabilities):len(st.Capabilities)], CapabilityScopedWake)
	}
}

// serveWatch runs a server-push event stream until the client disconnects or ctx ends.
func (s *Server) serveWatch(ctx context.Context, conn net.Conn, reader *bufio.Reader, caller Caller, req Request) {
	var revision uint64
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		_ = conn.SetReadDeadline(time.Time{})
		_, _ = reader.ReadByte()
		cancel()
	}()
	var mu sync.Mutex
	send := func(ev WatchEvent) error {
		mu.Lock()
		defer mu.Unlock()
		if watchCtx.Err() != nil {
			return watchCtx.Err()
		}
		if ev.Status != nil {
			cp := *ev.Status
			ev.Status = &cp
			s.advertiseCapabilities(ev.Status)
			if ev.Status.Protocol == "" {
				ev.Status.Protocol = Protocol
			}
			if ev.Status.NodeIDFormatted == "" && !ev.Status.NodeID.IsZero() {
				ev.Status.NodeIDFormatted = ev.Status.NodeID.Format()
			}
		}
		if ev.Revision != 0 && !ev.Full && ev.Peers != nil {
			return errors.ErrUnsupported
		}
		normalizeWatchPeers(&ev)
		if req.WatchSnapshots {
			revision++
			ev.Revision = revision
			ev.Full = ev.Peers != nil
		} else {
			ev.Revision = 0
			ev.Full = false
		}
		if len(ev.Peers) > 0 {
			ev.Peers = append([]PeerRecord(nil), ev.Peers...)
			normalizePeerRecords(ev.Peers)
		}
		if err := writeResponse(conn, Response{OK: true, Event: &ev}); err != nil {
			cancel()
			return err
		}
		return nil
	}
	var err error
	if req.Op == OpWatchCapabilities {
		if cw, ok := s.handler.(CapabilityWatcher); ok {
			err = cw.WatchCapabilities(watchCtx, caller, func(st Status) error { st.ConnectedApps = nil; return send(WatchEvent{Kind: "status", Status: &st}) })
		} else {
			err = errors.ErrUnsupported
		}
	} else {
		err = s.handler.Watch(watchCtx, caller, send)
	}
	mu.Lock()
	defer mu.Unlock()
	if err != nil && watchCtx.Err() == nil && !errors.Is(err, io.EOF) {
		_ = writeResponse(conn, errorResponse(err))
	}
}

// readLine grows only for fragmented NDJSON and counts the newline against the limit.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		part, err := r.ReadSlice('\n')
		if len(line)+len(part) > maxRequestBytes {
			return nil, bufio.ErrBufferFull
		}
		if err == nil && line == nil {
			return part, nil
		}
		if err != nil && err != bufio.ErrBufferFull {
			return nil, err
		}
		line = append(line, part...)
		if err == nil {
			return line, nil
		}
		if len(line) == maxRequestBytes {
			return nil, bufio.ErrBufferFull
		}
	}
}

// WriteForwardAck writes the NDJSON success header announcing an accepted inbound
// virtual stream on a hijacked HandleListenAccept connection before raw bytes begin.
func WriteForwardAck(conn net.Conn, hdr ForwardHeader) error {
	if err := ValidateForwardHeader(&hdr); err != nil {
		return err
	}
	if hdr.Proto != "tcp" {
		return fmt.Errorf("%w: inbound streams require TCP", ErrInvalidRequest)
	}
	return writeResponse(conn, Response{OK: true, Forward: &hdr})
}

// nextConnID generates a unique per-connection identifier for ownership cleanup.
func (s *Server) nextConnID() string {
	n := s.seq.Add(1)
	var rnd [4]byte
	_, _ = rand.Read(rnd[:])
	return fmt.Sprintf("c-%d-%s", n, hex.EncodeToString(rnd[:]))
}

// normalizePeerRecords fills NodeIDFormatted for any peer carrying a non-zero NodeID.
func normalizePeerRecords(peers []PeerRecord) {
	for i := range peers {
		if peers[i].NodeIDFormatted == "" && !peers[i].NodeID.IsZero() {
			peers[i].NodeIDFormatted = peers[i].NodeID.Format()
		}
	}
}

// errorResponse converts an error into a structured bridge Response.
func errorResponse(err error) Response {
	var apiErr *APIError
	if errors.As(err, &apiErr) {
		return Response{OK: false, Code: apiErr.Code, Error: apiErr.Message}
	}
	if errors.Is(err, ErrInvalidRequest) {
		return Response{OK: false, Code: CodeInvalid, Error: err.Error()}
	}
	if errors.Is(err, errors.ErrUnsupported) {
		return Response{OK: false, Code: CodeUnsupported, Error: err.Error()}
	}
	return Response{OK: false, Code: CodeInternal, Error: err.Error()}
}

// writeResponse marshals resp as a single NDJSON line with a bounded write deadline.
func writeResponse(conn net.Conn, resp Response) error {
	resp.Protocol = Protocol
	resp.Version = ProtocolVersion
	data, err := json.Marshal(resp)
	if err != nil {
		return err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	defer conn.SetWriteDeadline(time.Time{})
	_, err = conn.Write(append(data, '\n'))
	return err
}

// bufferedConn preserves any already-buffered bytes from a bufio.Reader after protocol hijack.
type bufferedConn struct {
	net.Conn
	r io.Reader
}

// newBufferedConn wraps conn so reads drain buffered bytes from br before reading conn directly.
func newBufferedConn(conn net.Conn, br *bufio.Reader) net.Conn {
	if br == nil || br.Buffered() == 0 {
		return conn
	}
	return &bufferedConn{
		Conn: conn,
		r:    io.MultiReader(io.LimitReader(br, int64(br.Buffered())), conn),
	}
}

// Read reads from the buffered prefix before falling through to the underlying net.Conn.
func (c *bufferedConn) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

// trackingConn monitors a hijacked OpListenAccept connection for premature client
// disconnect (cancelling listenCtx so idle-suspended or crashed clients never leak
// server-side accept waiters) and records once response bytes begin flowing.
type trackingConn struct {
	net.Conn
	wrote       atomic.Bool
	stopping    atomic.Bool
	stopOnce    sync.Once
	watcherDone chan struct{}
	prefix      []byte
}

// newListenTrackingConn drains any already-buffered bytes from br and starts a
// lightweight EOF watcher that cancels cancelListen if the client disconnects
// before WriteForwardAck starts writing.
func newListenTrackingConn(conn net.Conn, br *bufio.Reader, cancelListen context.CancelFunc) *trackingConn {
	var prefix []byte
	if br != nil && br.Buffered() > 0 {
		prefix = make([]byte, br.Buffered())
		_, _ = io.ReadFull(br, prefix)
	}
	tc := &trackingConn{
		Conn:        conn,
		watcherDone: make(chan struct{}),
		prefix:      prefix,
	}
	go func() {
		defer close(tc.watcherDone)
		var b [1]byte
		n, err := conn.Read(b[:])
		if n > 0 {
			tc.prefix = append(tc.prefix, b[:n]...)
		}
		if err != nil && !tc.stopping.Load() {
			cancelListen()
		}
	}()
	return tc
}

// stopWatcher interrupts and joins the pre-ack EOF watcher before stream I/O begins.
func (t *trackingConn) stopWatcher() {
	t.stopOnce.Do(func() {
		t.stopping.Store(true)
		_ = t.Conn.SetReadDeadline(time.Now())
		<-t.watcherDone
		_ = t.Conn.SetReadDeadline(time.Time{})
	})
}

// Read stops the pre-ack EOF watcher, drains any buffered prefix bytes, and reads conn.
func (t *trackingConn) Read(p []byte) (int, error) {
	t.stopWatcher()
	if len(t.prefix) > 0 {
		n := copy(p, t.prefix)
		t.prefix = t.prefix[n:]
		return n, nil
	}
	return t.Conn.Read(p)
}

// Write stops the pre-ack EOF watcher, marks output started, and writes p to conn.
func (t *trackingConn) Write(p []byte) (int, error) {
	t.stopWatcher()
	if len(p) > 0 {
		t.wrote.Store(true)
	}
	return t.Conn.Write(p)
}
