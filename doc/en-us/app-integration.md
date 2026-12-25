# Sibling and Third-Party MyGo App Integration Guide

This guide specifies how MyGo applications integrate `github.com/YuanZhe-99/MyGo-Network` to share a unified `4x4` `NodeID`, interoperate with **EasyTier MyGo**'s **App Network Assistant** (`mygo-netbridge/v1`), avoid duplicate P2P meshes, and select clean, Fake-IP-proof endpoints across Windows, macOS, Linux, and Android.

## 1. Architectural model: P2P apps vs. client-only apps

`MyGo-Network` supports two application profiles using the same packages and data contracts:

| Application Profile | Target Apps | Transport Channels Used | Standalone P2P Engine |
|---|---|---|---|
| **Peer-to-Peer (P2P) Apps** | Remote desktop, peer sync, and device companion MyGo apps | 1. Optional **EasyTier MyGo** App Network Assistant (`bridge`)<br/>2. Deduplicated app-managed `no_tun` EasyTier (`arbitrator` + `etcores` / `libeasytier_ffi.so`)<br/>3. Zero-custom-port LAN mDNS (`landisc`, `_mygo._tcp.local.`), proxy-clean LAN/mDNS, and external Tailscale/EasyTier interfaces (`peerdisc` + `netaddr` + `endpoints` + `dialer`) | **Yes** — runs zero-privilege `no_tun` EasyTier when no assistant covers the network; suspends automatically when delegated to the assistant |
| **Client-Only Apps** | Self-hosted server clients and pure client utilities | 1. Direct IP / HTTPS URL endpoints sanitized against proxy TUN churn and Fake-IP poisoning (`netaddr` + `endpoints` + `dialer`)<br/>2. Optional **EasyTier MyGo** App Network Assistant (`bridge` for Tailscale, EasyTier, `*.mygo.internal` DNS, and userspace SOCKS5 traversal) | **No** — does not embed or download standalone P2P `easytier-core` / `libeasytier_ffi.so` |

Both profiles remain 100 % functional when `Easytier-MyGo` is **not** installed. Installing and running `Easytier-MyGo` upgrades connectivity automatically without re-pairing devices or changing `NodeID`s.

## 2. Unified `4x4` `NodeID`, Android identity consensus, and legacy 9-digit ID migration

### 2.1 Computing `NodeID` and parsing single-box user targets

Every device displays one canonical 64-bit `NodeID` formatted as four 4-hex groups (`e4a9 1c08 7b3d 2f10`). The ID stays unchanged across app reinstalls, config resets, and desktop User-vs-Helper mode switches, changing only when the operating system is reinstalled (or an Android device is factory-reset). Keep your application's cryptographic authentication keys (`Ed25519`, `ML-DSA-65`, ECDSA, TLS 1.3 certificates) in their own CSPRNG key files — never derive private keys from `NodeID`.

Use `nodeid.ParseTarget` whenever your UI provides a single connection input box accepting a `4x4` `NodeID`, a legacy 9-digit decimal host ID (`nodeid.KindLegacyKyokaiID`), or a direct IP / hostname / URL:

```go
package netsetup

import (
	"fmt"

	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

func InitIdentityAndParseInput(userInput string) error {
	selfID, err := nodeid.LocalNodeID()
	if err != nil {
		return err
	}
	// UI display: "e4a9 1c08 7b3d 2f10"; wire/storage key: "e4a91c087b3d2f10"
	fmt.Println("This device NodeID:", selfID.Format(), "hex:", selfID.Hex())

	target, err := nodeid.ParseTarget(userInput)
	if err != nil {
		return err
	}
	switch target.Kind {
	case nodeid.KindNodeID:
		// Dial peer by 64-bit unified NodeID (target.NodeID)
	case nodeid.KindLegacyKyokaiID:
		// 9-digit legacy host ID (target.LegacyID, e.g. "482916735")
	case nodeid.KindAddress:
		// Direct IPv4, [IPv6], host:port, .local, .ts.net, .et.net, or URL (target.Address)
	}
	return nil
}
```

### 2.2 Android `MyGoIdentityProvider` (`Earliest-Timestamp Wins` without changing APK signing keys)

On Android 8.0+, `Settings.Secure.ANDROID_ID` is scoped per APK signing certificate. To guarantee that all supported MyGo apps and `Easytier MyGo` compute the **exact same `4x4` `NodeID` on the same phone** without changing existing APK signing keys — regardless of installation order and even if `Easytier MyGo` is installed months later — every MyGo Android app embeds the `androidbridge/android/*.kt` reference templates in its own Android native plugin:

1. **Manifest provider & dual sibling discovery**: Each app exports `MyGoIdentityProvider` at authority `${applicationId}.mygo.netid` with `<intent-filter><action android:name="com.yuanzhe.mygo.action.IDENTITY_PROVIDER" /></intent-filter>` and matching `<queries>` entries. At runtime, `MyGoIdentityConsensus` combines `PackageManager.queryIntentContentProviders(Intent(ACTION_IDENTITY_PROVIDER))` with a `PackageManager.getInstalledPackages(GET_PROVIDERS)` fallback scanning visible exported providers whose authority ends with `.mygo.netid` so sibling discovery remains reliable on OEM Android ROMs that do not index `<intent-filter>` on `<provider>`.
2. **Pre-populated multi-certificate SHA-256 verification**: `MyGoCertAllowlist` ships pre-populated with official release APK active signing certificate SHA-256 fingerprints (`DEFAULT_OFFICIAL_SHA256`, mirroring Go's `DefaultOfficialCertFingerprints()` and `NewOfficialCertAllowlist()`). Both `MyGoIdentityProvider.call("get_node_id")` and `MyGoIdentityConsensus.resolve` inspect `PackageManager.GET_SIGNING_CERTIFICATES` (`apkContentsSigners`), requiring every active signer on the peer APK to match the allowlist (rejecting any third-party APK; debug/same-signer builds additionally accept same-signer peers).
3. **Bidirectional `Earliest-Timestamp Wins` consensus & backup-clone invalidation**:
   - On startup, `androidbridge.ResolveIdentity` and `MyGoIdentityConsensus` read `<filesDir>/mygo_node_id.json` (`{node_id, self_android_id, created_at_ms}`). If `self_android_id` does not match the current device's `ANDROID_ID` (for example after restoring a cloud backup onto a new phone), the stale file is discarded immediately; also exclude `mygo_node_id.json` from Android Auto Backup (`android:fullBackupContent` / `dataExtractionRules`).
   - When querying a sibling provider (`ContentProvider.call("get_node_id", null, extras)`), the caller attaches its current valid local record (`caller_node_id`, `caller_created_at_ms`) in `extras`. The receiving `MyGoIdentityProvider` reads (or derives and persists) its own local record, ignores any remote timestamp beyond `now + 5min` (`IdentityMaxFutureSkew`), adopts and atomically persists the earlier record bound to **its own** `self_android_id` if the caller is earlier, notifies the optional `MyGoIdentityConsensus.onConverged` listener when its local `NodeID` changes, and returns the winning `(node_id, created_at_ms)` in the reply `Bundle`.
   - If no sibling app has initialized an ID yet, the first installed MyGo app derives `HMAC-SHA256("mygo/node-id/v1", "android\x00" + lower(self_android_id))[:8]`, records `created_at_ms`, and becomes the seed that later sibling installs inherit automatically.
   - Register the provider hook during Android startup via `nodeid.RegisterAndroidProvider(...)` before calling `nodeid.LocalNodeID()`. `MyGoIdentityConsensus.resolve(context, force = false)` caches the converged record in memory with a 10-minute cooldown (`MIN_RECONCILE_INTERVAL_MS`) so Binder transactions and Activity lifecycle changes do not re-query `PackageManager` or `ContentResolver` repeatedly.

### 2.3 Legacy 9-digit host ID compatibility and in-place record promotion

Applications migrating from a legacy 9-digit decimal host ID (`nodeid.KindLegacyKyokaiID`) to the unified `4x4` `NodeID` preserve backward compatibility with older controllers without requiring users to re-enter saved credentials:

1. **Settings-only legacy ID**: The main window, connection input placeholder, and device history cards display **only** the `4x4` `NodeID`. The `Ed25519`-derived 9-digit ID (`482 916 735`) moves exclusively to **Settings › Compatibility › Legacy ID** (read-only) and is published in `ServiceRegistration.Meta["kyokai_legacy_id"]` so older controllers can still resolve upgraded hosts via `bridge.ResolveQuery{MetaKey: "kyokai_legacy_id", MetaValue: "482916735"}`.
2. **Smart legacy host broadcast (`KeepLegacyHostBroadcast`)**: Controller-only builds (such as mobile controllers) and desktop hosts with remote access disabled set `KeepLegacyHostBroadcast: false`, suspending standalone EasyTier immediately whenever `Easytier-MyGo` shares the network. Desktop hosts with remote access enabled default `KeepLegacyHostBroadcast: true` so their lightweight host listener continues advertising the legacy mesh hostname to unupgraded controllers while routing outbound sessions through the App Network Assistant; once all authorized trusted devices have connected over the new protocol, Settings offers a one-click option to disable legacy broadcast.
3. **In-place controller promotion**: Handshake messages carry the 8-byte `mygo_node_id` under the host's dual `Ed25519 + ML-DSA-65` signature. When an upgraded controller connects to (or discovers) a saved 9-digit host and verifies its signed `mygo_node_id`, it atomically promotes the primary key of saved host credentials, known-host fingerprints, aliases, and display profiles from the 9-digit ID to the `16-hex` `NodeID` (retaining `legacy_id` internally for deduplication).

## 3. Connecting to EasyTier MyGo "App Network Assistant" (`mygo-netbridge/v1`)

When **EasyTier MyGo** runs with **App Network Assistant** enabled, supported apps attach through `github.com/YuanZhe-99/MyGo-Network/bridge`:

- **Desktop (`bridge.sock`)**: `bridge.NewDefaultClient()` dials `bridge.DefaultSocketPaths()` (`SystemSocketPath()` when the privileged helper is active, falling back to `UserSocketPath()`). `bridge.sock` is physically separate from `Easytier-MyGo`'s administrative `ctl.sock`: it authenticates the active desktop user via `MyGo-Helper/localipc`, never exposes `network_secret` or `tailscaled.state`, and works identically across **No privileges** (`DataplaneUserspaceSOCKS5`), **Follow GUI**, and **Background service** (`DataplaneTUN` or `DataplaneUserspaceSOCKS5`).
- **Android (`BridgeService` + `Os.socketpair`, dual-dataplane)**: On Android, register the Binder `Os.socketpair(AF_UNIX, SOCK_STREAM)` dialer with `bridge.RegisterPlatformDialer`. Binding `com.yuanzhe.easytiermygo.BridgeService` with `BIND_AUTO_CREATE` wakes `Easytier-MyGo` headlessly (`HostImpl.startHeadless`), validates all active signers on the caller APK against the official MyGo SHA-256 allowlist, exempts the hub from Android 12+ cached-app freezing while bound, and supports **both** Android dataplanes with zero `127.0.0.1` ports:
  - **Mode A (`DataplaneAndroidVPN`)**: `MyGoVpnService` owns `tun0` (routing official sibling packages by default and reporting `Status.CallerRouted = true`). Outbound sockets can dial virtual IPs directly through the kernel or via `OpenSOCKS5`.
  - **Mode B (`DataplaneAndroidUserspace`, Clash / third-party VPN coexistence)**: When Clash, Sing-box, or another VPN holds Android's single `VpnService` slot (`onRevoke`), or when the user enables **No-system-VPN coexistence mode** in `Easytier-MyGo`, `Easytier-MyGo` keeps `libeasytier_ffi.so`, `tsnet`, and `netmux` alive on an in-memory gVisor `UserspaceStack`. Outbound TCP (`CONNECT`) and UDP (`UDP ASSOCIATE` with in-band length-prefixed RFC 1928 frames) tunnel through `client.OpenSOCKS5`, while inbound virtual connections to ports registered via `RegisterServiceSession` arrive over `client.ListenInbound`.
- **Role-aware lifecycle manager (`bridge.Manager`) & zero-polling power saving**: Instead of polling `Status`/`Peers` or holding 24/7 wake leases, attach `bridge.NewManager` with one of two role-aware `BackgroundPolicy` modes:
  - **`bridge.BackgroundSuspend`** *(default for client-role apps)*: Runs a single `OpWatch` stream only while foregrounded or holding an active activity lease (`AcquireActivity`). After `IdleGrace` (`15s`) in the background with zero active leases, automatically closes `OpWatch`, `ServiceRegistration`, and `ListenInbound`, notifies `Arbitrate(nil)`, and calls `OnIdleSuspend` (on Android, `androidbridge.IdleSuspendHook()` / `MyGoBridgeClient.close()` -> `unbindService`) so `Easytier-MyGo` enters zero-power `StateStandby` and Android's Cached-App Freezer freezes the idle app at 0% CPU.
  - **`bridge.BackgroundPassiveInbound`** *(for server-role apps accepting unsolicited background inbound connections)*: After `IdleGrace` (`15s`) in the background with zero active leases, **closes `OpWatch`** (stopping hub peer/detail snapshots while UI is hidden) and holds **no idle hub `AcquireLease`**, while keeping `ServiceRegistration` (and `ListenInbound` only when `Dataplane` requires userspace forwarding, such as `DataplaneAndroidUserspace`) open on zero-timer `epoll_wait`.
  - **Strict on-demand activity leases (`AcquireActivity`)**: Acquire a reference-counted activity lease solely during active sessions or transfers; `bridge.Manager` holds `Client.AcquireLease` strictly while `activeRefs > 0` and releases it immediately at `0`.
- **Dynamic OS-allocated ports & unified 3-channel discovery (`endpoints.ListenDynamicTCP`, `landisc`, `peerdisc`)**: Avoid hardcoded sibling app TCP or UDP port tables by binding via `endpoints.ListenDynamicTCP(host, preferredPort)` (falling back automatically to an OS-allocated ephemeral port when `preferredPort` is `0` or occupied) and enabling Channel 3 LAN mDNS (`peerdisc.Config{EnableLAN: true}` backed by `landisc` over shared `SO_REUSEADDR`/`SO_REUSEPORT` `224.0.0.251:5353`, `_mygo._tcp.local.`). Publish the actual dynamic port in `bridge.ServiceRegistration`, compact 32-byte Channel 2 hostnames via `peerdisc.FormatMeshHostname(service, nodeIDHex, actualPort)` (`<svc>-<16hex>-<4hexport>`), and Channel 3 LAN mDNS via `Engine.SetLocalAdvertisement(actualPort, displayName, platform, meta)` (which opens `:5353` passively only while active and tears it down with a `TTL=0` goodbye on `Engine.SetSuspended(true)`). `peerdisc.Engine` then merges Channel 1 (`ChannelBridge`), Channel 2 (`ChannelStandalone`), and Channel 3 (`ChannelLAN`, `NetworkID: "lan"`, `NetworkName: "LAN"`) in O(N) `BuildSnapshot`, while `Refresh` and `ResolveNodeID` execute bounded `<450ms` ephemeral-port `landisc.Query` sweeps in parallel with Channel 1/2 resolution so same-Wi-Fi `4x4` `NodeID`s resolve to `<lan_ip>:<dynamic_port>` even with zero `EasyTier MyGo` and zero built-in EasyTier.

```go
package netsetup

import (
	"context"
	"io"
	"net"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

func ConnectAssistant(ctx context.Context) error {
	client := bridge.NewDefaultClient()

	st, err := client.Status(ctx)
	if err != nil {
		// Assistant not installed or disabled: continue seamlessly in standalone/direct mode.
		return nil
	}

	// Register this app's local service so verified MyGo peers discover it over TCP 25880
	// and Android userspace mode forwards inbound virtual streams to ListenInbound.
	reg := bridge.ServiceRegistration{
		AppID:   "com.example.mygoapp",
		AppName: "MyGo Companion",
		Service: "companion-rpc",
		Port:    41820,
		Protos:  []string{"tcp"},
		Meta:    map[string]string{"version": "2"},
	}
	svcSession, err := client.RegisterServiceSession(ctx, reg)
	if err != nil {
		return err
	}
	defer svcSession.Close()

	// Acquire a keep-awake lease only while background inbound readiness is required.
	leaseSession, err := client.AcquireLease(ctx, bridge.LeaseRequest{
		AppID:   "com.example.mygoapp",
		AppName: "MyGo Companion",
		Reason:  "background-inbound-standby",
	})
	if err != nil {
		return err
	}
	defer leaseSession.Close()

	// In Android non-VPN userspace mode (Clash coexistence), accept inbound virtual TCP streams:
	if st.Dataplane == bridge.DataplaneAndroidUserspace {
		ln := client.ListenInbound(ctx, bridge.ListenRequest{
			AppID:   reg.AppID,
			Service: reg.Service,
			Port:    reg.Port,
			Proto:   "tcp",
		})
		go func() {
			defer ln.Close()
			for {
				conn, err := ln.Accept()
				if err != nil {
					return
				}
				go handleInboundPeer(conn)
			}
		}()
	}

	// Resolve a target NodeID across all connected EasyTier and Tailscale networks
	// (Refresh: true triggers an immediate bounded hub sweep if not yet cached):
	targetID, err := nodeid.Parse("e4a9 1c08 7b3d 2f10")
	if err != nil {
		return err
	}
	peers, err := client.Resolve(ctx, bridge.ResolveQuery{
		NodeID:  targetID,
		Service: "companion-rpc",
		Refresh: true,
	})
	if err == nil && len(peers) > 0 {
		_ = peers[0].ScopedDomain // e.g. "desktop.office.mygo.internal"
	}

	// Subscribe to coalesced status & peer updates:
	return client.Watch(ctx, func(ev bridge.WatchEvent) {
		_ = ev.Status
	})
}

func handleInboundPeer(c net.Conn) {
	defer c.Close()
	_, _ = io.Copy(io.Discard, c)
}
```

## 4. Avoiding duplicate P2P networks (`arbitrator` + `netkey`) and on-demand cores (`etcores`)

Peer-to-peer MyGo apps allow users to configure built-in `no_tun` EasyTier networks so they work out of the box without installing `Easytier-MyGo`. When `Easytier-MyGo` **is** running on the same device and connected to the same EasyTier network, running two P2P instances for the same mesh wastes memory, battery, and NAT sockets.

- **Zero-secret network matching**: `Easytier-MyGo` publishes `netkey.EasyTierKey(name, secret).PublicID()` in `bridge.NetworkStatus.PublicNetID`. `arbitrator.Arbitrator` computes the same non-reversible `PublicID()` locally from the app's own config and returns `arbitrator.DelegatedToHub` when matched, or `arbitrator.RunStandalone` after a 3-second disconnect debounce (`arbitrator.DefaultDisconnectDebounce`) when the assistant stops.
- **On-demand shared core cache (`etcores`)**: Call `etcores.EnsureInstalled` **only** when at least one network evaluates to `RunStandalone` on desktop (and never in client-only apps). `etcores` checks `etcores.SharedDir()` first, downloads the pinned `v2.7.2` release archive from GitHub Releases only if missing, verifies the exact SHA-256 digest, and writes `easytier-core` and `easytier-cli` atomically via `MyGo-Helper/fsutil` so all desktop MyGo apps share a single verified binary set.

```go
package netsetup

import (
	"context"
	"runtime"

	"github.com/YuanZhe-99/MyGo-Network/arbitrator"
	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/etcores"
)

func ReconcileStandaloneMesh(
	ctx context.Context,
	arb *arbitrator.Arbitrator,
	hubStatus *bridge.Status,
	appNets []arbitrator.NetworkConfig,
) error {
	evals := arb.Evaluate(appNets, hubStatus)

	needStandaloneCore := false
	for _, ev := range evals {
		if ev.Decision == arbitrator.DelegatedToHub {
			// Stop local no_tun EasyTier instance for ev.NetworkID (unless ev.LegacyBroadcastActive is true)
			continue
		}
		needStandaloneCore = true
	}

	if !needStandaloneCore {
		return nil
	}

	// Download & verify official EasyTier v2.7.2 core on demand into the shared per-user MyGo cache.
	asset, ok := etcores.PinnedAsset(runtime.GOOS, runtime.GOARCH)
	if !ok {
		return etcores.ErrUnsupportedTarget
	}
	core, err := etcores.EnsureInstalled(ctx, etcores.Options{}, asset)
	if err != nil {
		return err
	}
	_ = core.CoreBinary // Launch standalone no_tun easytier-core for RunStandalone networks
	return nil
}
```

## 5. Three-tier address selection, sentinel exclusion, Fake-IP blocking, and dialing (`netaddr`, `endpoints`, `dialer`)

All MyGo apps (both P2P and client-only) route peer connections through `netaddr`, `endpoints`, and `dialer`:

1. **Sanitizing local and remote addresses (`netaddr`)**:
   - `netaddr.DetectLocalEndpoints` + `netaddr.MergeBridgeStatus` enumerates valid LAN, `.local` mDNS, standalone mesh, and App Network Assistant addresses (automatically probing `bridge.Status` and EasyTier MyGo unified DNS `100.100.100.53:53` / `127.0.0.153:53` / `hubStatus.DNSAddr` when needed) while automatically stripping proxy TUNs (Clash, Mihomo, Sing-box, Surge, Hiddify, V2Ray, Xray, Karing, FlClash), mobile cellular carrier CGNAT interfaces (`rmnet`, `ccmni`, `pdp_ip`, `clat`, `wwan`), `198.18.0.0/15` Fake-IPs, link-local addresses (`169.254.0.0/16`, `fe80::/10`), Docker/WSL/Hyper-V/VM/Waydroid/pseudo adapters, EasyTier MyGo Fusion/DNS sentinel addresses (`100.100.100.1`, `100.100.100.2`, `100.100.100.53`, `100.100.100.100`, `100.100.100.101`, `fd4d:7947:6f00::/48`, `169.254.53.53`, `127.0.0.153`), and bare overlay DNS zones (`et.net`, `ts.net`, `<tailnet>.ts.net`, `mygo.internal`).
   - `netaddr.FilterRemoteEndpoints` sanitizes peer-advertised addresses and **never** accepts `127.0.0.1` / `::1` unless the peer was cryptographically verified as the exact same host (`AllowLoopback: true`), preventing userspace `no_tun` loopback-source rewriting traps.
   - On Android 11+ (`targetSdk 36`), pass `ConnectivityManager` snapshots via `netaddr.RegisterInterfaceProvider` + `androidbridge.ToInterfaceSnapshots` so interface discovery never fails on restricted `NETLINK_ROUTE` sockets.
2. **Three-tier ranking and parallel grace-window probing (`endpoints`)**:
   - **Tier 1 (`endpoints.TierLocalManual`)**: Explicit address override configured locally by the user for this peer.
   - **Tier 2 (`endpoints.TierPeerManual`)**: Public WAN / DDNS / port-forwarded endpoint explicitly published by the peer.
   - **Tier 3 (`endpoints.TierAuto`)**: Overlay virtual IPs and `<host>.<net>.mygo.internal` scoped domains from `bridge.Resolve`, standalone EasyTier IPs, external Tailscale/EasyTier MagicDNS names (`*.ts.net`, `*.et.net`), and verified LAN / `.local` endpoints.
   - `endpoints.ProbeParallel` probes candidates concurrently, giving higher-priority tiers a `1500 ms` cross-tier grace window and earlier candidates within the same tier a `150 ms` intra-tier grace window.
3. **Fake-IP-safe and SOCKS5-transparent dialing (`dialer`)**:
   - If system DNS returns a `198.18.0.0/15` Fake-IP for a hostname, `dialer.Dialer` blocks the poisoned address (`dialer.ErrFakeIPBlocked`) instead of connecting to a local proxy interceptor that would trigger false TLS certificate mismatch errors, and retries direct UDP/TCP DNS queries against `bridge.Status.DNSAddr`, `100.100.100.100:53` (`*.ts.net`), or `100.100.100.101:53` (`*.et.net`).
   - When the App Network Assistant is in a userspace dataplane (`DataplaneUserspaceSOCKS5` or `DataplaneAndroidUserspace`, or when `!st.CallerRouted` under Android per-app VPN exclusions), `dialer.Dialer` routes both TCP (`DialContext`) and UDP (`DialUDP`, for QUIC/KCP media and remote desktop streams) transparently through `client.OpenSOCKS5`.

```go
package netsetup

import (
	"context"
	"time"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/dialer"
	"github.com/YuanZhe-99/MyGo-Network/endpoints"
	"github.com/YuanZhe-99/MyGo-Network/netaddr"
)

func DialBestPeerEndpoint(
	ctx context.Context,
	client *bridge.Client,
	st *bridge.Status,
	manualAddrs []string,
	remoteAddrs []netaddr.Endpoint,
) (endpoints.Candidate, error) {
	// Configure an overlay-aware dialer that automatically uses bridge.proxy.socks5
	// whenever the assistant runs in No-privileges or Android non-VPN userspace mode.
	useBridgeProxy := st != nil && (st.Dataplane == bridge.DataplaneUserspaceSOCKS5 ||
		st.Dataplane == bridge.DataplaneAndroidUserspace ||
		(st.Dataplane == bridge.DataplaneAndroidVPN && !st.CallerRouted))

	var hubDNS string
	if st != nil {
		hubDNS = st.DNSAddr
	}
	var opener dialer.ProxyConnOpener
	if useBridgeProxy {
		opener = client.OpenSOCKS5
	}

	d := dialer.New(dialer.Config{
		Bridge:        client,
		OpenProxyConn: opener,
		HubDNSAddr:    hubDNS,
	})

	pe := endpoints.PeerEndpoints{
		ManualAddrs: manualAddrs,
		Remote:      remoteAddrs,
		DefaultPort: "443",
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
		return endpoints.Candidate{}, err
	}
	return outcome.Winner, nil
}
```

## 6. Standard UI and Android manifest integration checklist

To keep networking predictable across every MyGo application, expose four consistent sections on the app's Network Settings screen:

| UI Section | Required Information and Controls |
|---|---|
| **This Device** | Formatted `4x4` `NodeID` (`e4a9 1c08 7b3d 2f10`) with one-click Copy, plus live **App Network Assistant** badge (`Connected to EasyTier MyGo · N shared networks`, `Android non-VPN userspace mode`, or `Standalone mode`). |
| **Built-in EasyTier Mesh** *(P2P apps only)* | List of app-configured `no_tun` EasyTier networks showing `Delegated to EasyTier MyGo (no duplicate mesh)` whenever `arbitrator` returns `DelegatedToHub`. Omit this section in client-only apps. |
| **Reachable & Published Endpoints** | Read-only chips of proxy-clean local LAN / `.local` / `.ts.net` / `.et.net` / `.mygo.internal` endpoints from `netaddr`, plus an optional **Published address (Tier 2)** input for WAN/DDNS port forwards. |
| **Peer 3-Tier Routes** | Per-peer breakdown of Tier 1 (local manual override), Tier 2 (peer published), and Tier 3 (assistant / mesh / LAN auto-discovered) endpoints with live RTT and active selection indicator. |
