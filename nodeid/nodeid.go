// Package nodeid computes, formats, parses, and classifies MyGo's unified
// 64-bit (16-hex, 4x4 grouped) NodeID across Desktop and Android devices.
package nodeid

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"
	"sync"
	"time"
	"unicode"
)

const (
	// Size is the raw byte length of a canonical MyGo NodeID (64 bits).
	Size = 8
	// HexLen is the compact lowercase hexadecimal string length of a NodeID.
	HexLen = 16
	// DomainSeparator is the HMAC key used to derive deterministic OS-bound NodeIDs.
	DomainSeparator = "mygo/node-id/v1"
)

var (
	// ErrInvalidNodeID reports a malformed NodeID textual representation.
	ErrInvalidNodeID = errors.New("nodeid: invalid node ID")
	// ErrZeroNodeID reports an all-zero NodeID value, which is reserved for unset fields.
	ErrZeroNodeID = errors.New("nodeid: zero node ID is not allowed")
	// ErrUnavailable reports that the local platform fingerprint or Android provider is unavailable.
	ErrUnavailable = errors.New("nodeid: local node ID unavailable")
	// ErrInvalidTarget reports an empty or syntactically invalid user connection target.
	ErrInvalidTarget = errors.New("nodeid: invalid connection target")
)

// NodeID is MyGo's canonical 64-bit device identifier formatted as 4x4 lowercase
// hexadecimal groups (for example, "e4a9 1c08 7b3d 2f10") in user interfaces.
type NodeID [Size]byte

// IsZero reports whether id is the zero (unset) NodeID.
func (id NodeID) IsZero() bool {
	return id == NodeID{}
}

// Hex returns the canonical 16-character lowercase hexadecimal encoding of id,
// or an empty string when id is zero.
func (id NodeID) Hex() string {
	if id.IsZero() {
		return ""
	}
	return hex.EncodeToString(id[:])
}

// String returns the canonical compact lowercase hexadecimal encoding of id.
func (id NodeID) String() string {
	return id.Hex()
}

// Format returns id grouped into four 4-character lowercase hex blocks separated
// by single ASCII spaces (e.g. "e4a9 1c08 7b3d 2f10"), or "" when id is zero.
func (id NodeID) Format() string {
	h := id.Hex()
	if h == "" {
		return ""
	}
	return h[0:4] + " " + h[4:8] + " " + h[8:12] + " " + h[12:16]
}

// MarshalText encodes id as its canonical 16-character lowercase hex string
// (or empty slice when zero) for JSON and text serialization.
func (id NodeID) MarshalText() ([]byte, error) {
	if id.IsZero() {
		return []byte(""), nil
	}
	return []byte(id.Hex()), nil
}

// UnmarshalText decodes id from canonical hex, 4x4 grouped hex, hyphenated hex,
// or "mg:" prefixed hex. An empty string resets id to the zero value.
func (id *NodeID) UnmarshalText(text []byte) error {
	s := strings.TrimSpace(string(text))
	if s == "" {
		*id = NodeID{}
		return nil
	}
	parsed, err := Parse(s)
	if err != nil {
		return err
	}
	*id = parsed
	return nil
}

// Parse parses a textual NodeID accepting bare 16-hex, space-separated groups,
// hyphen-separated groups, and an optional case-insensitive "mg:" prefix.
// Inputs: raw user or wire NodeID text.
// Returns: the parsed non-zero NodeID, or ErrInvalidNodeID / ErrZeroNodeID.
func Parse(raw string) (NodeID, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return NodeID{}, ErrInvalidNodeID
	}
	if len(s) >= 3 && strings.EqualFold(s[:3], "mg:") {
		s = strings.TrimSpace(s[3:])
	}
	var cleaned strings.Builder
	cleaned.Grow(HexLen)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '-' {
			continue
		}
		if !isASCIIHex(c) {
			return NodeID{}, fmt.Errorf("%w: %q", ErrInvalidNodeID, raw)
		}
		if cleaned.Len() >= HexLen {
			return NodeID{}, fmt.Errorf("%w: %q", ErrInvalidNodeID, raw)
		}
		cleaned.WriteByte(toLowerASCII(c))
	}
	if cleaned.Len() != HexLen {
		return NodeID{}, fmt.Errorf("%w: %q", ErrInvalidNodeID, raw)
	}
	var id NodeID
	if _, err := hex.Decode(id[:], []byte(cleaned.String())); err != nil {
		return NodeID{}, fmt.Errorf("%w: %v", ErrInvalidNodeID, err)
	}
	if id.IsZero() {
		return NodeID{}, ErrZeroNodeID
	}
	return id, nil
}

// FormatHex parses raw as a NodeID and returns its 4x4 formatted display string,
// or an empty string if raw is not a valid non-zero NodeID.
func FormatHex(raw string) string {
	id, err := Parse(raw)
	if err != nil {
		return ""
	}
	return id.Format()
}

// Derive computes a deterministic NodeID from a platform label and one or more
// OS fingerprint components using HMAC-SHA256("mygo/node-id/v1", platform + "\x00" + parts...).
// Inputs: platform (e.g. "windows", "linux", "darwin", "android") and raw OS fingerprint parts.
// Returns: a non-zero NodeID, or the zero NodeID when platform or all parts are empty.
// Notes: Blank parts are omitted for v1 compatibility. Installation readers must
// validate all required components before calling Derive.
func Derive(platform string, parts ...string) NodeID {
	plat := strings.ToLower(strings.TrimSpace(platform))
	if plat == "" {
		return NodeID{}
	}
	clean := make([]string, 0, len(parts)+1)
	clean = append(clean, plat)
	for _, p := range parts {
		v := strings.ToLower(strings.TrimSpace(p))
		if v != "" {
			clean = append(clean, v)
		}
	}
	if len(clean) < 2 {
		return NodeID{}
	}
	mac := hmac.New(sha256.New, []byte(DomainSeparator))
	mac.Write([]byte(strings.Join(clean, "\x00")))
	sum := mac.Sum(nil)
	var id NodeID
	copy(id[:], sum[:Size])
	if id.IsZero() {
		id[Size-1] = 1
	}
	return id
}

// TargetKind classifies a single-box user connection target.
type TargetKind string

const (
	// KindNodeID identifies a unified 64-bit MyGo NodeID (4x4 hex, mg: prefix, or bare 16-hex).
	KindNodeID TargetKind = "node_id"
	// KindLegacyKyokaiID identifies a legacy 9-digit decimal Kyokai host ID.
	KindLegacyKyokaiID TargetKind = "legacy_kyokai_id"
	// KindAddress identifies an IP literal, host:port, domain name, or URL.
	KindAddress TargetKind = "address"
)

// Target holds the parsed and classified result of ParseTarget.
type Target struct {
	Kind     TargetKind `json:"kind"`
	Raw      string     `json:"raw"`
	NodeID   NodeID     `json:"node_id,omitempty"`
	LegacyID string     `json:"legacy_id,omitempty"`
	Address  string     `json:"address,omitempty"`
}

// ParseTarget unambiguously classifies a user-entered connection string into a
// unified NodeID, a legacy 9-digit Kyokai ID, or a direct network address/URL.
// Inputs: raw user input string.
// Returns: a populated Target struct, or ErrInvalidTarget on empty/malformed input.
func ParseTarget(raw string) (Target, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return Target{}, ErrInvalidTarget
	}
	for _, r := range s {
		if unicode.IsControl(r) {
			return Target{}, fmt.Errorf("%w: control character in input", ErrInvalidTarget)
		}
	}

	// Explicit URL schemes (http://, https://, tcp://, etc.) are always addresses.
	if strings.Contains(s, "://") {
		if hasWhitespace(s) {
			return Target{}, fmt.Errorf("%w: whitespace in URL", ErrInvalidTarget)
		}
		return Target{Kind: KindAddress, Raw: s, Address: s}, nil
	}

	// Explicit mg: prefix always requires a valid NodeID.
	if len(s) >= 3 && strings.EqualFold(s[:3], "mg:") {
		id, err := Parse(s)
		if err != nil {
			return Target{}, fmt.Errorf("%w: %v", ErrInvalidTarget, err)
		}
		return Target{Kind: KindNodeID, Raw: s, NodeID: id}, nil
	}

	// Dots, slashes, brackets, or colons denote IPs, host:port, FQDNs, or URLs.
	if strings.ContainsAny(s, "./[]:") {
		if hasWhitespace(s) {
			return Target{}, fmt.Errorf("%w: whitespace in address", ErrInvalidTarget)
		}
		if net.ParseIP(strings.TrimSuffix(strings.TrimPrefix(s, "["), "]")) != nil {
			return Target{Kind: KindAddress, Raw: s, Address: s}, nil
		}
		return Target{Kind: KindAddress, Raw: s, Address: s}, nil
	}

	// Check stripped spaces/hyphens for legacy 9-digit Kyokai ID or 16-hex NodeID.
	compact, ok := stripSpacesAndHyphens(s)
	if ok {
		if len(compact) == 9 && isAllASCIIDigits(compact) {
			return Target{Kind: KindLegacyKyokaiID, Raw: s, LegacyID: compact}, nil
		}
		if len(compact) == HexLen && isAllASCIIHex(compact) {
			id, err := Parse(compact)
			if err != nil {
				return Target{}, fmt.Errorf("%w: %v", ErrInvalidTarget, err)
			}
			return Target{Kind: KindNodeID, Raw: s, NodeID: id}, nil
		}
	}

	// Bare single-label hostname (must not contain internal whitespace).
	if hasWhitespace(s) {
		return Target{}, fmt.Errorf("%w: unexpected whitespace in %q", ErrInvalidTarget, raw)
	}
	return Target{Kind: KindAddress, Raw: s, Address: s}, nil
}

var (
	localMu         sync.Mutex
	currentRead     *identityRead
	androidProvider func() (NodeID, error)
)

// identityRead shares a single calculation within a provider generation.
type identityRead struct {
	done  chan struct{}
	id    NodeID
	err   error
	retry time.Time
}

// volumeIdentity requires both v1 components so that transient permission or tool
// failures cannot silently mint a different identity for the same installation.
func volumeIdentity(platform, device, volume string) (NodeID, error) {
	if strings.TrimSpace(device) == "" || strings.TrimSpace(volume) == "" {
		return NodeID{}, ErrUnavailable
	}
	return Derive(platform, device, volume), nil
}

// validMachineID accepts the standard 128-bit machine-id format and rejects placeholders.
func validMachineID(s string) bool {
	return len(s) == 32 && isAllASCIIHex(s) && strings.Trim(s, "0") != ""
}

// RegisterAndroidProvider installs the Android consensus provider invoked by
// LocalNodeID on Android builds. Passing nil clears the provider.
// Side effects: invalidates any cached LocalNodeID value.
func RegisterAndroidProvider(fn func() (NodeID, error)) {
	localMu.Lock()
	androidProvider = fn
	currentRead = nil
	localMu.Unlock()
}

// LocalNodeID returns this machine's deterministic 64-bit NodeID, computing and
// caching it on first call. The ID stays stable across uninstall/reinstall and
// across User vs Helper privileges, changing only when the OS is reinstalled.
// Returns: the machine's non-zero NodeID, or ErrUnavailable if platform identity cannot be read.
func LocalNodeID() (NodeID, error) {
	return readLocalID(computeLocalNodeID)
}

// readLocalID never holds the registration lock across platform I/O. A replacement
// invalidates both the result and any computation in progress.
func readLocalID(compute func(func() (NodeID, error)) (NodeID, error)) (NodeID, error) {
	for {
		localMu.Lock()
		r := currentRead
		if r == nil {
			r = &identityRead{done: make(chan struct{})}
			currentRead = r
			provider := androidProvider
			localMu.Unlock()
			r.id, r.err = compute(provider)
			if r.err != nil {
				r.id = NodeID{}
			} else if r.id.IsZero() {
				r.err = ErrUnavailable
			}
			if r.err != nil {
				r.retry = time.Now().Add(time.Second)
			}
			close(r.done)
		} else {
			localMu.Unlock()
			<-r.done
		}
		localMu.Lock()
		valid := currentRead == r
		if valid && r.err != nil && !time.Now().Before(r.retry) {
			currentRead = nil
			valid = false
		}
		localMu.Unlock()
		if valid {
			return r.id, r.err
		}
	}
}

// resetLocalCache clears the cached local NodeID for deterministic unit tests.
func resetLocalCache() {
	localMu.Lock()
	currentRead = nil
	localMu.Unlock()
}

// isASCIIHex reports whether b is an ASCII hexadecimal digit.
func isASCIIHex(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

// toLowerASCII lowercases an ASCII letter byte.
func toLowerASCII(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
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

// isAllASCIIHex reports whether s consists solely of ASCII hexadecimal digits.
func isAllASCIIHex(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isASCIIHex(s[i]) {
			return false
		}
	}
	return true
}

// hasWhitespace reports whether s contains any Unicode whitespace character.
func hasWhitespace(s string) bool {
	for _, r := range s {
		if unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

// stripSpacesAndHyphens removes ASCII spaces and hyphens from s, returning
// ok=false if any other non-alphanumeric separator appears.
func stripSpacesAndHyphens(s string) (string, bool) {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c == ' ' || c == '-' {
			continue
		}
		if (c >= '0' && c <= '9') || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') {
			b.WriteByte(c)
			continue
		}
		return "", false
	}
	return b.String(), b.Len() > 0
}
