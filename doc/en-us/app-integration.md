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
	// Format groups digits for display. Hex returns the compact identifier for storage and transport.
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

Android 8.0+ scopes `Settings.Secure.ANDROID_ID` to the signing key. Different signers can converge on one `4x4` `NodeID` while a trusted provider carrying the earlier record remains reachable. Separate offline installations can initially disagree. Removing all records loses the previous consensus. Each Android host embeds the `androidbridge/android/*.kt` templates.

1. **Discovery**. Export `MyGoIdentityProvider` at `${applicationId}.mygo.netid` with the `com.yuanzhe.mygo.action.IDENTITY_PROVIDER` action and matching `<queries>`. Only enumerate visible providers if a direct lookup confirms the local enabled, exported provider is missing from a successful action query.
2. **Trust**. `MyGoCertAllowlist` checks all current `apkContentsSigners` against registered fingerprints. Only debuggable hosts additionally allow an identical active signer set. Verify every other package sharing the calling UID. The bridge compares UID, installation and update times, and active signers before binding and at connection. A dead binding invalidates the installation hint.
3. **Bidirectional `Earliest-Timestamp Wins` consensus & backup-clone invalidation**:
   - Give `<filesDir>/mygo_node_id.json` a single owner. With `MyGoIdentityConsensus`, pass an empty state directory to `RegisterNativeProvider`. Go-only hosts can use `androidbridge.ResolveIdentity` with their own directory. It serializes the read, comparison and atomic write within the process. Both implementations check `self_android_id` against the current device's `ANDROID_ID` before accepting a restored record. Exclude the file from Android Auto Backup (`android:fullBackupContent` / `dataExtractionRules`).
   - When querying a sibling provider (`ContentProvider.call("get_node_id", null, extras)`), the caller attaches its current valid local record (`caller_node_id`, `caller_created_at_ms`) in `extras`. The receiving `MyGoIdentityProvider` reads (or derives and persists) its own local record, ignores any remote timestamp beyond `now + 5min` (`IdentityMaxFutureSkew`), adopts and atomically persists the earlier record bound to **its own** `self_android_id` if the caller is earlier, notifies the optional `MyGoIdentityConsensus.onConverged` listener when its local `NodeID` changes, and returns the winning `(node_id, created_at_ms)` in the reply `Bundle`.
   - If no sibling app has initialized an ID yet, the first installed MyGo app derives `HMAC-SHA256("mygo/node-id/v1", "android\x00" + lower(self_android_id))[:8]`, records `created_at_ms`, and becomes the seed that reachable, trusted siblings can inherit.
   - Register the provider hook during Android startup via `nodeid.RegisterAndroidProvider(...)` before calling `nodeid.LocalNodeID()`. `MyGoIdentityConsensus.resolve(context, force = false)` caches the converged record in memory with a 10-minute cooldown (`MIN_RECONCILE_INTERVAL_MS`) so Binder transactions and Activity lifecycle changes do not re-query `PackageManager` or `ContentResolver` repeatedly.

### 2.3 Legacy 9-digit host ID compatibility and in-place record promotion

Applications migrating from a legacy 9-digit decimal host ID (`nodeid.KindLegacyKyokaiID`) to the unified `4x4` `NodeID` preserve backward compatibility with older controllers without requiring users to re-enter saved credentials:

1. **Settings-only legacy ID**: The main window, connection input placeholder, and device history cards display **only** the `4x4` `NodeID`. The `Ed25519`-derived 9-digit ID (`482 916 735`) moves exclusively to **Settings › Compatibility › Legacy ID** (read-only) and is published in `ServiceRegistration.Meta["kyokai_legacy_id"]` so older controllers can still resolve upgraded hosts via `bridge.ResolveQuery{MetaKey: "kyokai_legacy_id", MetaValue: "482916735"}`.
2. **Legacy host broadcast**. Enable `KeepLegacyHostBroadcast` only while older controllers need the standalone advertisement. A matching assistant network then keeps `RunStandalone` with `LegacyBroadcastActive`. Disable it once every controller can use the new discovery path.
3. **In-place controller promotion**: Handshake messages carry the 8-byte `mygo_node_id` under the host's dual `Ed25519 + ML-DSA-65` signature. When an upgraded controller connects to (or discovers) a saved 9-digit host and verifies its signed `mygo_node_id`, it atomically promotes the primary key of saved host credentials, known-host fingerprints, aliases, and display profiles from the 9-digit ID to the `16-hex` `NodeID` (retaining `legacy_id` internally for deduplication).

## 3. Connecting to EasyTier MyGo "App Network Assistant" (`mygo-netbridge/v1`)

When **EasyTier MyGo** runs with **App Network Assistant** enabled, supported apps attach through `github.com/YuanZhe-99/MyGo-Network/bridge`:

- **Desktop (`bridge.sock`)**: `bridge.NewDefaultClient()` dials `bridge.DefaultSocketPaths()` (`SystemSocketPath()` when the privileged helper is active, falling back to `UserSocketPath()`). `bridge.sock` is physically separate from `Easytier-MyGo`'s administrative `ctl.sock`: it authenticates the active desktop user via `MyGo-Helper/localipc`, never exposes `network_secret` or `tailscaled.state`, and works identically across **No privileges** (`DataplaneUserspaceSOCKS5`), **Follow GUI**, and **Background service** (`DataplaneTUN` or `DataplaneUserspaceSOCKS5`).
- **Android (`BridgeService` + `Os.socketpair`, dual-dataplane)**: On Android, register the Binder `Os.socketpair(AF_UNIX, SOCK_STREAM)` dialer with `bridge.RegisterPlatformDialer`. Binding `com.yuanzhe.easytiermygo.BridgeService` with `BIND_AUTO_CREATE` wakes `Easytier-MyGo` headlessly (`HostImpl.startHeadless`), validates all active signers on the caller APK against the official MyGo SHA-256 allowlist, exempts the hub from Android 12+ cached-app freezing while bound, and supports **both** Android dataplanes with zero `127.0.0.1` ports:
  - **Mode A (`DataplaneAndroidVPN`)**. Check `CallerRouted` before using the kernel route. Excluded callers need a proxy.
  - **Mode B (`DataplaneAndroidUserspace`)**. Use SOCKS5 for overlay TCP and UDP when another VPN owns the system slot or the user selects coexistence mode. Negotiate virtual TCP inbound separately.
- **Lifecycle (`bridge.Manager`)**. Set `InitialForeground` from actual visibility and forward transitions to `SetForeground`. A hidden client starts suspended. A hidden passive server with a service starts without a topology watch. `EnsureAwake` requests a fresh active view for a bounded interaction. Hold `AcquireActivity` across longer sessions and call its release function on completion.
  - **`BackgroundSuspend`**. The last release drops the wake lease immediately. Once hidden and inactive for `IdleGrace` (default 15 seconds), the manager closes its watch, registrations and waiters before `OnIdleSuspend`. Use `OnWake` to resume suspended work.
  - **`BackgroundPassiveInbound`**. After the same grace period, keep the service registered and drop the topology watch and peers. `watch.capabilities` provides routing changes without peer scans. Removing the service with `SetService(nil)` allows full suspension. Passive mode holds no idle lease.
  - **Scoped wake**. For a known target, a hub advertising `wake.scoped` accepts `service.register.scoped` and `lease.acquire.scoped` with a nonempty `wake_network_id` from its current network list. These operations restrict standby demand only. Authentication, service visibility and transport selection are unchanged. A missing scope or unsupported handler fails without granting a global lease. Closing the session releases demand. On Android, `android.trusted_wifi` signals a local policy pause. A matching EasyTier client can suspend its own mesh without assuming that the router provides inbound access.
  - **Inbound ownership**. A TCP waiter needs a confirmed TCP service registration, `OnInbound` and `SupportsInboundTCP` (forwarding required and `listen.accept.tcp` advertised). `ListenFilter` may restrict it further. In `ManagerSnapshot`, `InboundListening` means an accept is pending. `InboundConfirmed` requires a successful stream. The receiver owns and closes every stream delivered to `OnInbound`, including after shutdown.
- **Dynamic OS-allocated ports & unified 3-channel discovery (`endpoints.ListenDynamicTCP`, `landisc`, `peerdisc`)**: Avoid hardcoded sibling app TCP or UDP port tables by binding via `endpoints.ListenDynamicTCP(host, preferredPort)` (falling back automatically to an OS-allocated ephemeral port when `preferredPort` is `0` or occupied) and enabling Channel 3 LAN mDNS (`peerdisc.Config{EnableLAN: true}` backed by `landisc` over shared `SO_REUSEADDR`/`SO_REUSEPORT` `224.0.0.251:5353`, `_mygo._tcp.local.`). Publish the actual dynamic port in `bridge.ServiceRegistration`, compact 32-byte Channel 2 hostnames via `peerdisc.FormatMeshHostname(service, nodeIDHex, actualPort)` (`<svc>-<16hex>-<4hexport>`), and Channel 3 LAN mDNS via `Engine.SetLocalAdvertisement(actualPort, displayName, platform, meta)` (which opens `:5353` passively only while active and tears it down with a `TTL=0` goodbye on `Engine.SetSuspended(true)`). `peerdisc.Engine` then merges Channel 1 (`ChannelBridge`), Channel 2 (`ChannelStandalone`), and Channel 3 (`ChannelLAN`, `NetworkID: "lan"`, `NetworkName: "LAN"`) in O(N) `BuildSnapshot`, while `Refresh` and `ResolveNodeID` execute bounded `<450ms` ephemeral-port `landisc.Query` sweeps in parallel with Channel 1/2 resolution so same-Wi-Fi `4x4` `NodeID`s resolve to `<lan_ip>:<dynamic_port>` even with zero `EasyTier MyGo` and zero built-in EasyTier.

```go
package netsetup

import (
	"context"
	"net"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
)

// Pass the bound listener's actual port and the current UI visibility.
func ConnectAssistant(ctx context.Context, reg bridge.ServiceRegistration, visible bool, serve func(net.Conn)) *bridge.Manager {
	mgr := bridge.NewManager(bridge.ManagerConfig{
		Service:           &reg,
		InitialForeground: visible,
		BackgroundPolicy:  bridge.BackgroundPassiveInbound,
		OnInbound: func(c net.Conn) {
			defer c.Close()
			serve(c) // Authenticate the peer before handling requests.
		},
	})
	mgr.Start(ctx)
	return mgr
}

// Run from the session owner for the duration of an active transfer.
func Transfer(mgr *bridge.Manager, send func() error) error {
	release := mgr.AcquireActivity("transfer")
	defer release()
	return send()
}
```

## 4. Avoiding duplicate P2P networks (`arbitrator` + `netkey`) and on-demand cores (`etcores`)

Peer-to-peer MyGo apps allow users to configure built-in `no_tun` EasyTier networks so they work out of the box without installing `Easytier-MyGo`. When `Easytier-MyGo` **is** running on the same device and connected to the same EasyTier network, running two P2P instances for the same mesh wastes memory, battery, and NAT sockets.

- **Network matching**. Match `netkey.EasyTierKey(name, secret).PublicID()` against connected `NetworkStatus.PublicNetID` values. `HubMatched` alone cannot authorize delegation. Loss of required inbound support on a connected match selects `RunStandalone` immediately. Loss of the match after delegation uses `DefaultDisconnectDebounce` (3 seconds).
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
			// Stop the local instance for ev.NetworkID.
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
   - Use `netaddr.DetectLocalEndpoints` with the latest assistant status or nil for passive projection. This excludes proxy, cellular, virtual bridge, Fake-IP and internal service addresses. On link changes call `InvalidateLocalCache`. Only explicit diagnostics may use `ProbeLocalEndpoints`, which can open the assistant when status is nil, invoke system resolution and run CLI probes. Do not invoke it while suspended or when the assistant is disabled.
   - `netaddr.FilterRemoteEndpoints` sanitizes peer-advertised addresses and **never** accepts `127.0.0.1` / `::1` unless the peer was cryptographically verified as the exact same host (`AllowLoopback: true`), preventing userspace `no_tun` loopback-source rewriting traps.
   - On Android 11+ (`targetSdk 36`), pass `ConnectivityManager` snapshots via `netaddr.RegisterInterfaceProvider` + `androidbridge.ToInterfaceSnapshots` so interface discovery never fails on restricted `NETLINK_ROUTE` sockets.
2. **Three-tier ranking and parallel grace-window probing (`endpoints`)**:
   - **Tier 1 (`endpoints.TierLocalManual`)**: Explicit address override configured locally by the user for this peer.
   - **Tier 2 (`endpoints.TierPeerManual`)**: Public WAN / DDNS / port-forwarded endpoint explicitly published by the peer.
   - **Tier 3 (`endpoints.TierAuto`)**: Overlay virtual IPs and `<host>.<net>.mygo.internal` scoped domains from `bridge.Resolve`, standalone EasyTier IPs, external Tailscale/EasyTier MagicDNS names (`*.ts.net`, `*.et.net`), and verified LAN / `.local` endpoints.
   - `endpoints.ProbeParallel` probes candidates concurrently, giving higher-priority tiers a `1500 ms` cross-tier grace window and earlier candidates within the same tier a `150 ms` intra-tier grace window.
3. **Fake-IP-safe and SOCKS5-transparent dialing (`dialer`)**:
   - Pass user-entered and discovered hostnames intact to `DialContext` or `DialUDP`. Avoid system pre-resolution, including `net.ResolveUDPAddr`. Direct overlay lookups use `HubDNSAddr` (or `Status.DNSAddr` from bridge discovery). Without it, `*.ts.net` uses `TailscaleDNSAddr`, `*.et.net` uses `EasyTierDNSAddr` and `*.mygo.internal` fails. A missing, failed or unusable dedicated lookup never falls back to system DNS. Only ordinary direct names use `SystemLookupIP`.
   - With an opener, `ForceProxy` takes priority over `ShouldProxy`, which replaces the default overlay suffix and CGNAT matching rule. An explicit opener with either policy bypasses bridge discovery, so supply DNS for direct routes explicitly. Use `ForceProxy` on a required proxy path to get `ErrNoProxy` if no opener is available. SOCKS5 resolves names remotely for TCP and UDP. Pass the `net.Addr` returned by `DialUDP` unchanged to `WriteTo`. The example assumes a single unambiguous network. For multiple networks apply `ProxyScope` per candidate before dialing.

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
	useBridgeProxy := st != nil && dialer.RequiresProxy(*st)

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

## 7. Lifecycle and path ownership

### 7.1 Passive snapshots and on-demand discovery

`ReadLocalEndpoints` reports enumeration errors separately. A successful empty snapshot withdraws the old set. Keep a previous observation on a transient error unless its network or listener has already been retired. A `peerdisc.Snapshot` is valid only until `ValidUntil`; refresh the passive view on demand after expiry.

Use `Input.DisableBridge` when the assistant is disabled and `PassiveOnly` for reads. A targeted resolution probes unknown devices only with `AllowProbeSweep`. A nil context cannot initiate active discovery. On network or service replacement invalidate the engine cache, and cancel old work with `SetSuspended` when idle. Use `Engine.InvalidateOverlay` for an overlay-only change to keep independent LAN leases, and `Engine.InvalidateCache` when the physical link changes.

### 7.2 Network-scoped proxies, peer paths, and loopback delivery

Evaluate `bridge.ProxyScope` with the selected local `NetworkStatus.ID`, current status, and peer paths. A nonempty scope requires `OpenSOCKS5ForNetwork` and an exact ID acknowledgment before sending the destination. Check `ScopedSOCKS5` per network. Only a successful empty scope permits legacy `OpenSOCKS5`. Reject scope errors and missing or mismatched acknowledgments without retrying unscoped or direct. Call `Dialer.InvalidateStatus` on routing changes and rebuild configurations that captured an old resolver or opener.

Use `SplitPeerPaths` to keep each `PeerRecord.Paths` entry with its own services. Never borrow a port from another path or pair legacy arrays by position. A complete empty snapshot withdraws all peers, and revisions restart on reconnect. Read `DiscoveredEndpoint.Meta` for the registration attached to a particular address and port: a single device can run several instances of one service, so keep the network, address, port, and identity evidence together through authentication.

For `RequireInboundTCP`, a connected network with `CapabilitiesKnown` must provide `InboundTCP` in the arbitration view. When capabilities are unknown, caller routing or `SupportsInboundTCP` can also establish inbound support.

For a listener accepting IPv4 loopback traffic, check that `ManagerSnapshot.RegisteredServicePort` matches its current nonzero port. Call `bridge.WithLoopbackTCP` with the original status and the listener's current port. Only an exact match in `loopback_tcp_ports` on an online network with a scoped proxy qualifies. Discard the derived view on listener or network changes. System routing, virtual accept support, and the original snapshot remain unchanged.

### 7.3 Standalone instances, listeners, and probing

Keep a single `orchestrator.Manager` per application identity. Feed `Apply` a complete snapshot with a strictly increasing revision. Change `Intent.Config` only for an effective configuration change. Pass the arbitrator's decision unchanged across native boundaries, including a pending disconnect debounce. Set `NetworkConfig.RequireInboundTCP` for services that cannot delegate to an outbound-only connection. `UpdatePaths` advances independent DNS and route revisions without restarting an instance.

Use `ListenStoredTCP` to reserve a real listener and save its port after readiness, and register it only after success. Use `ProbeParallelWithPolicy` with `Discard` when a result owns a socket. The default race admits two simultaneous attempts and up to 32 candidates. On a failed connection call `ResolveAfterFailure` once, with the failed endpoints. An application's authentication step remains mandatory after discovery: `Verified` reports service probe success, and `Evidence` distinguishes hints, network proof, service probes, and application authentication.

### 7.4 Core leases and diagnostics

`AcquireInstalled` holds a cross-process lease until release; release it after the core and CLI exit. Content generations are stored by tag and platform, and `Remove` returns `ErrInUse` while a lease is held.

For explicit diagnostics `etcores.AcquireCachedCLI` checks the local CLI digest and holds a lease until release. It skips legacy manifests without a CLI digest and never downloads a core. If the external EasyTier CLI is missing, fails, or returns unusable data, diagnostics can try the verified cached copy. Each attempt has up to 550 ms within the caller's deadline, and repeated failures are cached for 30 seconds or until network invalidation.

### 7.5 Manager shutdown

`SetEnabled(false)` starts asynchronous teardown and allows re-enabling. For terminal shutdown, call `RequestClose` from callbacks and `WaitClosed` only from an external owner. It waits for workers, notifications, and the single `OnClose` invocation, including shutdown by parent cancellation.

### 7.6 Android source export

Export Android sources offline with `androidbridge.KotlinSources(namespace, identityOnly)` and compare the bytes against the pinned module in CI. The host owns manifest injection, package change notifications, and closure of delivered descriptors. Use `identityOnly` when the host supplies its own bridge service. Release builds check all active signers against the official set; debug builds additionally accept an identical signer set.
