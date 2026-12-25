//go:build windows

package landisc

import (
	"errors"
	"net"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// reuseControl configures SO_REUSEADDR and disables SIO_UDP_CONNRESET before bind
// so multiple MyGo apps and Windows Dnscache coexist on UDP :5353 without ICMP reset errors.
func reuseControl(_, _ string, c syscall.RawConn) error {
	var sockErr error
	err := c.Control(func(fd uintptr) {
		h := windows.Handle(fd)
		if e := windows.SetsockoptInt(h, windows.SOL_SOCKET, windows.SO_REUSEADDR, 1); e != nil {
			sockErr = e
			return
		}
		disableUDPConnResetHandle(h)
	})
	if err != nil {
		return err
	}
	return sockErr
}

// disableUDPConnReset suppresses Windows WSAECONNRESET (10054) errors triggered
// by ICMP Port Unreachable packets on unconnected UDP sockets.
func disableUDPConnReset(conn *net.UDPConn) {
	if conn == nil {
		return
	}
	raw, err := conn.SyscallConn()
	if err != nil {
		return
	}
	_ = raw.Control(func(fd uintptr) {
		disableUDPConnResetHandle(windows.Handle(fd))
	})
}

func disableUDPConnResetHandle(h windows.Handle) {
	var inBuf uint32
	var bytesReturned uint32
	_ = windows.WSAIoctl(
		h,
		windows.SIO_UDP_CONNRESET,
		(*byte)(unsafe.Pointer(&inBuf)),
		uint32(unsafe.Sizeof(inBuf)),
		nil,
		0,
		&bytesReturned,
		nil,
		0,
	)
}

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
		h := windows.Handle(fd)
		if e := windows.SetsockoptInt(h, windows.IPPROTO_IP, windows.IP_MULTICAST_TTL, ttl); e != nil {
			sockErr = e
			return
		}
		if e := windows.SetsockoptInt(h, windows.IPPROTO_IP, windows.IP_MULTICAST_LOOP, loopInt); e != nil {
			sockErr = e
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
		mreq := &windows.IPMreq{
			Multiaddr: group,
			Interface: ifaceIP,
		}
		e := windows.SetsockoptIPMreq(windows.Handle(fd), windows.IPPROTO_IP, windows.IP_ADD_MEMBERSHIP, mreq)
		if e != nil && !errors.Is(e, windows.WSAEADDRINUSE) {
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
		sockErr = windows.SetsockoptInet4Addr(windows.Handle(fd), windows.IPPROTO_IP, windows.IP_MULTICAST_IF, ifaceIP)
	}); err != nil {
		return err
	}
	return sockErr
}
