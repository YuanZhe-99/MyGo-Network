package endpoints

import (
	"fmt"
	"net"
	"strconv"
)

// PortStore persists the TCP port for one service and bind scope. LoadPort
// returns zero when unset. SavePort must commit atomically, retaining the old
// configuration on error. The caller serializes updates for the same scope.
type PortStore interface {
	LoadPort() (uint16, error)
	SavePort(port uint16) error
}

// ListenStoredTCP binds the last saved port, using preferredPort only when
// unset. An occupied port falls back to an OS allocation. A nil store disables
// persistence. The optional ready callback may start serving on the borrowed
// listener and must leave it open. A nil callback means binding is sufficient.
// Publish only after a successful return, when the caller owns the listener.
// Readiness or commit failure closes the new listener and returns no port.
func ListenStoredTCP(host string, preferredPort int, store PortStore, ready func(net.Listener) error) (net.Listener, uint16, error) {
	if preferredPort < 0 || preferredPort > 65535 {
		return nil, 0, fmt.Errorf("endpoints: invalid preferred TCP port %d", preferredPort)
	}
	if store != nil {
		saved, err := store.LoadPort()
		if err != nil {
			return nil, 0, fmt.Errorf("endpoints: load TCP port: %w", err)
		}
		if saved != 0 {
			preferredPort = int(saved)
		}
	}
	ln, port, err := ListenDynamicTCP(host, preferredPort)
	if err != nil {
		return nil, 0, err
	}
	if ready != nil {
		if err := ready(ln); err != nil {
			_ = ln.Close()
			return nil, 0, fmt.Errorf("endpoints: prepare TCP listener: %w", err)
		}
	}
	if store != nil {
		if err := store.SavePort(port); err != nil {
			_ = ln.Close()
			return nil, 0, fmt.Errorf("endpoints: save TCP port: %w", err)
		}
	}
	return ln, port, nil
}

// ListenDynamicTCP binds a TCP listener on host, preferring preferredPort when
// greater than zero (for example a previously persisted dynamic port or a legacy
// default port) and automatically falling back to an OS-allocated ephemeral port
// (host:0) whenever preferredPort is 0 or already occupied.
// Inputs: host bind address (e.g. "", "127.0.0.1", "0.0.0.0"); preferredPort in [0, 65535].
// Returns: the bound net.Listener, the actual allocated TCP port (> 0), or an error.
// Notes: Callers should publish the returned actualPort via bridge.ServiceRegistration
// and peerdisc.FormatMeshHostname so peers connect dynamically without fixed port tables.
func ListenDynamicTCP(host string, preferredPort int) (net.Listener, uint16, error) {
	if preferredPort < 0 || preferredPort > 65535 {
		return nil, 0, fmt.Errorf("endpoints: invalid preferred TCP port %d", preferredPort)
	}
	if preferredPort > 0 {
		addr := net.JoinHostPort(host, strconv.Itoa(preferredPort))
		if ln, err := net.Listen("tcp", addr); err == nil {
			if port, ok := listenerTCPPort(ln); ok {
				return ln, port, nil
			}
			_ = ln.Close()
		}
	}
	ln, err := net.Listen("tcp", net.JoinHostPort(host, "0"))
	if err != nil {
		return nil, 0, err
	}
	port, ok := listenerTCPPort(ln)
	if !ok {
		_ = ln.Close()
		return nil, 0, fmt.Errorf("endpoints: unable to determine allocated TCP port from %v", ln.Addr())
	}
	return ln, port, nil
}

// listenerTCPPort extracts the non-zero uint16 port bound by ln.
func listenerTCPPort(ln net.Listener) (uint16, bool) {
	if ln == nil {
		return 0, false
	}
	ta, ok := ln.Addr().(*net.TCPAddr)
	if !ok || ta.Port <= 0 || ta.Port > 65535 {
		return 0, false
	}
	return uint16(ta.Port), true
}
