package landisc

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
	"time"
)

// route represents one outgoing family on a single link.
type route struct {
	local   LANInterface
	links   []LANInterface
	dst     net.UDPAddr
	network string
}

// routes selects one membership per link and family, including an explicit IPv6 zone.
func (s *Service) routes(links []LANInterface) []route {
	destinations := []*net.UDPAddr{s.mcastAddr}
	if strings.TrimSpace(s.cfg.MulticastAddr) == "" && strings.TrimSpace(s.cfg.BindAddr) == "" {
		v6, _ := net.ResolveUDPAddr("udp6", DefaultMulticastAddr6)
		destinations = append(destinations, v6)
	}
	var out []route
	for _, dest := range destinations {
		seen := map[string]bool{}
		for _, l := range links {
			if (dest.IP.To4() == nil) != (l.IP.To4() == nil) || seen[l.scope()] {
				continue
			}
			if dest.Zone != "" && dest.Zone != l.Name && dest.Zone != strconv.Itoa(l.Index) {
				continue
			}
			if dest.IP.IsLoopback() != l.IP.IsLoopback() && !dest.IP.IsMulticast() {
				continue
			}
			r := route{local: l, dst: *dest, network: "udp4"}
			if dest.IP.To4() == nil {
				r.network = "udp6"
				if dest.IP.IsMulticast() {
					if l.Index <= 0 {
						continue
					}
					r.dst.Zone = strconv.Itoa(l.Index)
				}
			}
			for _, other := range links {
				if l.scope() == other.scope() {
					r.links = append(r.links, other)
				}
			}
			out = append(out, r)
			seen[l.scope()] = true
			if !dest.IP.IsMulticast() {
				break
			}
		}
	}
	return out
}

// configure selects the outgoing multicast interface and optionally joins its group.
func (r route) configure(c *net.UDPConn, join bool) error {
	if !r.dst.IP.IsMulticast() {
		return nil
	}
	if r.network == "udp4" {
		local := [4]byte(r.local.IP.To4())
		if join {
			return joinMulticastGroup(c, [4]byte(r.dst.IP.To4()), local)
		}
		return setMulticastInterface(c, local)
	}
	raw, err := c.SyscallConn()
	if err != nil {
		return err
	}
	var sockErr error
	if err = raw.Control(func(fd uintptr) { sockErr = setupIPv6(fd, [16]byte(r.dst.IP), r.local.Index, join) }); err != nil {
		return err
	}
	return sockErr
}

// write sends a bounded datagram without falling back to another multicast interface.
func (r route) write(c *net.UDPConn, pkt []byte, dst *net.UDPAddr) error {
	if dst == nil {
		if err := r.configure(c, false); err != nil {
			return err
		}
		dst = &r.dst
	}
	if err := c.SetWriteDeadline(time.Now().Add(100 * time.Millisecond)); err != nil {
		return err
	}
	_, err := c.WriteToUDP(pkt, dst)
	return err
}

// accepts restricts unscoped sources to the selected local prefixes.
func (r route) accepts(src *net.UDPAddr) bool {
	if src.Zone != "" && src.Zone != r.local.Name && src.Zone != strconv.Itoa(r.local.Index) {
		return false
	}
	if src.IP.IsLinkLocalUnicast() {
		return r.network == "udp6" && src.Zone != ""
	}
	if !validLANIP(src.IP, r.local.IP.IsLoopback()) {
		return false
	}
	for _, l := range r.links {
		if l.IP.Equal(src.IP) || (&net.IPNet{IP: l.IP, Mask: l.Mask}).Contains(src.IP) {
			return true
		}
	}
	return false
}

// readPackets waits passively, backing off persistent UDP errors until canceled.
func readPackets(ctx context.Context, c *net.UDPConn, handle func(Message, *net.UDPAddr, int)) {
	buf := make([]byte, udpReadBufBytes)
	var oob []byte
	if raw, err := c.SyscallConn(); err == nil {
		v6 := c.LocalAddr().(*net.UDPAddr).IP.To4() == nil
		_ = raw.Control(func(fd uintptr) {
			if enablePacketInfo(fd, v6) == nil {
				oob = make([]byte, 128)
			}
		})
	}
	delay := time.Millisecond * 10
	for ctx.Err() == nil {
		var n, control int
		var src *net.UDPAddr
		var err error
		if len(oob) > 0 {
			n, control, _, src, err = c.ReadMsgUDP(buf, oob)
		} else {
			n, src, err = c.ReadFromUDP(buf)
		}
		if err != nil {
			if errors.Is(err, net.ErrClosed) || ctx.Err() != nil {
				return
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(delay):
			}
			delay = min(delay*2, time.Second)
			continue
		}
		delay = time.Millisecond * 10
		if src == nil || n < dnsHeaderLen || n == len(buf) {
			continue
		}
		msg, err := DecodeMessage(buf[:n])
		if err == nil && ctx.Err() == nil {
			index := 0
			if control > 0 {
				index = packetIndex(oob[:control])
			}
			handle(msg, src, index)
		}
	}
}
