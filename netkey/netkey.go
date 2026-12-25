// Package netkey computes deterministic, domain-separated overlay network keys
// compatible 1:1 with Easytier-MyGo's samehost verification protocol, along with
// non-reversible public network identifiers safe to publish over local IPC.
package netkey

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
)

const (
	// DomainSeparator is the prefix hashed into every NetKey, matching
	// Easytier-MyGo/internal/samehost byte-for-byte.
	DomainSeparator = "mygo-same-net"
	// PublicIDDomain separates non-reversible PublicID digests from NetKey HMAC material.
	PublicIDDomain = "mygo-netkey-pub\x00"
)

// NetKey is a 32-byte shared network identifier derived from network credentials.
// Notes: NetKey carries HMAC authentication capability for samehost proofs and
// must never be transmitted in plaintext over unprivileged IPC; publish PublicID instead.
type NetKey [32]byte

// EasyTierKey derives the NetKey for an EasyTier network from its network name
// and secret using the same length-prefixed SHA-256 layout as Easytier-MyGo.
// Inputs: name is the EasyTier network name; secret is the network secret.
// Returns: the 32-byte NetKey.
func EasyTierKey(name, secret string) NetKey {
	return derive("easytier", name, secret)
}

// TailscaleKey derives the NetKey for a Tailscale tailnet from its canonical name.
// Inputs: tailnet is the Tailscale tailnet identifier.
// Returns: the 32-byte NetKey.
func TailscaleKey(tailnet string) NetKey {
	return derive("tailscale", tailnet)
}

// IsZero reports whether k is the all-zero unset key.
func (k NetKey) IsZero() bool {
	var zero NetKey
	return subtle.ConstantTimeCompare(k[:], zero[:]) == 1
}

// Equal compares k and other in constant time.
func (k NetKey) Equal(other NetKey) bool {
	return subtle.ConstantTimeCompare(k[:], other[:]) == 1
}

// PublicID returns a 32-character lowercase hexadecimal non-reversible digest
// of k suitable for bridge status publication and duplicate-network arbitration
// without leaking NetKey HMAC capability or EasyTier network_secret.
// Returns: hex(SHA-256("mygo-netkey-pub\x00" || k[:])[:16]), or "" if k is zero.
func (k NetKey) PublicID() string {
	if k.IsZero() {
		return ""
	}
	h := sha256.New()
	h.Write([]byte(PublicIDDomain))
	h.Write(k[:])
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// derive computes SHA-256(DomainSeparator || u32be(len(p)) || p ...).
func derive(parts ...string) NetKey {
	h := sha256.New()
	h.Write([]byte(DomainSeparator))
	var n [4]byte
	for _, p := range parts {
		binary.BigEndian.PutUint32(n[:], uint32(len(p)))
		h.Write(n[:])
		h.Write([]byte(p))
	}
	var out NetKey
	copy(out[:], h.Sum(nil))
	return out
}
