package netaddr

import (
	"context"
	"errors"
	"net"
	"strconv"
	"strings"
)

// lookupPTRAt executes a bounded pure-Go reverse DNS (PTR) lookup against a
// specific local MagicDNS or Hub DNS server without touching the system resolver.
func lookupPTRAt(ctx context.Context, dnsServer, ip string) ([]string, error) {
	server := normalizeDNSServerAddr(dnsServer)
	if server == "" || net.ParseIP(strings.TrimSpace(ip)) == nil {
		return nil, errors.New("netaddr: invalid PTR lookup arguments")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lctx, cancel := context.WithTimeout(ctx, directDNSQueryTimeout)
	defer cancel()
	names, err := newDirectDNSResolver(server).LookupAddr(lctx, ip)
	if err != nil {
		return nil, err
	}
	var clean []string
	seen := map[string]bool{}
	for _, n := range names {
		d := cleanHostDomain(n)
		if d != "" && !seen[d] {
			seen[d] = true
			clean = append(clean, d)
		}
	}
	return clean, nil
}

// lookupHostAt resolves host directly against dnsServer (bypassing OS DNS and
// proxy Fake-IP hijacking), filtering out Fake-IP, sentinel, and reserved results.
func lookupHostAt(ctx context.Context, dnsServer, host string) ([]net.IP, error) {
	server := normalizeDNSServerAddr(dnsServer)
	if server == "" || strings.TrimSpace(host) == "" {
		return nil, errors.New("netaddr: invalid direct host lookup arguments")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	lctx, cancel := context.WithTimeout(ctx, directDNSQueryTimeout)
	defer cancel()
	addrs, err := newDirectDNSResolver(server).LookupIPAddr(lctx, host)
	if err != nil {
		return nil, err
	}
	var out []net.IP
	for _, a := range addrs {
		if a.IP != nil && !IsFakeIP(a.IP) && !IsInvalidProxyOrReservedIP(a.IP) {
			out = append(out, a.IP)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("netaddr: no valid IP returned by direct DNS")
	}
	return out, nil
}

// normalizeDNSServerAddr normalizes raw into host:port, defaulting bare IP
// literals (such as "100.100.100.53") to port 53.
func normalizeDNSServerAddr(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if host, port, err := net.SplitHostPort(s); err == nil {
		host = strings.TrimSpace(host)
		port = strings.TrimSpace(port)
		pn, perr := strconv.Atoi(port)
		if net.ParseIP(host) == nil || perr != nil || pn < 1 || pn > 65535 {
			return ""
		}
		return net.JoinHostPort(host, strconv.Itoa(pn))
	}
	trimmed := strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")
	if ip := net.ParseIP(trimmed); ip != nil {
		return net.JoinHostPort(ip.String(), "53")
	}
	return ""
}

// overlayDomainKind classifies a verified overlay FQDN into KindTailscale,
// KindEasyTier, or fallback.
func overlayDomainKind(fqdn, fallback string) string {
	switch {
	case strings.HasSuffix(fqdn, ".ts.net"):
		return KindTailscale
	case strings.HasSuffix(fqdn, ".et.net"), strings.HasSuffix(fqdn, ".mygo.internal"):
		return KindEasyTier
	default:
		return fallback
	}
}

// verifyDirectHostMatch resolves fqdn directly against dnsServer and reports
// whether at least one valid returned IPv4 equals targetIPv4.
func verifyDirectHostMatch(ctx context.Context, dnsServer, fqdn, targetIPv4 string) bool {
	fwdIPs, err := LookupHostAt(ctx, dnsServer, fqdn)
	if err != nil {
		return false
	}
	for _, fi := range fwdIPs {
		if fv4 := fi.To4(); fv4 != nil && fv4.String() == targetIPv4 {
			return true
		}
	}
	return false
}

// newDirectDNSResolver creates a pure-Go resolver pinned to a single DNS server.
func newDirectDNSResolver(dnsServer string) *net.Resolver {
	return &net.Resolver{
		PreferGo: true,
		Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			d := &net.Dialer{Timeout: directDNSDialTimeout}
			proto := "udp"
			if strings.HasPrefix(network, "tcp") {
				proto = "tcp"
			}
			return d.DialContext(ctx, proto, dnsServer)
		},
	}
}
