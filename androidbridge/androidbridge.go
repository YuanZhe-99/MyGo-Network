// Package androidbridge defines the cross-platform Go contracts, multi-keystore
// SHA-256 certificate allowlist verification, Earliest-Timestamp-Wins NodeID
// consensus bound to ANDROID_ID, Os.socketpair FD connection wrapping, and
// Android 11+ ConnectivityManager interface conversion shared by Android MyGo apps.
//
// Reference Kotlin templates live under android/*.kt for Android host plugins to embed.
// All Go files build cleanly with CGO_ENABLED=0 across desktop and Android targets.
package androidbridge

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/YuanZhe-99/MyGo-Helper/fsutil"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

const (
	// BridgeServiceAction is the Binder Intent action exported by Easytier-MyGo's BridgeService.
	BridgeServiceAction = "com.yuanzhe.easytiermygo.action.MYGO_NETBRIDGE"
	// BridgeServicePackage is the Android applicationId hosting Easytier-MyGo's BridgeService.
	BridgeServicePackage = "com.yuanzhe.easytiermygo"
	// BridgeServiceClass is the fully-qualified Android Service class hosting the App Network Assistant.
	BridgeServiceClass = "com.yuanzhe.easytiermygo.BridgeService"
	// IdentityProviderSuffix is appended to each official MyGo app's applicationId
	// to form its MyGoIdentityProvider ContentProvider authority.
	IdentityProviderSuffix = ".mygo.netid"
	// IdentityProviderAction is the Intent action advertised by MyGoIdentityProvider
	// so sibling official MyGo apps discover each other dynamically via PackageManager.
	IdentityProviderAction = "com.yuanzhe.mygo.action.IDENTITY_PROVIDER"
	// IdentityMethodGetNodeID is the ContentProvider.call method returning an app's NodeID consensus record.
	IdentityMethodGetNodeID = "get_node_id"
	// IdentityExtraCallerNodeID is the request Bundle key carrying the caller's 16-hex NodeID for bidirectional convergence.
	IdentityExtraCallerNodeID = "caller_node_id"
	// IdentityExtraCallerCreatedAtMs is the request Bundle key carrying the caller's UTC millisecond creation timestamp.
	IdentityExtraCallerCreatedAtMs = "caller_created_at_ms"
	// IdentityMaxFutureSkew bounds how far ahead of local wall-clock time a sibling's reported creation timestamp may be.
	IdentityMaxFutureSkew = 5 * time.Minute
	// IdentityMinReconcileInterval is the cooldown enforced between Android cross-APK
	// NodeID consensus sweeps so Binder calls and rapid Activity transitions reuse the
	// in-memory cached consensus record instead of repeatedly querying PackageManager.
	IdentityMinReconcileInterval = 10 * time.Minute
	// DefaultIdleUnbindDelay is the default background idle grace period before Android's
	// MyGoBridgeClient automatically unbinds BridgeService (matching bridge.DefaultIdleGrace).
	DefaultIdleUnbindDelay = 15 * time.Second
	// IdentityFileName is the local per-app NodeID consensus cache file stored in filesDir.
	IdentityFileName = "mygo_node_id.json"
)

// officialPackages preserves legacy package hints independently of signer trust.
var officialPackages = []string{
	"com.yuanzhe.easytiermygo",
	"com.yuanzhe.kyokai",
	"com.yuanzhe.nextcloudmygo",
}

// OfficialPackages returns compatibility hints. Discover participants by action and authority.
func OfficialPackages() []string {
	return append([]string(nil), officialPackages...)
}

// defaultOfficialCertFingerprints lists the built-in SHA-256 X.509 DER signing
// certificate digests of official MyGo Android release APKs (64-hex lowercase,
// matching Android's active apkContentsSigners).
var defaultOfficialCertFingerprints = []string{
	"07101327f1d5b87c639513dd024c6366be66c2a04b0c5a6355ef1b09de141b5c",
	"596f6d72efceaf4135bfe6e0d4ba16a8eff17a929a1a06675499f8f8a6b25877",
	"7c498e2b8c45aa367c3d28c2f1532a6ce64f1e69a309bb3924b99e926c8a1fea",
	"aec4c7e2bf1f7668775608bbfbc671d72da4e3b222d5bd55af6a6197d13e4c81",
}

// DefaultOfficialCertFingerprints returns a defensive copy of the built-in
// official MyGo Android release signing certificate SHA-256 hex fingerprints.
func DefaultOfficialCertFingerprints() []string {
	return append([]string(nil), defaultOfficialCertFingerprints...)
}

// NewOfficialCertAllowlist builds a CertAllowlist pre-populated with
// DefaultOfficialCertFingerprints plus any optional extraSHA256Hex fingerprints.
// Inputs: allowSameSigner permits peers sharing the caller's own active signing
// certificate (such as debug builds); extraSHA256Hex appends additional bare or
// colon-separated 64-hex SHA-256 certificate fingerprints.
// Returns: a CertAllowlist failing closed on empty or partially untrusted signer sets.
func NewOfficialCertAllowlist(allowSameSigner bool, extraSHA256Hex ...string) *CertAllowlist {
	combined := make([]string, 0, len(defaultOfficialCertFingerprints)+len(extraSHA256Hex))
	combined = append(combined, defaultOfficialCertFingerprints...)
	combined = append(combined, extraSHA256Hex...)
	return NewCertAllowlist(combined, allowSameSigner)
}

// CertAllowlist verifies Android APK signing certificate SHA-256 fingerprints
// reported by PackageManager.GET_SIGNING_CERTIFICATES.
type CertAllowlist struct {
	pinned          map[string]struct{}
	allowSameSigner bool
}

// NewCertAllowlist builds a CertAllowlist from official release signing SHA-256
// fingerprints (colon-separated or bare 64-hex) and an optional debug same-signer flag.
func NewCertAllowlist(releaseSHA256Hex []string, allowSameSigner bool) *CertAllowlist {
	pinned := make(map[string]struct{}, len(releaseSHA256Hex))
	for _, raw := range releaseSHA256Hex {
		if norm, ok := NormalizeCertSHA256(raw); ok {
			pinned[norm] = struct{}{}
		}
	}
	return &CertAllowlist{
		pinned:          pinned,
		allowSameSigner: allowSameSigner,
	}
}

// NormalizeCertSHA256 normalizes a SHA-256 certificate fingerprint (bare 64-hex
// or colon-separated uppercase/lowercase hex) into 64 lowercase hex characters.
func NormalizeCertSHA256(raw string) (string, bool) {
	clean := strings.ToLower(strings.ReplaceAll(strings.TrimSpace(raw), ":", ""))
	if len(clean) != 64 {
		return "", false
	}
	if _, err := hex.DecodeString(clean); err != nil {
		return "", false
	}
	return clean, true
}

// IsAuthorized requires all active signers to be pinned or, when enabled,
// exact equality of the two nonempty active signer sets.
func (a *CertAllowlist) IsAuthorized(callerCertsSHA256 []string, selfCertsSHA256 []string) bool {
	if a == nil || len(callerCertsSHA256) == 0 {
		return false
	}
	caller := make(map[string]struct{}, len(callerCertsSHA256))
	allPinned := true
	for _, raw := range callerCertsSHA256 {
		norm, ok := NormalizeCertSHA256(raw)
		if !ok {
			return false
		}
		caller[norm] = struct{}{}
		if _, ok := a.pinned[norm]; !ok {
			allPinned = false
		}
	}
	if allPinned || !a.allowSameSigner {
		return allPinned
	}
	self := make(map[string]struct{}, len(selfCertsSHA256))
	for _, s := range selfCertsSHA256 {
		norm, ok := NormalizeCertSHA256(s)
		if !ok {
			return false
		}
		self[norm] = struct{}{}
	}
	return maps.Equal(caller, self)
}

// IdentityRecord is persisted in <filesDir>/mygo_node_id.json and bound to
// self_android_id so restoring a cloud/device backup onto another phone
// automatically invalidates stale cached IDs.
type IdentityRecord struct {
	NodeID        nodeid.NodeID `json:"node_id"`
	SelfAndroidID string        `json:"self_android_id"`
	CreatedAtMs   int64         `json:"created_at_ms"`
	SourcePackage string        `json:"source_package,omitempty"`
}

// PeerIdentity represents one sibling MyGo app's verified NodeID consensus entry
// returned by ContentProvider.call("get_node_id").
type PeerIdentity struct {
	Package     string        `json:"package"`
	NodeID      nodeid.NodeID `json:"node_id"`
	CreatedAtMs int64         `json:"created_at_ms"`
}

// identityCommit serializes local file decisions after sibling IPC completes.
var identityCommit sync.Mutex

// ResolveIdentity runs Earliest-Timestamp-Wins NodeID consensus across the local
// app's cached mygo_node_id.json and any installed official MyGo sibling apps.
// Inputs: localDir is a Go-owned directory, or empty when Kotlin owns persistence.
// selfAndroidID is Settings.Secure.ANDROID_ID;
// selfPackage is this APK's package name; peers are verified sibling answers; nowMs is current UTC ms.
// Returns: the winning IdentityRecord, persisted atomically to localDir/mygo_node_id.json.
// Notes: A cached local record whose SelfAndroidID does not match selfAndroidID
// (e.g. after cross-phone backup restore or factory reset) is discarded immediately.
// Peer records with non-positive timestamps or timestamps more than
// IdentityMaxFutureSkew ahead of nowMs are ignored.
func ResolveIdentity(localDir, selfAndroidID, selfPackage string, peers []PeerIdentity, nowMs int64) (IdentityRecord, error) {
	aid := strings.ToLower(strings.TrimSpace(selfAndroidID))
	if aid == "" {
		return IdentityRecord{}, fmt.Errorf("%w: empty self_android_id", nodeid.ErrUnavailable)
	}
	if nowMs <= 0 {
		nowMs = time.Now().UTC().UnixMilli()
	}

	path := ""
	if strings.TrimSpace(localDir) != "" {
		identityCommit.Lock()
		defer identityCommit.Unlock()
		path = filepath.Join(localDir, IdentityFileName)
	}

	var localRec IdentityRecord
	localValid := false
	if path != "" {
		if ok, err := fsutil.ReadJSON(path, &localRec); ok && err == nil {
			if strings.EqualFold(strings.TrimSpace(localRec.SelfAndroidID), aid) &&
				!localRec.NodeID.IsZero() && localRec.CreatedAtMs > 0 {
				localRec.SelfAndroidID = aid
				localValid = true
			}
		}
	}

	var best IdentityRecord
	hasBest := false
	consider := func(cand IdentityRecord) {
		if cand.NodeID.IsZero() || cand.CreatedAtMs <= 0 {
			return
		}
		if !hasBest ||
			cand.CreatedAtMs < best.CreatedAtMs ||
			(cand.CreatedAtMs == best.CreatedAtMs && cand.NodeID.Hex() < best.NodeID.Hex()) {
			best = cand
			hasBest = true
		}
	}

	if localValid {
		consider(localRec)
	}
	maxSkewMs := int64(IdentityMaxFutureSkew / time.Millisecond)
	for _, p := range peers {
		if p.NodeID.IsZero() || p.CreatedAtMs <= 0 {
			continue
		}
		if p.CreatedAtMs > nowMs && p.CreatedAtMs-nowMs > maxSkewMs {
			continue
		}
		consider(IdentityRecord{
			NodeID:        p.NodeID,
			SelfAndroidID: aid,
			CreatedAtMs:   p.CreatedAtMs,
			SourcePackage: strings.TrimSpace(p.Package),
		})
	}

	if !hasBest {
		derived := nodeid.Derive("android", aid)
		if derived.IsZero() {
			return IdentityRecord{}, nodeid.ErrUnavailable
		}
		best = IdentityRecord{
			NodeID:        derived,
			SelfAndroidID: aid,
			CreatedAtMs:   nowMs,
			SourcePackage: strings.TrimSpace(selfPackage),
		}
	}

	changed := !localValid ||
		localRec.NodeID != best.NodeID ||
		localRec.CreatedAtMs != best.CreatedAtMs ||
		localRec.SelfAndroidID != best.SelfAndroidID ||
		localRec.SourcePackage != best.SourcePackage
	if path != "" && changed {
		if err := fsutil.WriteJSON(path, best); err != nil {
			return IdentityRecord{}, err
		}
	}
	return best, nil
}

// LinkSnapshot represents one Android ConnectivityManager network link exported
// from Kotlin on Android 11+ (targetSdk 36) where netlink enumeration is blocked.
type LinkSnapshot struct {
	Index        int      `json:"index,omitempty"`
	Name         string   `json:"name"`
	Up           bool     `json:"up"`
	Loopback     bool     `json:"loopback"`
	PointToPoint bool     `json:"point_to_point"`
	HasHWAddr    bool     `json:"has_hw_addr"`
	Cellular     bool     `json:"cellular,omitempty"`
	CIDRs        []string `json:"cidrs"`
}

// ToInterfaceSnapshots converts Kotlin LinkSnapshot entries into netaddr.InterfaceSnapshot
// values ready for netaddr.ClassifyInterfaces and proxy TUN / sentinel / cellular filtering.
func ToInterfaceSnapshots(links []LinkSnapshot) []netaddr.InterfaceSnapshot {
	out := make([]netaddr.InterfaceSnapshot, 0, len(links))
	for _, l := range links {
		var flags net.Flags
		if l.Up {
			flags |= net.FlagUp
		}
		if l.Loopback {
			flags |= net.FlagLoopback
		}
		if l.PointToPoint && !l.Cellular {
			flags |= net.FlagPointToPoint
		} else if !l.Loopback {
			flags |= net.FlagBroadcast
		}
		var addrs []net.IPNet
		for _, cidr := range l.CIDRs {
			cidr = strings.TrimSpace(cidr)
			if cidr == "" {
				continue
			}
			ip, ipNet, err := net.ParseCIDR(cidr)
			if err != nil || ip == nil || ipNet == nil {
				continue
			}
			addrs = append(addrs, net.IPNet{IP: ip, Mask: ipNet.Mask})
		}
		out = append(out, netaddr.InterfaceSnapshot{
			Index:     l.Index,
			Name:      strings.TrimSpace(l.Name),
			Flags:     flags,
			HasHWAddr: l.HasHWAddr,
			Cellular:  l.Cellular,
			Addrs:     addrs,
		})
	}
	return out
}

// NativeProvider abstracts the Android Kotlin runtime hooks required to wire
// NodeID consensus, Binder Os.socketpair bridge connections, and Android 11+ link snapshots.
type NativeProvider interface {
	// SelfAndroidID returns Settings.Secure.ANDROID_ID for this app.
	SelfAndroidID() (string, error)
	// QuerySiblingIdentities queries installed official MyGo siblings via MyGoIdentityProvider.
	QuerySiblingIdentities(ctx context.Context) ([]PeerIdentity, error)
	// OpenBridgeFD transfers a detached socketpair FD on success. On error the
	// provider retains responsibility for reclamation and returns a negative FD.
	OpenBridgeFD(ctx context.Context) (int, error)
	// LinkSnapshots returns active Android ConnectivityManager link properties.
	LinkSnapshots() ([]LinkSnapshot, error)
}

// BridgeIdleSuspender is an optional interface a NativeProvider may implement
// to unbind Android's Easytier-MyGo BridgeService (calling MyGoBridgeClient.close())
// whenever bridge.Manager enters idle suspend.
type BridgeIdleSuspender interface {
	// CloseBridge unbinds the active Android BridgeService ServiceConnection.
	CloseBridge()
}

// IdleSuspendHook captures the current registration for idle and terminal cleanup.
// Register the provider first. A retired callback never looks up a successor.
func IdleSuspendHook() func() {
	providerMu.RLock()
	owner, _ := provider.(BridgeIdleSuspender)
	generation := providerGeneration
	providerMu.RUnlock()
	return func() {
		if owner != nil && currentGeneration(generation) {
			owner.CloseBridge()
		}
	}
}

var (
	providerMu         sync.RWMutex
	provider           NativeProvider
	providerGeneration uint64
	registrationMu     sync.Mutex
)

// CurrentProvider returns the currently registered NativeProvider, or nil on desktop.
func CurrentProvider() NativeProvider {
	providerMu.RLock()
	p := provider
	providerMu.RUnlock()
	return p
}

// RegisterNativeProvider installs p and wires nodeid, bridge, and netaddr hooks
// so Android apps automatically use Earliest-Timestamp-Wins NodeID consensus,
// Binder Os.socketpair hub IPC, and ConnectivityManager interface snapshots.
// Side effects: updates global providers in nodeid, bridge, and netaddr.
func RegisterNativeProvider(p NativeProvider, stateDir, selfPackage string) {
	registrationMu.Lock()
	defer registrationMu.Unlock()
	providerMu.Lock()
	provider = p
	providerGeneration++
	generation := providerGeneration
	providerMu.Unlock()

	if p == nil {
		nodeid.RegisterAndroidProvider(nil)
		bridge.RegisterPlatformDialer(nil)
		netaddr.RegisterInterfaceProvider(nil)
		return
	}

	nodeid.RegisterAndroidProvider(func() (nodeid.NodeID, error) {
		aid, err := p.SelfAndroidID()
		if err != nil {
			return nodeid.NodeID{}, err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		peers, _ := p.QuerySiblingIdentities(ctx)
		providerMu.RLock()
		defer providerMu.RUnlock()
		if generation != providerGeneration {
			return nodeid.NodeID{}, nodeid.ErrUnavailable
		}
		rec, err := ResolveIdentity(stateDir, aid, selfPackage, peers, time.Now().UTC().UnixMilli())
		if err != nil {
			return nodeid.NodeID{}, err
		}
		return rec.NodeID, nil
	})

	bridge.RegisterPlatformDialer(func(ctx context.Context) (net.Conn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !currentGeneration(generation) {
			return nil, context.Canceled
		}
		fd, err := p.OpenBridgeFD(ctx)
		if err != nil {
			return nil, err
		}
		conn, err := takeBridgeFD(ctx, fd)
		if err == nil && !currentGeneration(generation) {
			_ = conn.Close()
			return nil, context.Canceled
		}
		return conn, err
	})

	netaddr.RegisterInterfaceProvider(func() ([]netaddr.InterfaceSnapshot, error) {
		links, err := p.LinkSnapshots()
		if err != nil {
			return nil, err
		}
		if !currentGeneration(generation) {
			return nil, context.Canceled
		}
		return ToInterfaceSnapshots(links), nil
	})
}

// currentGeneration rejects callbacks retained across a provider replacement.
func currentGeneration(generation uint64) bool {
	providerMu.RLock()
	defer providerMu.RUnlock()
	return generation == providerGeneration
}

// takeBridgeFD consumes a successful native result even if cancellation raced handoff.
func takeBridgeFD(ctx context.Context, fd int) (net.Conn, error) {
	conn, err := ConnFromFD(fd, "mygo-android-bridge")
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return conn, nil
}

// ErrInvalidFD reports a negative or invalid file descriptor passed to ConnFromFD.
var ErrInvalidFD = errors.New("androidbridge: invalid file descriptor")
