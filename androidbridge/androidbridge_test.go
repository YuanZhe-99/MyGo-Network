package androidbridge

import (
	"context"
	"net"
	"path/filepath"
	"strings"
	"testing"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

func TestCertAllowlist(t *testing.T) {
	officialA := strings.Repeat("aa", 32)
	officialBColon := strings.Join(func() []string {
		p := make([]string, 32)
		for i := range p {
			p[i] = "BB"
		}
		return p
	}(), ":")
	debugSelf := strings.Repeat("cc", 32)
	unknown := strings.Repeat("dd", 32)

	allow := NewCertAllowlist([]string{officialA, officialBColon}, true)
	if !allow.IsAuthorized([]string{strings.ToUpper(officialA)}, nil) {
		t.Fatal("expected pinned officialA cert to be authorized")
	}
	if !allow.IsAuthorized([]string{strings.Repeat("bb", 32)}, nil) {
		t.Fatal("expected colon-normalized officialB cert to be authorized")
	}
	if !allow.IsAuthorized([]string{debugSelf}, []string{debugSelf}) {
		t.Fatal("expected debug same-signer cert to be authorized")
	}
	if allow.IsAuthorized([]string{unknown}, []string{debugSelf}) {
		t.Fatal("unknown cert must be rejected")
	}
	if allow.IsAuthorized(nil, []string{debugSelf}) {
		t.Fatal("empty caller certs must fail closed")
	}
	// Multi-signer packages MUST match ALL active signers, never partial match.
	if allow.IsAuthorized([]string{officialA, unknown}, []string{debugSelf}) {
		t.Fatal("multi-signer caller with an untrusted second cert must be rejected")
	}
	if allow.IsAuthorized([]string{officialA, "not-a-valid-sha256"}, nil) {
		t.Fatal("multi-signer caller with a malformed cert must be rejected")
	}
	if !allow.IsAuthorized([]string{officialA, strings.Repeat("bb", 32)}, nil) {
		t.Fatal("multi-signer caller where all certs are allowlisted must be authorized")
	}

	strict := NewCertAllowlist([]string{officialA}, false)
	if strict.IsAuthorized([]string{debugSelf}, []string{debugSelf}) {
		t.Fatal("same-signer should be rejected when allowSameSigner is false")
	}
}

func TestResolveIdentityConsensusAndBackupInvalidation(t *testing.T) {
	dir := t.TempDir()

	// 1. First MyGo app on phone derives android NodeID and persists mygo_node_id.json.
	rec1, err := ResolveIdentity(dir, "0123456789abcdef", "com.example.mygoapp", nil, 1_700_000_005_000)
	if err != nil {
		t.Fatalf("ResolveIdentity initial failed: %v", err)
	}
	wantDerived := nodeid.Derive("android", "0123456789abcdef")
	if rec1.NodeID != wantDerived || rec1.CreatedAtMs != 1_700_000_005_000 {
		t.Fatalf("unexpected initial record: %+v", rec1)
	}

	// 2. Sibling app with an EARLIER timestamp wins consensus and updates local cache.
	earlierID, _ := nodeid.Parse("1234 5678 9abc def0")
	laterID, _ := nodeid.Parse("fedc ba98 7654 3210")
	rec2, err := ResolveIdentity(dir, "0123456789abcdef", "com.yuanzhe.easytiermygo", []PeerIdentity{
		{Package: "com.yuanzhe.kyokai", NodeID: laterID, CreatedAtMs: 1_700_000_010_000},
		{Package: "com.yuanzhe.androfuse", NodeID: earlierID, CreatedAtMs: 1_700_000_001_000},
	}, 1_700_000_020_000)
	if err != nil {
		t.Fatalf("ResolveIdentity consensus failed: %v", err)
	}
	if rec2.NodeID != earlierID || rec2.SourcePackage != "com.yuanzhe.androfuse" {
		t.Fatalf("expected earlier sibling to win, got %+v", rec2)
	}

	// 3. Equal timestamp tie-breaks deterministically by smallest NodeID hex.
	tieSmall, _ := nodeid.Parse("0011 2233 4455 6677")
	recTie, err := ResolveIdentity(dir, "0123456789abcdef", "com.yuanzhe.easytiermygo", []PeerIdentity{
		{Package: "com.yuanzhe.kyokai", NodeID: tieSmall, CreatedAtMs: 1_700_000_001_000},
	}, 1_700_000_030_000)
	if err != nil || recTie.NodeID != tieSmall {
		t.Fatalf("expected smaller hex tie-break %s, got %+v (err=%v)", tieSmall, recTie, err)
	}

	// 4. Cross-phone backup restore changes self_android_id -> stale local cache MUST be invalidated!
	recNewPhone, err := ResolveIdentity(dir, "ffffffff00000001", "com.yuanzhe.easytiermygo", nil, 1_700_000_099_000)
	if err != nil {
		t.Fatalf("ResolveIdentity after phone migration failed: %v", err)
	}
	wantNewPhone := nodeid.Derive("android", "ffffffff00000001")
	if recNewPhone.NodeID != wantNewPhone || recNewPhone.NodeID == tieSmall {
		t.Fatalf("stale cached ID survived phone change: got %+v, want %s", recNewPhone, wantNewPhone)
	}
}

func TestToInterfaceSnapshotsWithNetaddrFiltering(t *testing.T) {
	links := []LinkSnapshot{
		{Name: "wlan0", Up: true, HasHWAddr: true, CIDRs: []string{"192.168.1.88/24"}},
		{Name: "rmnet_data0", Up: true, Cellular: true, PointToPoint: true, CIDRs: []string{"100.64.99.5/32", "10.88.1.4/24"}},
		{Name: "ccmni0", Up: true, CIDRs: []string{"100.77.2.3/24"}},
		{Name: "tun0", Up: true, PointToPoint: true, CIDRs: []string{"198.18.0.1/16", "100.100.100.2/32"}},
		{Name: "clash-tun", Up: true, PointToPoint: true, CIDRs: []string{"172.19.0.1/30"}},
		{Name: "et_mesh", Up: true, PointToPoint: true, CIDRs: []string{"10.126.126.4/24"}},
	}
	snaps := ToInterfaceSnapshots(links)
	if snaps[1].Flags&net.FlagPointToPoint != 0 || !snaps[1].Cellular {
		t.Fatalf("cellular link must clear FlagPointToPoint and keep Cellular=true: %+v", snaps[1])
	}
	eps := netaddr.ClassifyInterfaces(snaps, "42891", netaddr.MeshProbeResult{})
	if len(eps) != 2 {
		t.Fatalf("expected 2 valid endpoints (LAN + EasyTier), got %+v", eps)
	}
	if eps[0].Addr != "192.168.1.88:42891" || eps[1].Addr != "10.126.126.4:42891" {
		t.Fatalf("unexpected classified Android endpoints: %+v", eps)
	}
}

type stubNativeProvider struct{}

func (stubNativeProvider) SelfAndroidID() (string, error) { return "aid-1234", nil }
func (stubNativeProvider) QuerySiblingIdentities(context.Context) ([]PeerIdentity, error) {
	return nil, nil
}
func (stubNativeProvider) OpenBridgeFD(context.Context) (int, error) { return -1, ErrInvalidFD }
func (stubNativeProvider) LinkSnapshots() ([]LinkSnapshot, error)    { return nil, nil }

func TestRegisterNativeProviderAndInvalidFD(t *testing.T) {
	if len(OfficialPackages()) < 4 {
		t.Fatal("expected official sibling packages list")
	}
	RegisterNativeProvider(stubNativeProvider{}, filepath.Join(t.TempDir(), "state"), BridgeServicePackage)
	defer RegisterNativeProvider(nil, "", "")
	if CurrentProvider() == nil {
		t.Fatal("expected non-nil CurrentProvider")
	}
	if _, err := ConnFromFD(-1, "bad"); err == nil {
		t.Fatal("expected error for negative FD")
	}
	var _ net.Conn
}
