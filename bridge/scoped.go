package bridge

import (
	"context"
	"net"
	"net/netip"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

// ProxyScope selects a confirmed proxy upgrade or a uniquely attributable legacy route.
// A nonempty return value requires OpenSOCKS5ForNetwork. Errors must never fall back to direct dialing.
func ProxyScope(st Status, selected, host string, peers []PeerRecord) (string, error) {
	live := make(map[string]NetworkStatus)
	for _, n := range st.Networks {
		if n.Connected && n.ID != "" {
			live[n.ID] = n
		}
	}
	if selected != "" {
		n, ok := live[selected]
		if !ok {
			return "", ErrUnavailable
		}
		if n.ScopedSOCKS5 {
			return selected, nil
		}
	}
	if len(live) <= 1 {
		return "", nil
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.TrimSuffix(host, ".")
	ip, _ := netip.ParseAddr(host)
	eq := func(raw string) bool { v, err := netip.ParseAddr(raw); return err == nil && v.Unmap() == ip.Unmap() }
	owner := ""
	for _, p := range SplitPeerPaths(peers) {
		if ip.IsValid() {
			if !slices.ContainsFunc(p.IPv4s, eq) && !slices.ContainsFunc(p.IPv6s, eq) {
				continue
			}
		} else if host == "" || !strings.EqualFold(host, strings.TrimSuffix(p.ScopedDomain, ".")) {
			continue
		}
		if len(p.NetworkIDs) != 1 {
			return "", ErrUnavailable
		}
		id := p.NetworkIDs[0]
		if _, ok := live[id]; !ok {
			continue
		}
		if owner != "" && owner != id {
			return "", ErrUnavailable
		}
		owner = id
	}
	if selected != "" && owner != selected {
		return "", ErrUnavailable
	}
	if owner != "" && live[owner].ScopedSOCKS5 {
		return owner, nil
	}
	return "", nil
}

// ScopedSOCKS5Handler prepares a network-specific proxy before the server acknowledges it.
// Preparation must not acquire a stream resource. The returned function runs only after upgrade.
type ScopedSOCKS5Handler interface {
	PrepareSOCKS5(context.Context, Caller, string) (func(net.Conn) error, error)
}

// validProxyScope permits only a bounded, exact network identifier in a proxy upgrade.
func validProxyScope(h ForwardHeader) bool {
	id := h.NetworkID
	return id != "" && len(id) <= 128 && utf8.ValidString(id) && strings.TrimSpace(id) == id && strings.IndexFunc(id, unicode.IsControl) < 0 && h == (ForwardHeader{NetworkID: id})
}

// OpenSOCKS5ForNetwork requires explicit confirmation of the hub's local network ID.
// An older server may ignore Forward, so failure or a missing echo must never fall back silently.
func (c *Client) OpenSOCKS5ForNetwork(ctx context.Context, networkID string) (net.Conn, error) {
	scope := ForwardHeader{NetworkID: networkID}
	if !validProxyScope(scope) {
		return nil, &APIError{Code: CodeInvalid, Message: "invalid proxy network"}
	}
	return c.openSOCKS5(ctx, &scope)
}
