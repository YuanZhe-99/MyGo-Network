package netkey

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"testing"
)

func TestSamehostBinaryCompatibility(t *testing.T) {
	refNetKey := func(parts ...string) [32]byte {
		h := sha256.New()
		h.Write([]byte("mygo-same-net"))
		for _, p := range parts {
			var n [4]byte
			binary.BigEndian.PutUint32(n[:], uint32(len(p)))
			h.Write(n[:])
			h.Write([]byte(p))
		}
		var k [32]byte
		copy(k[:], h.Sum(nil))
		return k
	}

	etGot := EasyTierKey("home-net", "super-secret")
	etWant := refNetKey("easytier", "home-net", "super-secret")
	if etGot != etWant {
		t.Fatalf("EasyTierKey mismatch:\ngot  %x\nwant %x", etGot, etWant)
	}

	tsGot := TailscaleKey("example.ts.net")
	tsWant := refNetKey("tailscale", "example.ts.net")
	if tsGot != tsWant {
		t.Fatalf("TailscaleKey mismatch:\ngot  %x\nwant %x", tsGot, tsWant)
	}

	// Length-prefix prevents concatenation collisions.
	if EasyTierKey("ab", "c").Equal(EasyTierKey("a", "bc")) {
		t.Fatalf("expected length-prefixed keys to differ")
	}
	if EasyTierKey("x", "").Equal(TailscaleKey("x")) {
		t.Fatalf("expected EasyTier and Tailscale keys to differ")
	}
}

func TestPublicIDNonReversible(t *testing.T) {
	k := EasyTierKey("studio", "top-secret-passphrase")
	if k.IsZero() {
		t.Fatal("derived key should not be zero")
	}

	pub := k.PublicID()
	if len(pub) != 32 {
		t.Fatalf("PublicID length = %d, want 32", len(pub))
	}

	h := sha256.New()
	h.Write([]byte("mygo-netkey-pub\x00"))
	h.Write(k[:])
	wantPub := hex.EncodeToString(h.Sum(nil)[:16])
	if pub != wantPub {
		t.Fatalf("PublicID = %q, want %q", pub, wantPub)
	}

	rawPrefix := hex.EncodeToString(k[:16])
	if pub == rawPrefix {
		t.Fatal("PublicID must not expose raw NetKey bytes")
	}

	var zero NetKey
	if !zero.IsZero() || zero.PublicID() != "" {
		t.Fatalf("zero NetKey should return empty PublicID, got %q", zero.PublicID())
	}
}
