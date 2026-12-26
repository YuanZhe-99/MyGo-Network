package androidbridge

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

// TestConcurrentIdentityCommit checks that a later writer cannot undo an earlier winner.
func TestConcurrentIdentityCommit(t *testing.T) {
	dir := t.TempDir()
	const n = 32
	start := make(chan struct{})
	results := make(chan error, n)
	for i := range n {
		go func() {
			<-start
			peer := PeerIdentity{NodeID: nodeid.Derive("android", string(rune('a'+i))), CreatedAtMs: int64(i + 1)}
			_, err := ResolveIdentity(dir, "self", "app", []PeerIdentity{peer}, 1000)
			results <- err
		}()
	}
	close(start)
	for range n {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	got, err := ResolveIdentity(dir, "self", "app", nil, 1000)
	if err != nil || got.CreatedAtMs != 1 || got.NodeID != nodeid.Derive("android", "a") {
		t.Fatalf("earliest identity lost, timestamp=%d err=%v", got.CreatedAtMs, err)
	}
}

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

func TestDefaultOfficialCertFingerprintsAndAllowlist(t *testing.T) {
	fps := DefaultOfficialCertFingerprints()
	if len(fps) != 4 {
		t.Fatalf("expected 4 built-in official cert fingerprints, got %d", len(fps))
	}
	seen := make(map[string]struct{}, len(fps))
	for _, fp := range fps {
		norm, ok := NormalizeCertSHA256(fp)
		if !ok || norm != fp {
			t.Fatal("fingerprint is not normalized 64-hex lowercase")
		}
		if _, dup := seen[fp]; dup {
			t.Fatal("duplicate official fingerprint")
		}
		seen[fp] = struct{}{}
	}
	if !slices.IsSorted(fps) {
		t.Fatal("expected DefaultOfficialCertFingerprints to be sorted")
	}

	// Verify defensive copy: mutating returned slice must not affect subsequent calls.
	fps[0] = strings.Repeat("00", 32)
	fresh := DefaultOfficialCertFingerprints()
	if fresh[0] == fps[0] {
		t.Fatal("DefaultOfficialCertFingerprints returned aliased backing array")
	}

	strictOfficial := NewOfficialCertAllowlist(false)
	unknown := strings.Repeat("dd", 32)
	debugSelf := strings.Repeat("ee", 32)
	for _, fp := range fresh {
		if !strictOfficial.IsAuthorized([]string{fp}, nil) {
			t.Fatal("official allowlist rejected built-in fingerprint")
		}
		if !strictOfficial.IsAuthorized([]string{strings.ToUpper(fp)}, nil) {
			t.Fatal("official allowlist rejected uppercase built-in fingerprint")
		}
		// Colon-separated format must also be authorized.
		var colonParts []string
		for i := 0; i < len(fp); i += 2 {
			colonParts = append(colonParts, fp[i:i+2])
		}
		if !strictOfficial.IsAuthorized([]string{strings.Join(colonParts, ":")}, nil) {
			t.Fatal("official allowlist rejected colon-separated built-in fingerprint")
		}
	}
	if !strictOfficial.IsAuthorized([]string{fresh[0], fresh[1]}, nil) {
		t.Fatal("expected multi-signer with all official certs to be authorized")
	}
	if strictOfficial.IsAuthorized([]string{fresh[0], unknown}, nil) {
		t.Fatal("mixed official + unknown multi-signer must be rejected")
	}
	if strictOfficial.IsAuthorized([]string{unknown}, nil) {
		t.Fatal("unknown cert must be rejected")
	}
	if strictOfficial.IsAuthorized([]string{debugSelf}, []string{debugSelf}) {
		t.Fatal("same-signer must be rejected when allowSameSigner is false")
	}

	extra := strings.Repeat("99", 32)
	extended := NewOfficialCertAllowlist(true, strings.ToUpper(extra))
	if !extended.IsAuthorized([]string{fresh[0]}, nil) {
		t.Fatal("extended official allowlist must authorize built-in certs")
	}
	if !extended.IsAuthorized([]string{extra}, nil) {
		t.Fatal("extended official allowlist must authorize extra cert")
	}
	if !extended.IsAuthorized([]string{debugSelf}, []string{debugSelf}) {
		t.Fatal("extended official allowlist with allowSameSigner=true must authorize self cert")
	}
	if extended.IsAuthorized([]string{extra, unknown}, []string{debugSelf}) {
		t.Fatal("extended official allowlist must reject partially untrusted multi-signer")
	}
}

func TestKotlinTemplateParityAndNoTransitivePluginManifest(t *testing.T) {
	// androidbridge/mygo-plugin.json must not exist (empty class breaks egoist/mygo transitive scans).
	if _, err := os.Stat("mygo-plugin.json"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("androidbridge/mygo-plugin.json must be absent, got stat err=%v", err)
	}

	certKtBytes, err := os.ReadFile(filepath.Join("android", "MyGoCertAllowlist.kt"))
	if err != nil {
		t.Fatalf("read MyGoCertAllowlist.kt: %v", err)
	}
	certKt := string(certKtBytes)
	if !strings.Contains(certKt, "DEFAULT_OFFICIAL_SHA256") ||
		!strings.Contains(certKt, "registerOfficialFingerprints(*DEFAULT_OFFICIAL_SHA256)") {
		t.Fatal("MyGoCertAllowlist.kt must pre-populate and register DEFAULT_OFFICIAL_SHA256 in init")
	}
	hex64Re := regexp.MustCompile(`"([0-9a-f]{64})"`)
	matches := hex64Re.FindAllStringSubmatch(certKt, -1)
	ktFps := make([]string, 0, len(matches))
	for _, m := range matches {
		ktFps = append(ktFps, m[1])
	}
	slices.Sort(ktFps)
	goFps := DefaultOfficialCertFingerprints()
	if !slices.Equal(ktFps, goFps) {
		t.Fatal("Kotlin and Go official certificate lists differ")
	}

	idKtBytes, err := os.ReadFile(filepath.Join("android", "MyGoIdentityProvider.kt"))
	if err != nil {
		t.Fatalf("read MyGoIdentityProvider.kt: %v", err)
	}
	idKt := string(idKtBytes)
	for _, required := range []string{
		"queryIntentContentProviders",
		"getInstalledPackages",
		"GET_PROVIDERS",
		IdentityExtraCallerNodeID,
		IdentityExtraCallerCreatedAtMs,
		"MAX_FUTURE_SKEW_MS",
		"MIN_RECONCILE_INTERVAL_MS",
		"force: Boolean = false",
		"SystemClock.elapsedRealtime",
		"cachedRecord",
		"invalidateCache",
		"onConverged",
	} {
		if !strings.Contains(idKt, required) {
			t.Fatalf("MyGoIdentityProvider.kt missing expected symbol/token %q", required)
		}
	}

	bridgeKtBytes, err := os.ReadFile(filepath.Join("android", "MyGoBridgeClient.kt"))
	if err != nil {
		t.Fatalf("read MyGoBridgeClient.kt: %v", err)
	}
	bridgeKt := string(bridgeKtBytes)
	for _, required := range []string{
		"DEFAULT_IDLE_UNBIND_DELAY_MS",
		"attachLifecycle",
		"detachLifecycle",
		"autoIdleUnbind",
		"wake()",
		"ActivityLifecycleCallbacks",
		"setKeepAliveInBackground",
		"allowBackgroundWake",
		"isHubInstalled",
		"idleUnbindDelayMs",
		"unbindService",
	} {
		if !strings.Contains(bridgeKt, required) {
			t.Fatalf("MyGoBridgeClient.kt missing expected symbol/token %q", required)
		}
	}
}

func TestResolveIdentityFutureSkewAndBidirectionalBinding(t *testing.T) {
	nowMs := int64(1_700_000_000_000)
	maxSkewMs := int64(IdentityMaxFutureSkew / time.Millisecond)

	// 1. Far-future peer (> now + 5min) must be ignored even when no local record exists yet.
	dirFresh := t.TempDir()
	bogusFutureID, _ := nodeid.Parse("aaaa bbbb cccc dddd")
	recFresh, err := ResolveIdentity(dirFresh, "aid-fresh-01", "com.yuanzhe.easytiermygo", []PeerIdentity{
		{Package: "com.yuanzhe.kyokai", NodeID: bogusFutureID, CreatedAtMs: nowMs + maxSkewMs + 1},
	}, nowMs)
	if err != nil {
		t.Fatalf("ResolveIdentity with far-future peer failed: %v", err)
	}
	wantFresh := nodeid.Derive("android", "aid-fresh-01")
	if recFresh.NodeID != wantFresh || recFresh.CreatedAtMs != nowMs {
		t.Fatalf("far-future peer poisoned fresh identity: got %+v, want %s @ %d", recFresh, wantFresh, nowMs)
	}

	// 2. Peer slightly ahead within 5-minute tolerance is accepted when no earlier record exists,
	//    but loses to an earlier local record.
	dirWithin := t.TempDir()
	slightFutureID, _ := nodeid.Parse("1111 2222 3333 4444")
	recWithin, err := ResolveIdentity(dirWithin, "aid-within-01", "com.yuanzhe.easytiermygo", []PeerIdentity{
		{Package: "com.yuanzhe.kyokai", NodeID: slightFutureID, CreatedAtMs: nowMs + 2*60*1000},
	}, nowMs)
	if err != nil {
		t.Fatalf("ResolveIdentity within future skew failed: %v", err)
	}
	if recWithin.NodeID != slightFutureID {
		t.Fatalf("expected peer within 5min skew to be adopted when no local record exists, got %+v", recWithin)
	}

	// 3. Two sibling apps with distinct per-keystore ANDROID_IDs converge to the earlier record
	//    while each persists its own self_android_id in mygo_node_id.json.
	dirA := t.TempDir()
	dirB := t.TempDir()
	recA, err := ResolveIdentity(dirA, "aid-alpha", "com.yuanzhe.kyokai", nil, nowMs-60_000)
	if err != nil {
		t.Fatalf("initial App A resolve failed: %v", err)
	}
	recBInit, err := ResolveIdentity(dirB, "aid-beta", "com.yuanzhe.easytiermygo", nil, nowMs-10_000)
	if err != nil {
		t.Fatalf("initial App B resolve failed: %v", err)
	}
	if recA.NodeID == recBInit.NodeID {
		t.Fatal("expected distinct initial derived NodeIDs for distinct per-key ANDROID_IDs")
	}

	// App B learns of App A (earlier timestamp) -> adopts App A's NodeID bound to aid-beta.
	recBConv, err := ResolveIdentity(dirB, "aid-beta", "com.yuanzhe.easytiermygo", []PeerIdentity{
		{Package: "com.yuanzhe.kyokai", NodeID: recA.NodeID, CreatedAtMs: recA.CreatedAtMs},
	}, nowMs)
	if err != nil {
		t.Fatalf("App B convergence failed: %v", err)
	}
	if recBConv.NodeID != recA.NodeID || recBConv.CreatedAtMs != recA.CreatedAtMs || recBConv.SelfAndroidID != "aid-beta" {
		t.Fatalf("unexpected App B converged record: %+v", recBConv)
	}

	// Verify persisted JSON on disk stores App B's own self_android_id (never App A's).
	rawJSON, err := os.ReadFile(filepath.Join(dirB, IdentityFileName))
	if err != nil {
		t.Fatalf("read persisted mygo_node_id.json: %v", err)
	}
	var persisted IdentityRecord
	if err := json.Unmarshal(rawJSON, &persisted); err != nil {
		t.Fatalf("unmarshal persisted record: %v", err)
	}
	if persisted.SelfAndroidID != "aid-beta" || persisted.NodeID != recA.NodeID {
		t.Fatalf("persisted record bound to wrong ANDROID_ID or NodeID: %+v", persisted)
	}

	// App A learning of App B's later timestamp retains App A's earlier record.
	recAAfter, err := ResolveIdentity(dirA, "aid-alpha", "com.yuanzhe.kyokai", []PeerIdentity{
		{Package: "com.yuanzhe.easytiermygo", NodeID: recBInit.NodeID, CreatedAtMs: recBInit.CreatedAtMs},
	}, nowMs)
	if err != nil {
		t.Fatalf("App A resolve after App B failed: %v", err)
	}
	if recAAfter.NodeID != recA.NodeID || recAAfter.SelfAndroidID != "aid-alpha" {
		t.Fatalf("App A should keep earlier NodeID: got %+v, want %+v", recAAfter, recA)
	}

	// Empty ANDROID_ID must return ErrUnavailable.
	if _, err := ResolveIdentity(dirA, "   ", "com.yuanzhe.kyokai", nil, nowMs); !errors.Is(err, nodeid.ErrUnavailable) {
		t.Fatalf("expected ErrUnavailable for blank ANDROID_ID, got %v", err)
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
		{Package: "sample.host", NodeID: earlierID, CreatedAtMs: 1_700_000_001_000},
	}, 1_700_000_020_000)
	if err != nil {
		t.Fatalf("ResolveIdentity consensus failed: %v", err)
	}
	if rec2.NodeID != earlierID || rec2.SourcePackage != "sample.host" {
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

type stubNativeProvider struct {
	closedBridge int
}

func (stubNativeProvider) SelfAndroidID() (string, error) { return "aid-1234", nil }
func (stubNativeProvider) QuerySiblingIdentities(context.Context) ([]PeerIdentity, error) {
	return nil, nil
}
func (stubNativeProvider) OpenBridgeFD(context.Context) (int, error) { return -1, ErrInvalidFD }
func (stubNativeProvider) LinkSnapshots() ([]LinkSnapshot, error)    { return nil, nil }
func (s *stubNativeProvider) CloseBridge()                           { s.closedBridge++ }

// TestIdleHookGeneration rejects retired callbacks even if the same provider is registered again.
func TestIdleHookGeneration(t *testing.T) {
	defer RegisterNativeProvider(nil, "", "")
	first, second := new(stubNativeProvider), new(stubNativeProvider)
	RegisterNativeProvider(first, "", "")
	old := IdleSuspendHook()
	RegisterNativeProvider(second, "", "")
	old()
	if second.closedBridge != 0 {
		t.Error("old callback closed replacement")
	}
	RegisterNativeProvider(first, "", "")
	old()
	if first.closedBridge != 0 {
		t.Error("old callback closed a new generation of the same provider")
	}
	IdleSuspendHook()()
	if first.closedBridge != 1 {
		t.Error("current cleanup missing")
	}
}

func TestRegisterNativeProviderAndInvalidFD(t *testing.T) {
	if len(OfficialPackages()) != 3 || !slices.Contains(OfficialPackages(), BridgeServicePackage) {
		t.Fatal("expected official sibling packages list")
	}
	stub := &stubNativeProvider{}
	RegisterNativeProvider(stub, filepath.Join(t.TempDir(), "state"), BridgeServicePackage)
	defer RegisterNativeProvider(nil, "", "")
	if CurrentProvider() == nil {
		t.Fatal("expected non-nil CurrentProvider")
	}
	IdleSuspendHook()()
	if stub.closedBridge != 1 {
		t.Fatalf("expected IdleSuspendHook to invoke BridgeIdleSuspender.CloseBridge once, got %d", stub.closedBridge)
	}
	if _, err := ConnFromFD(-1, "bad"); err == nil {
		t.Fatal("expected error for negative FD")
	}
	var _ net.Conn
}
