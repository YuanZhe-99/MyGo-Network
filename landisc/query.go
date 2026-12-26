package landisc

import (
	"context"
	"net"
	"strings"
	"sync"
	"time"
)

// queryWindow owns the service's active scan. Service.mu protects waiters and updates.
type queryWindow struct {
	cancel  context.CancelFunc
	waiters int
	done    chan struct{}
	update  chan struct{}
	seen    map[string]Peer
	err     error
}

// Query browses a shared on-demand PTR window and returns filtered live leases.
func (s *Service) Query(ctx context.Context, serviceFilter string) ([]Peer, error) {
	return s.QueryWithOptions(ctx, QueryOptions{ServiceFilter: serviceFilter})
}

// QueryWithOptions shares network work while keeping cancellation and matching per caller.
func (s *Service) QueryWithOptions(ctx context.Context, opts QueryOptions) ([]Peer, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return nil, ErrClosed
		}
		if s.suspended {
			s.mu.Unlock()
			return s.Peers(opts.ServiceFilter), nil
		}
		if err := ctx.Err(); err != nil {
			s.mu.Unlock()
			return s.Peers(opts.ServiceFilter), err
		}
		q := s.scan
		if q != nil && q.waiters == 0 {
			s.mu.Unlock()
			select {
			case <-q.done:
				continue
			case <-ctx.Done():
				return s.Peers(opts.ServiceFilter), ctx.Err()
			}
		}
		if q == nil {
			scan, cancel := context.WithTimeout(context.Background(), s.queryWindow)
			q = &queryWindow{cancel: cancel, done: make(chan struct{}), update: make(chan struct{}), seen: make(map[string]Peer)}
			s.scan = q
			go s.runQuery(scan, q)
		}
		q.waiters++
		s.mu.Unlock()
		defer s.leaveQuery(q)
		return s.waitQuery(ctx, q, opts)
	}
}

// leaveQuery closes a window promptly when its final subscriber leaves.
func (s *Service) leaveQuery(q *queryWindow) {
	s.mu.Lock()
	q.waiters--
	last := q.waiters == 0
	s.mu.Unlock()
	if last {
		q.cancel()
		<-q.done
	}
}

// waitQuery runs user matchers on the caller, outside reader and lifecycle locks.
func (s *Service) waitQuery(ctx context.Context, q *queryWindow, opts QueryOptions) ([]Peer, error) {
	for {
		var update <-chan struct{}
		if !opts.TargetNodeID.IsZero() {
			s.mu.Lock()
			update = q.update
			var services []string
			for _, p := range q.seen {
				if p.NodeID == opts.TargetNodeID {
					services = append(services, p.Service)
				}
			}
			s.mu.Unlock()
			for _, svc := range services {
				if s.targetServiceMatches(svc, opts) {
					return s.Peers(opts.ServiceFilter), nil
				}
			}
		}
		select {
		case <-update:
			continue
		case <-q.done:
			return s.Peers(opts.ServiceFilter), q.err
		case <-ctx.Done():
			peers := s.Peers(opts.ServiceFilter)
			if len(peers) == 0 {
				return nil, ctx.Err()
			}
			return peers, nil
		}
	}
}

// runQuery joins every family reader before releasing the service generation.
func (s *Service) runQuery(ctx context.Context, q *queryWindow) {
	var wg sync.WaitGroup
	var last error
	opened := false
	for _, path := range s.routes(s.lanInterfaces()) {
		if ctx.Err() != nil {
			break
		}
		c, err := net.ListenUDP(path.network, &net.UDPAddr{IP: path.local.IP})
		if err != nil {
			last = err
			continue
		}
		disableUDPConnReset(c)
		if path.network == "udp4" && path.dst.IP.IsMulticast() {
			if err := configureMulticastSocket(c, mdnsMulticastTTL, true); err != nil {
				last = err
				c.Close()
				continue
			}
		}
		pkt, _ := EncodeQuery(0, ServiceDomain, TypePTR, true)
		if err := path.write(c, pkt, nil); err != nil {
			last = err
			c.Close()
			continue
		}
		opened = true
		wg.Go(func() { s.collect(ctx, q, c, path) })
	}
	wg.Wait()
	q.cancel()
	s.mu.Lock()
	if !opened {
		q.err = last
	}
	s.scan = nil
	close(q.done)
	s.mu.Unlock()
}

// collect suppresses the fallback query on this link after its first usable answer.
func (s *Service) collect(ctx context.Context, q *queryWindow, c *net.UDPConn, path route) {
	delay := min(defaultSecondQueryDelay, s.queryWindow/3)
	answered := make(chan struct{})
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		readPackets(ctx, c, func(m Message, src *net.UDPAddr, index int) {
			if !m.IsResponse() || index > 0 && path.local.Index > 0 && index != path.local.Index || !path.accepts(src) {
				return
			}
			peers, changed := s.ingestResponse(m, src.IP, path.links)
			if changed {
				s.notifyPeerChange()
			}
			if len(peers) == 0 {
				return
			}
			select {
			case <-answered:
			default:
				close(answered)
			}
			s.mu.Lock()
			for _, p := range peers {
				q.seen[peerCacheKey(p.Service, p.NodeID)] = p
			}
			close(q.update)
			q.update = make(chan struct{})
			s.mu.Unlock()
		})
	}()
	select {
	case <-ctx.Done():
	case <-answered:
	case <-time.After(delay):
		select {
		case <-answered:
		case <-ctx.Done():
		default:
			pkt, _ := EncodeQuery(0, ServiceDomain, TypePTR, false)
			_ = path.write(c, pkt, nil)
		}
	}
	<-ctx.Done()
	c.Close()
	<-readerDone
}

// targetServiceMatches reports whether svc matches QueryOptions service constraints.
func (s *Service) targetServiceMatches(svc string, opts QueryOptions) bool {
	if opts.ServiceMatcher != nil {
		return opts.ServiceMatcher(svc)
	}
	if strings.TrimSpace(opts.ServiceFilter) == "" {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(svc), strings.TrimSpace(opts.ServiceFilter))
}
