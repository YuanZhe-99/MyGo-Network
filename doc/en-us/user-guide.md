# User Guide

This guide walks through installing `MyGo-Network`, choosing the right integration profile for your application, computing unified `4x4` `NodeID`s, connecting to **EasyTier MyGo**'s **App Network Assistant**, deduplicating standalone EasyTier networks, and dialing peers cleanly across LANs, virtual meshes, and userspace SOCKS5 bridges.

## 1. Installation and Choosing an Integration Profile

Require `MyGo-Network` in a Go **1.27.5+** module:

```sh
go get github.com/YuanZhe-99/MyGo-Network@v0.1.0
```

Choose one of two integration profiles depending on how your application communicates:

| Integration Profile | Packages Used | When to Choose |
|---|---|---|
| **Peer-to-Peer (P2P) Application** | `nodeid`, `bridge`, `netkey`, `arbitrator`, `etcores` (desktop), `netaddr`, `endpoints`, `dialer`, `androidbridge` (Android) | Applications where devices accept and initiate peer connections directly and ship an embedded or on-demand `no_tun` EasyTier option when no App Network Assistant is installed |
| **Client-Only Application** | `nodeid` (optional), `bridge`, `netaddr`, `endpoints`, `dialer`, `androidbridge` (Android) | Applications connecting primarily to a user's self-hosted server or NAS over IP/HTTPS URLs, gaining optional zero-config Tailscale and EasyTier reachability whenever EasyTier MyGo runs locally |

## 2. Node Identity and Single-Box Target Parsing (`nodeid`)

Call `nodeid.LocalNodeID()` to obtain the machine's deterministic 64-bit `NodeID`. Display `id.Format()` (`"e4a9 1c08 7b3d 2f10"`) in user interfaces and store `id.Hex()` (`"e4a91c087b3d2f10"`) in wire records or databases.

When accepting user connection targets from a single text field, call `nodeid.ParseTarget` to distinguish `4x4` `NodeID`s, legacy 9-digit decimal host IDs (`KindLegacyKyokaiID`), and direct hostnames, IPs, or URLs (`KindAddress`):

```go
package guide

import (
	"fmt"

	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

func InspectLocalAndRemoteTarget(rawInput string) error {
	localID, err := nodeid.LocalNodeID()
	if err != nil {
		return err
	}
	fmt.Printf("This device: %s (wire: %s)\n", localID.Format(), localID.Hex())

	t, err := nodeid.ParseTarget(rawInput)
	if err != nil {
		return err
	}
	switch t.Kind {
	case nodeid.KindNodeID:
		fmt.Println("Unified NodeID target:", t.NodeID.Format())
	case nodeid.KindLegacyKyokaiID:
		fmt.Println("Legacy 9-digit host ID:", t.LegacyID)
	case nodeid.KindAddress:
		fmt.Println("Direct address or URL:", t.Address)
	}
	return nil
}
```

> **Security rule**: Never derive TLS certificates, `Ed25519` keys, or authentication tokens from `NodeID`. Generate and store cryptographic keys independently with `crypto/rand`.

## 3. Attaching to the App Network Assistant (`bridge`)

`bridge.NewDefaultClient()` automatically checks any registered platform dialer first (Android Binder `Os.socketpair`) and then desktop Unix sockets (`bridge.SystemSocketPath()` followed by `bridge.UserSocketPath()`). If EasyTier MyGo is not installed or its App Network Assistant is turned off, `client.Status(ctx)` returns `bridge.ErrUnavailable` immediately so your app continues in standalone/direct mode with zero delay.

- **Status and live updates**: Call `client.Status(ctx)` for a point-in-time snapshot (`Dataplane`, `DNSAddr`, `CallerRouted`, `Networks`) and `client.Watch(ctx, fn)` for coalesced push updates.
- **Peer and service resolution**: Call `client.Resolve(ctx, bridge.ResolveQuery{NodeID: id, Service: "my-service"})` to obtain verified overlay IPs and `<host>.<net>.mygo.internal` scoped domains across all running EasyTier and Tailscale networks.
- **Service registration and keep-awake leases**: Call `client.RegisterServiceSession` to advertise a listening port over authenticated TCP port `25880` (`samehost`), and call `client.AcquireLease` only while background inbound readiness must prevent Android `StateStandby` sleep. Always `Close()` the returned `*bridge.Session` when finished; unexpected process crashes clean up automatically on socket EOF.

## 4. Deduplicating Standalone EasyTier Networks (`arbitrator` and `etcores`)

If your P2P application lets users configure an in-app `no_tun` EasyTier network:

1. Construct one persistent `arb := arbitrator.New(arbitrator.Options{})` for your daemon or controller.
2. On every configuration change or `bridge.Watch` event, pass your configured networks (`[]arbitrator.NetworkConfig`) and the latest `*bridge.Status` (`nil` if unreachable) to `arb.Evaluate(configs, hubStatus)`.
3. Pause local `no_tun` engines for networks returning `arbitrator.DelegatedToHub` (EasyTier MyGo already connects that exact network, matched via non-reversible `netkey.EasyTierKey(name, secret).PublicID()`), and run local engines only for `arbitrator.RunStandalone` (debounced by `3s` on hub disconnect).
4. On desktop, resolve `etcores.PinnedAsset(runtime.GOOS, runtime.GOARCH)` and call `etcores.EnsureInstalled` **only** when at least one network needs `RunStandalone`. Verified binaries unpack atomically into `etcores.SharedDir()` so all MyGo apps on the user account share one cached `easytier-core` + `easytier-cli` pair.

## 5. Sanitizing Endpoints, 3-Tier Probing, and Overlay Dialing (`netaddr`, `endpoints`, `dialer`)

Proxy software (Clash, Mihomo, Sing-box, Surge) and virtual bridges (Docker, WSL, Waydroid, mobile carrier CGNAT) frequently inject unreachable IPs or `198.18.0.0/15` Fake-IP DNS answers that break peer discovery and TLS certificate pinning. Combine `netaddr`, `endpoints`, and `dialer` to eliminate these failure modes:

```go
package guide

import (
	"context"
	"net"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/dialer"
	"github.com/YuanZhe-99/MyGo-Network/endpoints"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

func AdvertiseAndConnect(
	ctx context.Context,
	listenPort string,
	manualOverrides []string,
	peerAdvertised []netaddr.AdvertisedEndpoint,
) (net.Conn, []netaddr.AdvertisedEndpoint, error) {
	client := bridge.NewDefaultClient()
	var hubPtr *bridge.Status
	if st, err := client.Status(ctx); err == nil {
		hubPtr = &st
	}

	// 1. Collect proxy-clean local endpoints (automatically strips proxy TUNs, cellular CGNAT,
	//    198.18.0.0/15 Fake-IPs, VM bridges, and 100.100.100.2 / 100.100.100.53 Fusion sentinels).
	myEndpoints := netaddr.DetectLocalEndpoints(ctx, listenPort, hubPtr)

	// 2. Sanitize peer-advertised endpoints (blocks loopback self-dial traps unless SameHostVerified).
	cleanRemote := netaddr.FilterRemoteEndpoints(peerAdvertised, netaddr.FilterOptions{
		DefaultPort: listenPort,
	})

	// 3. Build an overlay-aware dialer supporting both direct sockets and bridge SOCKS5 (TCP + UDP).
	dCfg := dialer.Config{Bridge: client}
	if hubPtr != nil {
		dCfg.HubDNSAddr = hubPtr.DNSAddr
		if hubPtr.Dataplane == bridge.DataplaneUserspaceSOCKS5 ||
			hubPtr.Dataplane == bridge.DataplaneAndroidUserspace ||
			(hubPtr.Dataplane == bridge.DataplaneAndroidVPN && !hubPtr.CallerRouted) {
			dCfg.OpenProxyConn = client.OpenSOCKS5
		}
	}
	d := dialer.New(dCfg)

	// 4. Rank Tier 1 (LocalManual) > Tier 2 (PeerManual) > Tier 3 (Auto) and probe concurrently.
	pe := endpoints.PeerEndpoints{
		ManualAddrs: manualOverrides,
		Remote:      cleanRemote,
		DefaultPort: listenPort,
	}
	outcome, err := endpoints.ProbeParallel(ctx, pe.Ranked(), endpoints.ProbeOptions{}, func(pCtx context.Context, c endpoints.Candidate) (string, int, error) {
		t0 := time.Now()
		conn, err := d.DialContext(pCtx, "tcp", c.Addr)
		if err != nil {
			return "", 0, err
		}
		_ = conn.Close()
		return c.Addr, int(time.Since(t0).Milliseconds()), nil
	})
	if err != nil {
		return nil, myEndpoints, err
	}

	conn, err := d.DialContext(ctx, "tcp", outcome.Winner.Addr)
	return conn, myEndpoints, err
}

func OpenOverlayUDP(ctx context.Context, d *dialer.Dialer, target string) (net.PacketConn, net.Addr, error) {
	return d.DialUDP(ctx, target)
}
```

## 6. Android Native Plugin Setup (`androidbridge`)

On Android (`minSdk 29`, `targetSdk 36`), embed the reference Kotlin templates (`androidbridge/android/*.kt`) into your application's own Android native plugin and manifest (the Go `androidbridge` package deliberately does not ship a transitive `mygo-plugin.json` manifest):

1. **Manifest integration**: Declare `MyGoIdentityProvider` (`${applicationId}.mygo.netid`, `android:exported="true"`, `<intent-filter>` action `com.yuanzhe.mygo.action.IDENTITY_PROVIDER`), `ACCESS_NETWORK_STATE`, and `<queries>` entries for `com.yuanzhe.mygo.action.IDENTITY_PROVIDER` and `com.yuanzhe.easytiermygo` so sibling identity consensus and `com.yuanzhe.easytiermygo.BridgeService` binding work across Android 11+ package visibility rules.
2. **Pre-populated allowlist & live convergence**: `MyGoCertAllowlist` initializes with `DEFAULT_OFFICIAL_SHA256` (mirroring Go's `DefaultOfficialCertFingerprints()` / `NewOfficialCertAllowlist()`). `MyGoIdentityConsensus` performs dual sibling discovery (`queryIntentContentProviders` plus `getInstalledPackages(GET_PROVIDERS)` scanning `*.mygo.netid` authorities for OEM ROM compatibility) and bidirectional `Earliest-Timestamp Wins` convergence, invoking the optional `MyGoIdentityConsensus.onConverged` callback whenever the local `NodeID` converges to an earlier sibling record.
3. **Backup exclusion**: Exclude `<filesDir>/mygo_node_id.json` from Android cloud Auto Backup so restoring app data onto a new phone never clones an old device's `NodeID` (`ResolveIdentity` and `MyGoIdentityConsensus` also bind every record to the local app's own `self_android_id` and regenerate on mismatch).
4. **Runtime registration**: Call `androidbridge.RegisterNativeProvider(provider, filesDir, packageName)` during app initialization. This wires `nodeid.RegisterAndroidProvider`, `bridge.RegisterPlatformDialer` (Binder `Os.socketpair` FDs), and `netaddr.RegisterInterfaceProvider` (`ConnectivityManager` snapshots bypassing Android 11+ `NETLINK_ROUTE` restrictions) in one step.

## 7. Quick Reference and Troubleshooting

| Symptom | Cause and Resolution |
|---|---|
| `dialer.ErrFakeIPBlocked` returned when dialing a hostname | The host's system DNS is intercepted by a Fake-IP proxy (`198.18.0.0/15`) and direct MagicDNS/Hub DNS could not resolve the name. Ensure `dialer.Config.HubDNSAddr` is populated from `bridge.Status.DNSAddr` when using `*.mygo.internal` names, or pass a valid IP/public domain. |
| Android app cannot reach overlay virtual IPs while Clash VPN is active | When Clash holds Android's `VpnService`, EasyTier MyGo runs in `DataplaneAndroidUserspace` (`Mode B`). Always dial through `dialer.New` with `OpenProxyConn: client.OpenSOCKS5` (and accept inbound streams via `client.ListenInbound`) rather than calling raw `net.Dial` against virtual IPs. |
| Remote peer connections arrive from `127.0.0.1` in `no_tun` mode | Userspace EasyTier and Tailscale forward inbound virtual connections over host loopback. Never trust `RemoteAddr == 127.0.0.1` as local-host authorization; authenticate peers cryptographically and keep `FilterOptions.AllowLoopback: false` for remote endpoint lists. |
| Android `StateStandby` sleeps while awaiting unsolicited remote wakeups | Hold an active `client.AcquireLease` session only while background inbound readiness is enabled, and `Close()` the lease session when returning to normal client-only operation. |
