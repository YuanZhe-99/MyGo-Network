package bridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"
)

// DialFunc opens a fresh transport stream to the App Network Assistant hub
// (desktop AF_UNIX socket or Android Binder Os.socketpair FD).
type DialFunc func(ctx context.Context) (net.Conn, error)

var (
	platformDialerMu sync.RWMutex
	platformDialer   DialFunc
)

// RegisterPlatformDialer registers a platform-specific hub dialer (used by
// androidbridge on Android to open Binder Os.socketpair connections).
func RegisterPlatformDialer(dial DialFunc) {
	platformDialerMu.Lock()
	platformDialer = dial
	platformDialerMu.Unlock()
}

// Client talks to a local Easytier-MyGo App Network Assistant hub using mygo-netbridge/v1.
type Client struct {
	dial DialFunc
}

// NewClient constructs a bridge Client backed by dial.
func NewClient(dial DialFunc) *Client {
	return &Client{dial: dial}
}

// NewSocketClient constructs a bridge Client dialing a specific AF_UNIX socket path.
func NewSocketClient(socketPath string) *Client {
	return NewClient(func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", socketPath)
	})
}

// NewDefaultClient constructs a bridge Client that tries any registered platform
// dialer exclusively, otherwise desktop DefaultSocketPaths.
func NewDefaultClient() *Client {
	return NewClient(func(ctx context.Context) (net.Conn, error) {
		platformDialerMu.RLock()
		pd := platformDialer
		platformDialerMu.RUnlock()
		if pd != nil {
			conn, err := pd(ctx)
			if err == nil {
				return conn, nil
			}
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		var d net.Dialer
		var lastErr error
		for _, p := range DefaultSocketPaths() {
			conn, err := d.DialContext(ctx, "unix", p)
			if err == nil {
				return conn, nil
			}
			lastErr = err
		}
		if lastErr != nil {
			return nil, fmt.Errorf("%w: %v", ErrUnavailable, lastErr)
		}
		return nil, ErrUnavailable
	})
}

// Status queries the hub's current App Network Assistant status snapshot.
func (c *Client) Status(ctx context.Context) (Status, error) {
	resp, err := c.roundTrip(ctx, Request{Op: OpStatus})
	if err != nil {
		return Status{}, err
	}
	if resp.Status == nil {
		return Status{}, errors.New("bridge: empty status response")
	}
	return *resp.Status, nil
}

// Peers returns the hub's currently known overlay peers.
func (c *Client) Peers(ctx context.Context) ([]PeerRecord, error) {
	resp, err := c.roundTrip(ctx, Request{Op: OpPeers})
	if err != nil {
		return nil, err
	}
	return resp.Peers, nil
}

// Resolve queries the hub for overlay peers matching q (by NodeID, Service, Meta, PublicNetID, or Host).
func (c *Client) Resolve(ctx context.Context, q ResolveQuery) ([]PeerRecord, error) {
	resp, err := c.roundTrip(ctx, Request{Op: OpResolve, Resolve: &q})
	if err != nil {
		return nil, err
	}
	return resp.Peers, nil
}

// Watch subscribes to coalesced status and peer push events until ctx is cancelled
// or the hub closes the stream.
func (c *Client) Watch(ctx context.Context, onEvent func(WatchEvent)) error {
	return c.watch(ctx, OpWatch, onEvent)
}

// WatchCapabilities subscribes to status changes without peer enumeration.
func (c *Client) WatchCapabilities(ctx context.Context, onStatus func(Status)) error {
	return c.watch(ctx, OpWatchCapabilities, func(ev WatchEvent) {
		if ev.Status != nil && onStatus != nil {
			onStatus(*ev.Status)
		}
	})
}

// watch consumes one ordered subscription and discards repeated revisions.
func (c *Client) watch(ctx context.Context, op Op, onEvent func(WatchEvent)) error {
	var revision uint64
	conn, err := c.dialConn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()

	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	if err := writeRequest(conn, Request{Op: op, WatchSnapshots: op == OpWatch}); err != nil {
		return err
	}
	reader := bufio.NewReader(conn)
	for {
		line, err := readLine(reader)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			return err
		}
		var resp Response
		if err := json.Unmarshal(line, &resp); err != nil {
			return err
		}
		if !resp.OK {
			return &APIError{Code: resp.Code, Message: resp.Error}
		}
		if resp.Event != nil && onEvent != nil {
			if r := resp.Event.Revision; r != 0 {
				if r <= revision {
					continue
				}
				if !resp.Event.Full && resp.Event.Peers != nil {
					return fmt.Errorf("%w: watch delta", errors.ErrUnsupported)
				}
				revision = r
			}
			normalizeWatchPeers(resp.Event)
			onEvent(*resp.Event)
		}
	}
}

// Session represents a persistent bridge connection holding a service registration
// or standby keep-awake lease. Closing Session releases the resource immediately,
// and unexpected process death causes the hub to auto-clean on socket EOF.
type Session struct {
	conn    net.Conn
	onClose func(net.Conn)
	done    chan struct{}
	once    sync.Once
	mu      sync.Mutex
}

// Done returns a channel that closes when the underlying hub connection terminates.
func (s *Session) Done() <-chan struct{} {
	return s.done
}

// Close cleanly notifies the hub (best-effort) and terminates the session connection.
func (s *Session) Close() error {
	var err error
	s.once.Do(func() {
		s.mu.Lock()
		if s.onClose != nil {
			s.onClose(s.conn)
		}
		err = s.conn.Close()
		s.mu.Unlock()
	})
	return err
}

// RegisterServiceSession registers reg on a dedicated persistent connection so
// the hub automatically removes the service if this process crashes or exits.
func (c *Client) RegisterServiceSession(ctx context.Context, reg ServiceRegistration) (*Session, error) {
	return c.registerService(ctx, reg, OpServiceRegister, "")
}

// RegisterServiceSessionForNetwork limits the service's standby demand to networkID.
// Older servers reject the distinct operation before registering any service.
func (c *Client) RegisterServiceSessionForNetwork(ctx context.Context, reg ServiceRegistration, networkID string) (*Session, error) {
	if !isSafeToken(networkID, maxFieldLen) {
		return nil, &APIError{Code: CodeInvalid, Message: "invalid wake network"}
	}
	return c.registerService(ctx, reg, OpServiceRegisterScoped, networkID)
}

// registerService opens a session with an explicit registration operation.
func (c *Client) registerService(ctx context.Context, reg ServiceRegistration, op Op, networkID string) (*Session, error) {
	if err := ValidateServiceRegistration(&reg); err != nil {
		return nil, err
	}
	conn, err := c.dialConn(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := sendAndReadOne(ctx, conn, Request{Op: op, Service: &reg, WakeNetworkID: networkID})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !resp.OK {
		_ = conn.Close()
		return nil, &APIError{Code: resp.Code, Message: resp.Error}
	}
	return newSession(conn, func(cn net.Conn) {
		_ = writeRequest(cn, Request{Op: OpServiceUnregister, Service: &reg})
	}), nil
}

// AcquireLease acquires an inbound standby keep-awake lease on a dedicated
// persistent connection so the hub automatically releases the lease on EOF/crash.
func (c *Client) AcquireLease(ctx context.Context, req LeaseRequest) (*Session, error) {
	return c.acquireLease(ctx, req, OpLeaseAcquire, "")
}

// AcquireLeaseForNetwork holds a lease for networkID until the session closes.
// Scope errors never cause an unscoped retry.
func (c *Client) AcquireLeaseForNetwork(ctx context.Context, req LeaseRequest, networkID string) (*Session, error) {
	if !isSafeToken(networkID, maxFieldLen) {
		return nil, &APIError{Code: CodeInvalid, Message: "invalid wake network"}
	}
	return c.acquireLease(ctx, req, OpLeaseAcquireScoped, networkID)
}

// acquireLease opens a dedicated connection for the selected lease operation.
func (c *Client) acquireLease(ctx context.Context, req LeaseRequest, op Op, networkID string) (*Session, error) {
	if err := ValidateLeaseRequest(&req); err != nil {
		return nil, err
	}
	conn, err := c.dialConn(ctx)
	if err != nil {
		return nil, err
	}
	resp, err := sendAndReadOne(ctx, conn, Request{Op: op, Lease: &req, WakeNetworkID: networkID})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !resp.OK {
		_ = conn.Close()
		return nil, &APIError{Code: resp.Code, Message: resp.Error}
	}
	return newSession(conn, func(cn net.Conn) {
		_ = writeRequest(cn, Request{Op: OpLeaseRelease, Lease: &req})
	}), nil
}

// OpenSOCKS5 dials the hub, upgrades the connection via proxy.socks5, and returns
// the hijacked stream ready for RFC 1928 SOCKS5 TCP CONNECT or UDP ASSOCIATE.
func (c *Client) OpenSOCKS5(ctx context.Context) (net.Conn, error) {
	return c.openSOCKS5(ctx, nil)
}

// openSOCKS5 verifies scope before the caller can send a SOCKS target.
func (c *Client) openSOCKS5(ctx context.Context, scope *ForwardHeader) (net.Conn, error) {
	conn, err := c.dialConn(ctx)
	if err != nil {
		return nil, err
	}
	reader, resp, err := sendAndReadBuffered(ctx, conn, Request{Op: OpProxySOCKS5, Forward: scope})
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	if !resp.OK {
		_ = conn.Close()
		return nil, &APIError{Code: resp.Code, Message: resp.Error}
	}
	if scope != nil && (resp.Forward == nil || *resp.Forward != *scope) {
		_ = conn.Close()
		return nil, &APIError{Code: CodeUnsupported, Message: "proxy network not confirmed"}
	}
	return newBufferedConn(conn, reader), nil
}

// AcceptInbound opens a listen.accept stream and blocks until the hub delivers
// one inbound virtual connection matching req (used in android_userspace mode).
// Returns: the hijacked raw data stream and its ForwardHeader metadata.
func (c *Client) AcceptInbound(ctx context.Context, req ListenRequest) (net.Conn, ForwardHeader, error) {
	return c.acceptInbound(ctx, req, nil)
}

// acceptInbound reports a pending waiter only after the request has been sent.
func (c *Client) acceptInbound(ctx context.Context, req ListenRequest, sent func()) (net.Conn, ForwardHeader, error) {
	if err := ValidateListenRequest(&req); err != nil {
		return nil, ForwardHeader{}, err
	}
	conn, err := c.dialConn(ctx)
	if err != nil {
		return nil, ForwardHeader{}, err
	}
	reader, resp, err := exchangeBuffered(ctx, conn, Request{Op: OpListenAccept, Listen: &req}, sent)
	if err != nil {
		_ = conn.Close()
		return nil, ForwardHeader{}, err
	}
	if !resp.OK {
		_ = conn.Close()
		return nil, ForwardHeader{}, &APIError{Code: resp.Code, Message: resp.Error}
	}
	if resp.Forward == nil || ValidateForwardHeader(resp.Forward) != nil || resp.Forward.Proto != req.Proto || resp.Forward.Service != req.Service || resp.Forward.LocalPort != req.Port {
		conn.Close()
		return nil, ForwardHeader{}, fmt.Errorf("%w: mismatched inbound header", ErrInvalidRequest)
	}
	return newBufferedConn(conn, reader), *resp.Forward, nil
}

// OpenForward opens a dedicated forwarded stream announced by hdr and returns
// the hijacked raw stream and server-confirmed ForwardHeader.
func (c *Client) OpenForward(ctx context.Context, hdr ForwardHeader) (net.Conn, ForwardHeader, error) {
	if err := ValidateForwardHeader(&hdr); err != nil {
		return nil, ForwardHeader{}, err
	}
	conn, err := c.dialConn(ctx)
	if err != nil {
		return nil, ForwardHeader{}, err
	}
	reader, resp, err := sendAndReadBuffered(ctx, conn, Request{Op: OpForward, Forward: &hdr})
	if err != nil {
		_ = conn.Close()
		return nil, ForwardHeader{}, err
	}
	if !resp.OK {
		_ = conn.Close()
		return nil, ForwardHeader{}, &APIError{Code: resp.Code, Message: resp.Error}
	}
	out := hdr
	if resp.Forward != nil {
		out = *resp.Forward
	}
	return newBufferedConn(conn, reader), out, nil
}

// ListenInbound returns a net.Listener that accepts inbound virtual connections
// via Client.AcceptInbound until Close is called or ctx ends.
func (c *Client) ListenInbound(ctx context.Context, req ListenRequest) net.Listener {
	return c.listenInbound(ctx, req, nil)
}

// listenInbound attaches an optional notification for a pending request.
func (c *Client) listenInbound(ctx context.Context, req ListenRequest, sent func()) net.Listener {
	lctx, cancel := context.WithCancel(ctx)
	proto := req.Proto
	if proto == "" {
		proto = "tcp"
	}
	return &inboundListener{
		sent:   sent,
		client: c,
		req:    req,
		ctx:    lctx,
		cancel: cancel,
		addr:   staticAddr{network: proto, address: fmt.Sprintf("%s:%d", req.Service, req.Port)},
	}
}

// inboundListener adapts Client.AcceptInbound to the standard net.Listener interface.
type inboundListener struct {
	sent   func()
	client *Client
	req    ListenRequest
	ctx    context.Context
	cancel context.CancelFunc
	addr   net.Addr
	once   sync.Once
}

// Accept waits for the next inbound virtual stream delivered by the hub.
func (l *inboundListener) Accept() (net.Conn, error) {
	if l.ctx.Err() != nil {
		return nil, ErrClosed
	}
	conn, hdr, err := l.client.acceptInbound(l.ctx, l.req, l.sent)
	if err != nil {
		if l.ctx.Err() != nil {
			return nil, ErrClosed
		}
		return nil, err
	}
	return &inboundConn{
		Conn:   conn,
		local:  l.addr,
		remote: staticAddr{network: hdr.Proto, address: hdr.RemoteAddr},
	}, nil
}

// Close cancels the listener context so pending Accept calls unblock.
func (l *inboundListener) Close() error {
	l.once.Do(l.cancel)
	return nil
}

// Addr returns the virtual listener's service:port address.
func (l *inboundListener) Addr() net.Addr { return l.addr }

// inboundConn attaches virtual peer addresses from ForwardHeader to a hijacked stream.
type inboundConn struct {
	net.Conn
	local  net.Addr
	remote net.Addr
}

// LocalAddr returns the registered service's virtual address.
func (c *inboundConn) LocalAddr() net.Addr { return c.local }

// RemoteAddr returns the remote peer's virtual address reported in ForwardHeader.
func (c *inboundConn) RemoteAddr() net.Addr { return c.remote }

// newSession starts a lightweight EOF watcher goroutine on a persistent control connection.
func newSession(conn net.Conn, onClose func(net.Conn)) *Session {
	s := &Session{
		conn:    conn,
		onClose: onClose,
		done:    make(chan struct{}),
	}
	go func() {
		defer close(s.done)
		defer conn.Close()
		var b [1]byte
		_, _ = conn.Read(b[:])
	}()
	return s
}

// dialConn invokes the client's DialFunc, failing cleanly if nil.
func (c *Client) dialConn(ctx context.Context) (net.Conn, error) {
	if c == nil || c.dial == nil {
		return nil, ErrUnavailable
	}
	return c.dial(ctx)
}

// roundTrip executes a single request/response exchange on a fresh connection.
func (c *Client) roundTrip(ctx context.Context, req Request) (Response, error) {
	conn, err := c.dialConn(ctx)
	if err != nil {
		return Response{}, err
	}
	defer conn.Close()
	resp, err := sendAndReadOne(ctx, conn, req)
	if err != nil {
		return Response{}, err
	}
	if !resp.OK {
		return Response{}, &APIError{Code: resp.Code, Message: resp.Error}
	}
	return resp, nil
}

// sendAndReadOne sends req and parses one NDJSON response line respecting ctx.
func sendAndReadOne(ctx context.Context, conn net.Conn, req Request) (Response, error) {
	_, resp, err := sendAndReadBuffered(ctx, conn, req)
	return resp, err
}

// sendAndReadBuffered sends req and reads one NDJSON response line, returning the
// bufio.Reader so callers upgrading the connection never lose pipelined bytes.
func sendAndReadBuffered(ctx context.Context, conn net.Conn, req Request) (*bufio.Reader, Response, error) {
	return exchangeBuffered(ctx, conn, req, nil)
}

// exchangeBuffered preserves read-ahead and optionally reports a completed write.
func exchangeBuffered(ctx context.Context, conn net.Conn, req Request, sent func()) (*bufio.Reader, Response, error) {
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
		defer conn.SetDeadline(time.Time{})
	}
	if err := writeRequest(conn, req); err != nil {
		if ctx.Err() != nil {
			return nil, Response{}, ctx.Err()
		}
		return nil, Response{}, err
	}
	if sent != nil {
		sent()
	}
	reader := bufio.NewReader(conn)
	line, err := readLine(reader)
	if err != nil {
		if ctx.Err() != nil {
			return nil, Response{}, ctx.Err()
		}
		return nil, Response{}, err
	}
	var resp Response
	if err := json.Unmarshal(line, &resp); err != nil {
		return nil, Response{}, err
	}
	return reader, resp, nil
}

// writeRequest serializes req with protocol headers as one NDJSON line.
func writeRequest(conn net.Conn, req Request) error {
	req.Protocol = Protocol
	req.Version = ProtocolVersion
	data, err := json.Marshal(req)
	if err != nil {
		return err
	}
	_ = conn.SetWriteDeadline(time.Now().Add(writeTimeout))
	defer conn.SetWriteDeadline(time.Time{})
	_, err = conn.Write(append(data, '\n'))
	return err
}
