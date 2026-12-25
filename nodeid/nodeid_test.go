package nodeid

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"testing"
)

func TestFormatAndParse(t *testing.T) {
	want, err := Parse("e4a91c087b3d2f10")
	if err != nil {
		t.Fatalf("Parse canonical failed: %v", err)
	}
	if got := want.Format(); got != "e4a9 1c08 7b3d 2f10" {
		t.Fatalf("Format() = %q, want %q", got, "e4a9 1c08 7b3d 2f10")
	}
	if got := want.Hex(); got != "e4a91c087b3d2f10" {
		t.Fatalf("Hex() = %q, want %q", got, "e4a91c087b3d2f10")
	}
	if got := FormatHex("MG: E4A9-1C08-7B3D-2F10"); got != "e4a9 1c08 7b3d 2f10" {
		t.Fatalf("FormatHex() = %q, want %q", got, "e4a9 1c08 7b3d 2f10")
	}

	validInputs := []string{
		"e4a91c087b3d2f10",
		"E4A91C087B3D2F10",
		"e4a9 1c08 7b3d 2f10",
		"e4a9-1c08-7b3d-2f10",
		"mg:e4a91c087b3d2f10",
		"MG: e4a9 1c08 7b3d 2f10",
		"  mg:e4a9-1c08-7b3d-2f10  ",
	}
	for _, in := range validInputs {
		got, err := Parse(in)
		if err != nil {
			t.Errorf("Parse(%q) unexpected error: %v", in, err)
		}
		if got != want {
			t.Errorf("Parse(%q) = %s, want %s", in, got, want)
		}
	}

	invalidInputs := []struct {
		in      string
		wantErr error
	}{
		{"", ErrInvalidNodeID},
		{"   ", ErrInvalidNodeID},
		{"0000000000000000", ErrZeroNodeID},
		{"0000 0000 0000 0000", ErrZeroNodeID},
		{"mg:0000-0000-0000-0000", ErrZeroNodeID},
		{"e4a91c087b3d2f1", ErrInvalidNodeID},
		{"e4a91c087b3d2f100", ErrInvalidNodeID},
		{"g4a91c087b3d2f10", ErrInvalidNodeID},
		{"e4a9.1c08.7b3d.2f10", ErrInvalidNodeID},
	}
	for _, tc := range invalidInputs {
		if _, err := Parse(tc.in); !errors.Is(err, tc.wantErr) {
			t.Errorf("Parse(%q) err = %v, want %v", tc.in, err, tc.wantErr)
		}
	}
}

func TestJSONRoundTrip(t *testing.T) {
	type doc struct {
		ID NodeID `json:"id,omitempty"`
	}
	orig, _ := Parse("e4a9 1c08 7b3d 2f10")
	b, err := json.Marshal(doc{ID: orig})
	if err != nil {
		t.Fatalf("Marshal failed: %v", err)
	}
	if string(b) != `{"id":"e4a91c087b3d2f10"}` {
		t.Fatalf("unexpected JSON: %s", b)
	}
	var decoded doc
	if err := json.Unmarshal([]byte(`{"id":"mg:E4A9 1C08 7B3D 2F10"}`), &decoded); err != nil {
		t.Fatalf("Unmarshal failed: %v", err)
	}
	if decoded.ID != orig {
		t.Fatalf("decoded = %s, want %s", decoded.ID, orig)
	}
	if err := json.Unmarshal([]byte(`{"id":""}`), &decoded); err != nil {
		t.Fatalf("Unmarshal empty failed: %v", err)
	}
	if !decoded.ID.IsZero() {
		t.Fatalf("expected zero NodeID on empty text, got %s", decoded.ID)
	}
}

func TestDeriveVectors(t *testing.T) {
	expectHMAC := func(payload string) string {
		m := hmac.New(sha256.New, []byte(DomainSeparator))
		m.Write([]byte(payload))
		return hex.EncodeToString(m.Sum(nil)[:8])
	}

	gotWin := Derive("windows", "  ABC-123  ", "00AB12CD")
	wantWin := expectHMAC("windows\x00abc-123\x0000ab12cd")
	if gotWin.Hex() != wantWin {
		t.Fatalf("windows Derive = %s, want %s", gotWin.Hex(), wantWin)
	}

	gotWinFallback := Derive("windows", "ABC-123", "")
	wantWinFallback := expectHMAC("windows\x00abc-123")
	if gotWinFallback.Hex() != wantWinFallback {
		t.Fatalf("windows fallback Derive = %s, want %s", gotWinFallback.Hex(), wantWinFallback)
	}

	gotLinux := Derive("linux", "0123456789abcdef0123456789abcdef\n")
	wantLinux := expectHMAC("linux\x000123456789abcdef0123456789abcdef")
	if gotLinux.Hex() != wantLinux {
		t.Fatalf("linux Derive = %s, want %s", gotLinux.Hex(), wantLinux)
	}

	gotDarwin := Derive("darwin", "PLAT-UUID", "VOL-UUID")
	wantDarwin := expectHMAC("darwin\x00plat-uuid\x00vol-uuid")
	if gotDarwin.Hex() != wantDarwin {
		t.Fatalf("darwin Derive = %s, want %s", gotDarwin.Hex(), wantDarwin)
	}

	if !Derive("windows").IsZero() || !Derive("", "abc").IsZero() {
		t.Fatalf("expected zero NodeID for missing inputs")
	}
}

func TestLocalNodeID(t *testing.T) {
	resetLocalCache()
	id1, err := LocalNodeID()
	if err != nil {
		t.Fatalf("LocalNodeID() error: %v", err)
	}
	if id1.IsZero() || len(id1.Hex()) != HexLen || len(id1.Format()) != 19 {
		t.Fatalf("unexpected LocalNodeID: hex=%q fmt=%q", id1.Hex(), id1.Format())
	}
	id2, err := LocalNodeID()
	if err != nil || id2 != id1 {
		t.Fatalf("LocalNodeID() not deterministic: %s vs %s (err=%v)", id1, id2, err)
	}
}

func TestParseTarget(t *testing.T) {
	tests := []struct {
		raw      string
		wantKind TargetKind
		wantID   string
		wantLeg  string
		wantAddr string
		wantErr  bool
	}{
		{raw: "e4a9 1c08 7b3d 2f10", wantKind: KindNodeID, wantID: "e4a91c087b3d2f10"},
		{raw: "e4a9-1c08-7b3d-2f10", wantKind: KindNodeID, wantID: "e4a91c087b3d2f10"},
		{raw: "e4a91c087b3d2f10", wantKind: KindNodeID, wantID: "e4a91c087b3d2f10"},
		{raw: "mg:e4a91c087b3d2f10", wantKind: KindNodeID, wantID: "e4a91c087b3d2f10"},
		{raw: "MG: E4A9 1C08 7B3D 2F10", wantKind: KindNodeID, wantID: "e4a91c087b3d2f10"},
		{raw: "482916735", wantKind: KindLegacyKyokaiID, wantLeg: "482916735"},
		{raw: "482 916 735", wantKind: KindLegacyKyokaiID, wantLeg: "482916735"},
		{raw: "482-916-735", wantKind: KindLegacyKyokaiID, wantLeg: "482916735"},
		{raw: "192.168.1.50", wantKind: KindAddress, wantAddr: "192.168.1.50"},
		{raw: "192.168.1.50:42891", wantKind: KindAddress, wantAddr: "192.168.1.50:42891"},
		{raw: "[fd7a:115c:a1e0::1]:42891", wantKind: KindAddress, wantAddr: "[fd7a:115c:a1e0::1]:42891"},
		{raw: "::1", wantKind: KindAddress, wantAddr: "::1"},
		{raw: "macbook.local", wantKind: KindAddress, wantAddr: "macbook.local"},
		{raw: "nas.tailnet.ts.net", wantKind: KindAddress, wantAddr: "nas.tailnet.ts.net"},
		{raw: "node.et.net", wantKind: KindAddress, wantAddr: "node.et.net"},
		{raw: "nas.office.mygo.internal", wantKind: KindAddress, wantAddr: "nas.office.mygo.internal"},
		{raw: "https://cloud.example.com/remote.php/dav", wantKind: KindAddress, wantAddr: "https://cloud.example.com/remote.php/dav"},
		{raw: "myhomefileserver", wantKind: KindAddress, wantAddr: "myhomefileserver"},
		{raw: "nas-01", wantKind: KindAddress, wantAddr: "nas-01"},
		{raw: "", wantErr: true},
		{raw: "   ", wantErr: true},
		{raw: "mg:notvalid", wantErr: true},
		{raw: "0000 0000 0000 0000", wantErr: true},
		{raw: "bad\ninput", wantErr: true},
		{raw: "hello world host", wantErr: true},
	}

	for _, tc := range tests {
		got, err := ParseTarget(tc.raw)
		if tc.wantErr {
			if err == nil {
				t.Errorf("ParseTarget(%q) expected error, got %+v", tc.raw, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseTarget(%q) unexpected error: %v", tc.raw, err)
			continue
		}
		if got.Kind != tc.wantKind {
			t.Errorf("ParseTarget(%q).Kind = %q, want %q", tc.raw, got.Kind, tc.wantKind)
		}
		if tc.wantID != "" && got.NodeID.Hex() != tc.wantID {
			t.Errorf("ParseTarget(%q).NodeID = %q, want %q", tc.raw, got.NodeID.Hex(), tc.wantID)
		}
		if tc.wantLeg != "" && got.LegacyID != tc.wantLeg {
			t.Errorf("ParseTarget(%q).LegacyID = %q, want %q", tc.raw, got.LegacyID, tc.wantLeg)
		}
		if tc.wantAddr != "" && got.Address != tc.wantAddr {
			t.Errorf("ParseTarget(%q).Address = %q, want %q", tc.raw, got.Address, tc.wantAddr)
		}
	}
}
