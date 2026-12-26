//go:build linux || darwin || freebsd || openbsd || netbsd || dragonfly

package landisc

import (
	"errors"
	"net"
	"runtime"
	"syscall"

	"golang.org/x/sys/unix"
)

// setupIPv6 selects a link and optionally subscribes to its mDNS group.
func setupIPv6(fd uintptr, group [16]byte, index int, join bool) error {
	if err := unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_MULTICAST_HOPS, mdnsMulticastTTL); err != nil {
		return err
	}
	if err := unix.SetsockoptInt(int(fd), unix.IPPROTO_IPV6, unix.IPV6_MULTICAST_IF, index); err != nil {
		return err
	}
	if join {
		return unix.SetsockoptIPv6Mreq(int(fd), unix.IPPROTO_IPV6, unix.IPV6_JOIN_GROUP, &unix.IPv6Mreq{Multiaddr: group, Interface: uint32(index)})
	}
	return nil
}

// reuseControl configures SO_REUSEADDR and SO_REUSEPORT before bind so multiple
// MyGo apps and OS mDNS daemons (mDNSResponder, avahi) coexist on UDP :5353.
func reuseControl(_, _ string, c syscall.RawConn) error {
	var sockErr error
	err := c.Control(func(fd uintptr) {
		if e := unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEADDR, 1); e != nil {
			sockErr = e
			return
		}
		if e := unix.SetsockoptInt(int(fd), unix.SOL_SOCKET, unix.SO_REUSEPORT, 1); e != nil && !errors.Is(e, unix.ENOPROTOOPT) {
			sockErr = e
		}
	})
	if err != nil {
		return err
	}
	return sockErr
}

// disableUDPConnReset is a no-op on Unix platforms.
func disableUDPConnReset(_ *net.UDPConn) {}

// configureMulticastSocket configures IP_MULTICAST_TTL and IP_MULTICAST_LOOP on conn.
func configureMulticastSocket(conn *net.UDPConn, ttl int, loop bool) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	loopInt := 0
	if loop {
		loopInt = 1
	}
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		switch runtime.GOOS {
		case "darwin", "freebsd", "openbsd", "netbsd", "dragonfly":
			if e := unix.SetsockoptByte(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_TTL, byte(ttl)); e != nil {
				sockErr = e
				return
			}
			if e := unix.SetsockoptByte(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_LOOP, byte(loopInt)); e != nil {
				sockErr = e
			}
		default:
			if e := unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_TTL, ttl); e != nil {
				sockErr = e
				return
			}
			if e := unix.SetsockoptInt(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_LOOP, loopInt); e != nil {
				sockErr = e
			}
		}
	}); err != nil {
		return err
	}
	return sockErr
}

// joinMulticastGroup adds conn to IPv4 multicast group on interface ifaceIP.
func joinMulticastGroup(conn *net.UDPConn, group, ifaceIP [4]byte) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		mreq := &unix.IPMreq{
			Multiaddr: group,
			Interface: ifaceIP,
		}
		e := unix.SetsockoptIPMreq(int(fd), unix.IPPROTO_IP, unix.IP_ADD_MEMBERSHIP, mreq)
		if e != nil && !errors.Is(e, unix.EADDRINUSE) {
			sockErr = e
		}
	}); err != nil {
		return err
	}
	return sockErr
}

// setMulticastInterface selects the outgoing IPv4 multicast interface on conn.
func setMulticastInterface(conn *net.UDPConn, ifaceIP [4]byte) error {
	raw, err := conn.SyscallConn()
	if err != nil {
		return err
	}
	var sockErr error
	if err := raw.Control(func(fd uintptr) {
		sockErr = unix.SetsockoptInet4Addr(int(fd), unix.IPPROTO_IP, unix.IP_MULTICAST_IF, ifaceIP)
	}); err != nil {
		return err
	}
	return sockErr
}
