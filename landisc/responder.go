package landisc

import (
	"context"
	"net"
	"strconv"
	"sync"
	"time"
)

// responder owns one immutable advertisement and its joined sockets.
type responder struct {
	ad      Advertisement
	links   []LANInterface
	sockets []*listener
	cancel  context.CancelFunc
	workers sync.WaitGroup
}

// listener shares a family socket across memberships, serializing interface selection.
type listener struct {
	conn   *net.UDPConn
	routes []route
	send   sync.Mutex
	limits map[string]time.Time
}

// openResponder keeps working families when a platform lacks another family.
func (s *Service) openResponder(ad Advertisement, links []LANInterface) (*responder, error) {
	r := &responder{ad: ad, links: links}
	var last error
	for _, path := range s.routes(links) {
		var l *listener
		for _, sock := range r.sockets {
			if sock.routes[0].network == path.network {
				l = sock
				break
			}
		}
		if l == nil {
			bind := s.cfg.BindAddr
			if bind == "" {
				bind = path.dst.String()
				if path.dst.IP.IsMulticast() {
					bind = ":" + strconv.Itoa(path.dst.Port)
				}
			}
			lc := net.ListenConfig{Control: reuseControl}
			pc, err := lc.ListenPacket(context.Background(), path.network, bind)
			if err != nil {
				last = err
				continue
			}
			l = &listener{conn: pc.(*net.UDPConn), limits: make(map[string]time.Time)}
			if path.network == "udp4" && path.dst.IP.IsMulticast() {
				if err := configureMulticastSocket(l.conn, mdnsMulticastTTL, true); err != nil {
					l.conn.Close()
					last = err
					continue
				}
			}
		}
		if err := path.configure(l.conn, true); err != nil {
			if len(l.routes) == 0 {
				l.conn.Close()
			}
			last = err
			continue
		}
		if len(l.routes) == 0 {
			r.sockets = append(r.sockets, l)
		}
		l.routes = append(l.routes, path)
	}
	if len(r.sockets) == 0 {
		return nil, last
	}
	return r, nil
}

// start announces immediately and schedules one cancellable repeat.
func (r *responder) start(s *Service) {
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	for _, l := range r.sockets {
		r.workers.Go(func() {
			readPackets(ctx, l.conn, func(m Message, src *net.UDPAddr, index int) { l.receive(s, r.ad, m, src, index) })
		})
	}
	r.announce(DefaultTTLSeconds)
	r.workers.Go(func() {
		select {
		case <-ctx.Done():
		case <-time.After(defaultSecondAnnounceDelay):
			r.announce(DefaultTTLSeconds)
		}
	})
}

// stop drains sends before the final goodbye on the original memberships.
func (r *responder) stop() {
	r.cancel()
	for _, l := range r.sockets {
		l.conn.SetReadDeadline(time.Now())
	}
	r.workers.Wait()
	r.announce(0)
	for _, l := range r.sockets {
		l.conn.Close()
	}
}

// announce emits only addresses belonging to the selected link.
func (r *responder) announce(ttl uint32) {
	for _, l := range r.sockets {
		for _, path := range l.routes {
			rs, err := BuildAnnouncementRecords(r.ad, linkIPs(path.links, path.local), ttl)
			if err != nil {
				continue
			}
			pkt, err := EncodeResponse(0, rs, nil)
			if err != nil {
				continue
			}
			l.send.Lock()
			_ = path.write(l.conn, pkt, nil)
			l.send.Unlock()
		}
	}
}

// receive rejects ambiguous ingress before updating leases or answering questions.
func (l *listener) receive(s *Service, ad Advertisement, m Message, src *net.UDPAddr, index int) {
	if !m.IsResponse() && !matchesQuestion(m, ad) {
		return
	}
	var path *route
	for i := range l.routes {
		if local := l.routes[i].local; index > 0 && local.Index > 0 && index != local.Index {
			continue
		}
		if l.routes[i].accepts(src) {
			if path != nil {
				return
			}
			path = &l.routes[i]
		}
	}
	if path == nil {
		return
	}
	ips := linkIPs(path.links, path.local)
	if m.IsResponse() {
		if _, changed := s.ingestResponse(m, src.IP, path.links); changed {
			s.notifyPeerChange()
		}
		if !conflicts(m, ad) || !l.allow("defend"+path.local.scope(), time.Second) {
			return
		}
		rs, err := BuildAnnouncementRecords(ad, ips, DefaultTTLSeconds)
		if err != nil {
			return
		}
		if pkt, err := EncodeResponse(0, rs, nil); err == nil {
			l.send.Lock()
			_ = path.write(l.conn, pkt, nil)
			l.send.Unlock()
		}
		return
	}
	legacy := src.Port != path.dst.Port || !path.dst.IP.IsMulticast()
	answers, extra, unicast := replyRecords(m, ad, ips, legacy)
	if len(answers) == 0 {
		return
	}
	var dst *net.UDPAddr
	key := path.local.scope()
	interval := time.Second
	if unicast {
		dst = src
		key += "/" + src.String()
		interval = 100 * time.Millisecond
	}
	if !l.allow(key+"/"+answers[0].Name+strconv.Itoa(int(answers[0].Type)), interval) {
		return
	}
	pkt, err := encodeReply(m, answers, extra, legacy)
	if err != nil {
		return
	}
	l.send.Lock()
	_ = path.write(l.conn, pkt, dst)
	l.send.Unlock()
}

// allow bounds reply frequency and memory per single-reader listener.
func (l *listener) allow(key string, interval time.Duration) bool {
	now := time.Now()
	if now.Before(l.limits[key]) {
		return false
	}
	if len(l.limits) >= 512 {
		for k, until := range l.limits {
			if !now.Before(until) {
				delete(l.limits, k)
			}
		}
		if len(l.limits) >= 512 {
			return false
		}
	}
	l.limits[key] = now.Add(interval)
	return true
}
