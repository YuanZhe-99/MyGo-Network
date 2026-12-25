// Package peerdisc provides unified, domain-neutral Channel 1 (App Network
// Assistant EasyTier/Tailscale), Channel 2 (standalone no_tun EasyTier), and
// Channel 3 (zero-custom-port LAN mDNS / DNS-SD via landisc) NodeID peer
// discovery, dynamic-port mesh hostname encoding/parsing, and battery-safe
// on-demand peer resolution with zero fixed app port tables.
package peerdisc

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"

	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

const (
	// MaxEasyTierHostnameBytes is EasyTier's maximum UTF-8 hostname length in bytes.
	MaxEasyTierHostnameBytes = 32
	// MaxMeshServicePrefixBytes caps the sanitized <svc> prefix in FormatMeshHostname
	// so "<svc>-<16hex>-<4hexport>" fits within 30 bytes (<= MaxEasyTierHostnameBytes).
	MaxMeshServicePrefixBytes = 8
)

// HostIdentity holds structured peer identity and optional dynamic service port
// extracted from a raw overlay hostname.
type HostIdentity struct {
	Service     string        `json:"service,omitempty"`
	Kind        string        `json:"kind,omitempty"`
	NodeID      nodeid.NodeID `json:"node_id,omitempty"`
	Port        uint16        `json:"port,omitempty"`
	LegacyID    string        `json:"legacy_id,omitempty"`
	DisplayName string        `json:"display_name,omitempty"`
	Raw         string        `json:"raw,omitempty"`
}

// FormatMeshHostname encodes (service, 16-hex NodeID, dynamic TCP/UDP port) into
// EasyTier's compact 32-byte hostname budget:
//   - With non-zero port: "<svc>-<16hex>-<4hexport>" (max 30 bytes, e.g. "af-6dfc47e6b1f97ee5-b8d8")
//   - With zero port:     "<svc>-<16hex>" (max 25 bytes)
//
// Inputs: service identifier (sanitized to <= 8 lowercase ASCII chars), nodeIDHex
// (bare 16-hex, 4x4 grouped, or mg:-prefixed), and dynamic port (0 omits port suffix).
// Returns: a deterministic ASCII hostname of at most 32 bytes that ParseMeshHostname round-trips.
func FormatMeshHostname(service, nodeIDHex string, port uint16) string {
	svc := sanitizeMeshServicePrefix(service)
	var idHex string
	if parsed, err := nodeid.Parse(nodeIDHex); err == nil {
		idHex = parsed.Hex()
	}
	if idHex == "" {
		return svc
	}
	if port > 0 {
		if svc != "" {
			return fmt.Sprintf("%s-%s-%04x", svc, idHex, port)
		}
		return fmt.Sprintf("%s-%04x", idHex, port)
	}
	if svc != "" {
		return svc + "-" + idHex
	}
	return idHex
}

// ParseMeshHostname extracts Service, 64-bit NodeID, dynamic Port, and optional
// Kind, LegacyID, and DisplayName from a raw EasyTier or Tailscale overlay hostname.
// Recognized patterns:
//   - Canonical dynamic-port format: "<svc>-<16hex>-<4hexport>" (or "<16hex>-<4hexport>")
//   - Legacy typed format:           "<svc>-<kind>-<16hex> <label>" (e.g. "AF-p-<16hex> Phone")
//   - Legacy prefix/label format:    "<svc>-<16hex>" or "<label>-<16hex>" (with optional " <label>")
//   - Legacy 9-digit format:         "<svc>-<9digit>" (e.g. "kyokai-482916735")
//   - Bare / prefixed NodeID:        "<16hex>" or "mg:<16hex>" (with optional " <label>")
//
// Inputs: raw overlay hostname (optionally carrying a .et.net, .ts.net, .mygo.internal, or .local suffix).
// Returns: the parsed HostIdentity (with Port=0 for legacy formats without encoded ports) and ok=true.
func ParseMeshHostname(raw string) (HostIdentity, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return HostIdentity{}, false
	}

	head, tail := splitFirstWhitespace(trimmed)
	if tail == "" {
		head = stripOverlaySuffix(head)
	}
	if head == "" {
		return HostIdentity{}, false
	}

	// 1. Direct "mg:<16hex>" or bare 16-hex token.
	if len(head) == nodeid.HexLen || (len(head) >= 3 && strings.EqualFold(head[:3], "mg:")) {
		if id, err := nodeid.Parse(head); err == nil {
			return HostIdentity{
				NodeID:      id,
				DisplayName: tail,
				Raw:         raw,
			}, true
		}
	}

	segs := strings.Split(head, "-")
	if len(segs) < 2 {
		return HostIdentity{}, false
	}

	// 2. Canonical v0.2.0 dynamic-port format: "<svc>-<16hex>-<4hexport>" or "<16hex>-<4hexport>".
	last := segs[len(segs)-1]
	prev := segs[len(segs)-2]
	if len(last) == 4 && len(prev) == nodeid.HexLen {
		if port, ok := parseHexPort(last); ok {
			if id, err := nodeid.Parse(prev); err == nil {
				svcSegs := segs[:len(segs)-2]
				svc := strings.ToLower(strings.TrimSpace(strings.Join(svcSegs, "-")))
				return HostIdentity{
					Service:     svc,
					NodeID:      id,
					Port:        port,
					DisplayName: tail,
					Raw:         raw,
				}, true
			}
		}
	}

	// 3. Legacy 16-hex formats ending in "-<16hex>" (Port = 0).
	if len(last) == nodeid.HexLen {
		if id, err := nodeid.Parse(last); err == nil {
			out := HostIdentity{
				NodeID: id,
				Raw:    raw,
			}
			prefixSegs := segs[:len(segs)-1]
			switch len(prefixSegs) {
			case 1:
				p0 := strings.TrimSpace(prefixSegs[0])
				if p0 == "" {
					return HostIdentity{}, false
				}
				out.Service = strings.ToLower(p0)
				if tail != "" {
					out.DisplayName = tail
				} else {
					out.DisplayName = p0
				}
			case 2:
				p0 := strings.TrimSpace(prefixSegs[0])
				p1 := strings.TrimSpace(prefixSegs[1])
				if p0 == "" || p1 == "" {
					return HostIdentity{}, false
				}
				out.Service = strings.ToLower(p0)
				out.Kind = strings.ToLower(p1)
				out.DisplayName = tail
			default:
				lastPre := strings.TrimSpace(prefixSegs[len(prefixSegs)-1])
				if tail != "" || isKnownHostnameKind(lastPre) {
					out.Service = strings.ToLower(strings.Join(prefixSegs[:len(prefixSegs)-1], "-"))
					out.Kind = strings.ToLower(lastPre)
					out.DisplayName = tail
				} else {
					out.Service = strings.ToLower(strings.TrimSpace(prefixSegs[0]))
					out.DisplayName = strings.Join(prefixSegs, "-")
				}
			}
			return out, true
		}
	}

	// 4. Legacy 9-digit decimal format: "<svc>-<9digit>" (e.g. "kyokai-482916735").
	if len(last) == 9 && isAllASCIIDigits(last) {
		svcSegs := segs[:len(segs)-1]
		svc := strings.ToLower(strings.TrimSpace(strings.Join(svcSegs, "-")))
		if svc != "" {
			return HostIdentity{
				Service:     svc,
				LegacyID:    last,
				DisplayName: tail,
				Raw:         raw,
			}, true
		}
	}

	return HostIdentity{}, false
}

// sanitizeMeshServicePrefix normalizes service into <= 8 lowercase ASCII [a-z0-9-] chars.
func sanitizeMeshServicePrefix(s string) string {
	var b strings.Builder
	prevHyphen := true
	for _, r := range strings.ToLower(strings.TrimSpace(s)) {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevHyphen = false
		case r == '-' || r == '_' || unicode.IsSpace(r):
			if !prevHyphen {
				b.WriteByte('-')
				prevHyphen = true
			}
		}
	}
	out := strings.TrimRight(b.String(), "-")
	if len(out) > MaxMeshServicePrefixBytes {
		out = strings.TrimRight(out[:MaxMeshServicePrefixBytes], "-")
	}
	return out
}

// parseHexPort parses a 4-character hex string into a non-zero uint16 port.
func parseHexPort(s string) (uint16, bool) {
	if len(s) != 4 {
		return 0, false
	}
	for i := 0; i < 4; i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(s, 16, 16)
	if err != nil || v == 0 {
		return 0, false
	}
	return uint16(v), true
}

// isKnownHostnameKind reports whether seg is a common MyGo peer-role kind segment.
func isKnownHostnameKind(seg string) bool {
	switch strings.ToLower(strings.TrimSpace(seg)) {
	case "host", "peer", "node", "client", "device", "server", "srv", "hub", "ctl", "h", "p", "d", "c":
		return true
	default:
		return false
	}
}

// isAllASCIIDigits reports whether s consists solely of ASCII decimal digits.
func isAllASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// splitFirstWhitespace divides s into the leading non-whitespace token and trimmed remainder.
func splitFirstWhitespace(s string) (string, string) {
	idx := strings.IndexFunc(s, unicode.IsSpace)
	if idx < 0 {
		return s, ""
	}
	return s[:idx], strings.TrimSpace(s[idx+1:])
}

// stripOverlaySuffix strips known overlay DNS suffixes from a single-token hostname.
func stripOverlaySuffix(s string) string {
	lower := strings.ToLower(strings.TrimSuffix(s, "."))
	for _, suf := range []string{".mygo.internal", ".et.net", ".ts.net", ".local"} {
		if strings.HasSuffix(lower, suf) {
			if dot := strings.IndexByte(s, '.'); dot > 0 {
				return s[:dot]
			}
		}
	}
	return s
}
