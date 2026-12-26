# MyGo-Network

**MyGo-Network** (`github.com/YuanZhe-99/MyGo-Network`) is a headless cross-platform networking foundation module for **Windows, macOS, Linux, and Android**, written in Go (with an Android Kotlin native bridge plugin) under the MIT License.

It gives MyGo desktop and mobile applications a single deterministic `4x4` **Node ID**, a zero-secret local IPC client and server for **EasyTier MyGo**'s **App Network Assistant** (`mygo-netbridge/v1`), automatic duplicate-mesh arbitration with on-demand SHA-256-verified EasyTier core caching, proxy-clean LAN/overlay endpoint discovery, and a Fake-IP-proof 3-tier TCP/UDP dialer.

**[English Documentation](doc/en-us/README.md)** · **[中文文档](doc/zh-cn/README.md)** · **[User Guide](doc/en-us/user-guide.md)** · **[用户指南](doc/zh-cn/user-guide.md)** · **[App Integration](doc/en-us/app-integration.md)** · **[应用接入指南](doc/zh-cn/app-integration.md)** · **[Changelog](doc/en-us/version-history.md)**

---

## Supported Platforms

| Platform | Architectures | Key OS Mechanisms | Notes |
|---|---|---|---|
| **Windows** | x64, ARM64 | `MachineGuid` + boot volume serial `NodeID`; Win32 `AF_UNIX` DACL & token integrity IPC; `%LOCALAPPDATA%\MyGo\cores` | Identical `NodeID` across desktop user processes and `LocalSystem` services |
| **macOS** | Apple silicon (`arm64`), Intel (`x64`) | `IOPlatformUUID` + APFS data volume UUID `NodeID`; `LOCAL_PEERCRED` Unix IPC; `~/Library/Application Support/MyGo/cores` | Preserves `NodeID` across macOS upgrades while separating erased/cloned volumes |
| **Linux** | x64, ARM64 | `/etc/machine-id` `NodeID`; `SO_PEERCRED` + `SO_PEERGROUPS` Unix IPC; `$XDG_DATA_HOME/mygo/cores` | Pure static `CGO_ENABLED=0` support |
| **Android** | ARM64 (Android 10+ / API 29+) | `MyGoIdentityProvider` `Earliest-Timestamp Wins` consensus; Binder `Os.socketpair` dual-dataplane IPC; `ConnectivityManager` link snapshots | Multi-APK `NodeID` consensus without changing APK signing keys; coexists with Clash & third-party VPNs |

## Key Features

### Deterministic `4x4` Node Identity & Key Separation
- **Stable across reinstalls and run modes**: `nodeid.LocalNodeID()` derives a canonical 64-bit (`16`-hex) device address formatted in four 4-character groups (`e4a9 1c08 7b3d 2f10`) from OS installation fingerprints — remaining unchanged across app reinstalls, configuration resets, and User-vs-Helper privilege transitions.
- **Android cross-APK consensus**: `androidbridge` provides `MyGoIdentityProvider` reference templates supporting dual sibling discovery (`com.yuanzhe.mygo.action.IDENTITY_PROVIDER` intent lookup plus visible `*.mygo.netid` `PackageManager.GET_PROVIDERS` fallback), pre-populated official all-active-signer (`apkContentsSigners`) SHA-256 allowlist verification, and bidirectional `Earliest-Timestamp Wins` convergence bound to each app's own `ANDROID_ID` so sibling apps share one ID regardless of install order.
- **Single-box target parser**: `nodeid.ParseTarget` unambiguously classifies user input into `KindNodeID` (`4x4` spaced/hyphenated hex, `mg:<16hex>`, or bare 16-hex), `KindLegacyKyokaiID` (legacy 9-digit decimal host IDs), or `KindAddress` (IPv4, `[IPv6]`, `host:port`, `.local`, `.ts.net`, `.et.net`, or URL).
- **Strict cryptographic separation**: `NodeID` is used solely for addressing and display; applications keep their own CSPRNG private keys (`Ed25519`, `ML-DSA-65`, ECDSA, TLS 1.3 certificates) completely independent of OS identifiers.

### App Network Assistant Bridging (`mygo-netbridge/v1`)
- **Zero-secret local IPC (`bridge`)**: Connects to an installed **EasyTier MyGo** App Network Assistant over `bridge.sock` on desktop or `BridgeService` Binder `Os.socketpair(AF_UNIX, SOCK_STREAM)` file descriptors on Android — strictly isolated from administrative `ctl.sock` with zero exposure of `network_secret`, raw TOML configs, or `tailscaled.state`.
- **Android dual-dataplane (Clash coexistence)**: Works seamlessly over both Android system `VpnService` (`android_vpn`) and pure-userspace non-VPN hub mode (`android_userspace`) using stream-hijacked SOCKS5 TCP (`CONNECT`), portless in-band length-prefixed RFC 1928 UDP (`UDP ASSOCIATE`), and inbound virtual port forwarding (`listen.accept`) with zero `127.0.0.1` TCP ports.
- **Role-aware zero-polling coordinator (`bridge.Manager`)**: Coordinates a single `OpWatch` stream with `BackgroundSuspend` (default for client-role apps, auto-unbinding after `15s` idle grace so Android `Easytier-MyGo` enters `StateStandby` and Android Cached-App Freezer freezes idle apps) and `BackgroundPassiveInbound` (for server-role apps that close `OpWatch` with zero idle `AcquireLease` while keeping `ServiceRegistration` and userspace-only `ListenInbound` on `epoll_wait`), holding hub wake leases strictly during `AcquireActivity` references.

### Unified Peer Discovery, LAN mDNS, Dynamic Ports & Duplicate-Mesh Arbitration
- **Zero-custom-port LAN mDNS / DNS-SD (`landisc`)**: Standard RFC 6762 / RFC 6763 `_mygo._tcp.local.` discovery over shared `SO_REUSEADDR` / `SO_REUSEPORT` `224.0.0.251:5353` sockets so multiple MyGo apps and OS mDNS daemons coexist with zero custom UDP port occupation. Joins and advertises solely on `netaddr`-verified LAN IPv4 interfaces (excluding proxy TUNs, Fake-IPs, CGNAT/Tailscale, Fusion sentinels, link-local, VM bridges, and cellular adapters), sends both unicast and multicast replies for router resilience, runs strictly passive with zero background polling timers, and emits a `TTL=0` goodbye packet while tearing down its UDP socket completely on `StopResponder` or `SetSuspended(true)`.
- **Dynamic OS-allocated ports & unified 3-channel discovery (`endpoints`, `peerdisc`)**: `endpoints.ListenDynamicTCP` eliminates hardcoded sibling app port tables by binding an optional preferred/legacy port and falling back automatically to an OS-allocated ephemeral port. `peerdisc` encodes `(service, 16-hex NodeID, dynamic port)` into EasyTier's 32-byte hostname budget (`FormatMeshHostname` `<svc>-<16hex>-<4hexport>`), builds O(N) deduplicated `Peers` and per-network `ByNetwork` snapshots across Channel 1 (App Network Assistant), Channel 2 (standalone `no_tun` EasyTier), and Channel 3 (`landisc` LAN mDNS, `NetworkID: "lan"`), and resolves `NodeID`s on demand (`ResolveQuery{Refresh: true}`, parallel `<450ms` LAN query, and bounded cached probing with zero background tickers).
- **Automatic P2P deduplication (`arbitrator`, `netkey`)**: Matches app-configured EasyTier networks against `bridge.NetworkStatus.PublicNetID` using non-reversible `netkey.EasyTierKey(name, secret).PublicID()` digests — returning `DelegatedToHub` to pause duplicate standalone engines while the assistant covers the network, and `RunStandalone` after a 3-second disconnect debounce (`Arbitrator.ManagerHook`).
- **Shared verified EasyTier core cache (`etcores`)**: Downloads official pinned EasyTier desktop archives (`v2.7.2`) strictly on caller demand, verifies SHA-256 checksums, and installs `easytier-core` and `easytier-cli` atomically into a shared per-user directory so multiple desktop apps never download redundant copies.

### Proxy-Clean Discovery, 3-Tier Probing & Overlay Dialing
- **Interface & sentinel sanitization (`netaddr`)**: Automatically filters out proxy TUN adapters (Clash, Mihomo, Sing-box, Surge, Hiddify, V2Ray, Xray, Karing, FlClash), mobile cellular carrier CGNAT interfaces (`rmnet`, `ccmni`, `pdp_ip`, `clat`, `wwan`), `198.18.0.0/15` Fake-IPs, link-local ranges (`169.254.0.0/16`, `fe80::/10`), localized VM/Hyper-V/container/pseudo bridges (Docker, WSL, Hyper-V, Waydroid, ISATAP, Teredo, WAN Miniport), Fusion/DNS sentinel IPs (`100.100.100.1`, `100.100.100.2`, `100.100.100.53`, `100.100.100.100`, `100.100.100.101`, `fd4d:7947:6f00::/48`, `169.254.53.53`, `127.0.0.153`), and bare overlay DNS zone suffixes (`et.net`, `ts.net`, `<tailnet>.ts.net`, `mygo.internal`), while never trusting `127.0.0.1` remote socket addresses as same-host proof.
- **Grace-window 3-tier ranking (`endpoints`)**: Ranks `Tier 1 (LocalManual) > Tier 2 (PeerManual) > Tier 3 (Auto)` candidates and races them in parallel (`1500 ms` cross-tier grace, `150 ms` intra-tier RTT tie-break).
- **Fake-IP-safe TCP/UDP dialer (`dialer`)**: Blocks `198.18.0.0/15` Fake-IP hijacks (`ErrFakeIPBlocked`), queries Hub DNS or device-local MagicDNS (`100.100.100.100:53`, `100.100.100.101:53`) directly when system DNS is poisoned, and routes TCP and UDP transparently across direct sockets or SOCKS5 streams.

## Installation & Quick Start

Add `MyGo-Network` to your Go module (requires **Go 1.27.5+**):

```sh
go get github.com/YuanZhe-99/MyGo-Network@v0.3.0
```

Compute this device's `4x4` `NodeID`, attach to an active App Network Assistant if installed, and dial an overlay or direct endpoint safely:

```go
package quickstart

import (
	"context"
	"fmt"
	"net"

	"github.com/YuanZhe-99/MyGo-Network/bridge"
	"github.com/YuanZhe-99/MyGo-Network/dialer"
	"github.com/YuanZhe-99/MyGo-Network/nodeid"
)

func DialOverlayOrDirect(ctx context.Context, addr string) (net.Conn, error) {
	selfID, err := nodeid.LocalNodeID()
	if err != nil {
		return nil, err
	}
	fmt.Println("Local NodeID:", selfID.Format())

	client := bridge.NewDefaultClient()
	var cfg dialer.Config
	cfg.Bridge = client
	if st, err := client.Status(ctx); err == nil {
		cfg.HubDNSAddr = st.DNSAddr
		if st.Dataplane == bridge.DataplaneUserspaceSOCKS5 ||
			st.Dataplane == bridge.DataplaneAndroidUserspace ||
			(st.Dataplane == bridge.DataplaneAndroidVPN && !st.CallerRouted) {
			cfg.OpenProxyConn = client.OpenSOCKS5
		}
	}
	return dialer.New(cfg).DialContext(ctx, "tcp", addr)
}
```

For full step-by-step workflows, see the **[User Guide](doc/en-us/user-guide.md)** ([中文用户指南](doc/zh-cn/user-guide.md)) and **[App Integration Guide](doc/en-us/app-integration.md)** ([应用接入指南](doc/zh-cn/app-integration.md)).

## Package & Ecosystem Boundaries

| Package / Module | Scope |
|---|---|
| `nodeid` | `4x4` 64-bit `NodeID` derivation, formatting, Android provider hook, and `ParseTarget` |
| `netkey` | `mygo-same-net` membership keys and non-reversible `PublicID()` arbitration digests |
| `bridge` | `mygo-netbridge/v1` NDJSON IPC client & peer-credential-checked server, role-aware `Manager`, SOCKS5/inbound streams |
| `peerdisc` | Unified Channel 1 + Channel 2 + Channel 3 (`landisc` LAN mDNS) `NodeID` peer discovery, dynamic-port mesh hostnames (`FormatMeshHostname`), on-demand cached resolution |
| `landisc` | Zero-custom-port RFC 6762 / RFC 6763 LAN mDNS / DNS-SD (`_mygo._tcp.local.`) responder & on-demand ephemeral-port querier over shared `SO_REUSEADDR`/`SO_REUSEPORT` sockets |
| `netaddr` | Proxy TUN, cellular CGNAT, Fake-IP, virtual bridge & Fusion sentinel filtering + MagicDNS lookup |
| `endpoints` | Dynamic OS-allocated TCP binding (`ListenDynamicTCP`), 3-tier ranking (`TierLocalManual`, `TierPeerManual`, `TierAuto`), `ProbeParallel` |
| `dialer` | Fake-IP-blocking, MagicDNS-aware TCP (`DialContext`) & UDP (`DialUDP`) direct/SOCKS5 dialer |
| `arbitrator` | 3-second debounced standalone-vs-assistant EasyTier mesh deduplication |
| `etcores` | On-demand SHA-256-verified official EasyTier (`v2.7.2`) archive downloader and shared cache |
| `androidbridge` | Android SHA-256 signer allowlist, `MyGoIdentityProvider` consensus, `BridgeService` `socketpair`, link snapshots |
| `MyGo-Helper` *(dependency, MIT)* | Headless `os.Root` atomic file primitives (`fsutil`), local socket peer credentials (`localipc`), bundle signing |
| `Easytier-MyGo` *(optional external hub, GPL-3.0)* | Multi-engine EasyTier & Tailscale client serving `mygo-netbridge/v1` across process boundaries |

## Build & Verification from Source

### Prerequisites

- **Go 1.27.5+** (pure-Go compilation works with `CGO_ENABLED=0` across Windows, macOS, Linux, and Android).
- **CGO toolchain** (optional, required only when running `go test -race` on platforms supporting Go's race detector).
- **Android consumers**: JDK 17 and Android SDK (`minSdk 29`, `targetSdk 36`) when embedding the `androidbridge/android/*.kt` reference templates into a MyGo Android native plugin.

### Verification Commands

```sh
gofmt -l .
go vet ./...
go test -count=1 ./...
go test -race -count=1 ./...
CGO_ENABLED=0 go test -count=1 ./...
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go vet ./...
go run ./tools/checkdocs
go list -deps ./...
```

See [doc/en-us/development.md](doc/en-us/development.md) for cross-platform checks and local multi-module `go.work` workflows.

## Network Access, Security & Privacy

- **Zero background network traffic**: Importing or initializing `MyGo-Network` makes no external network connections. Local discovery uses only loopback/Unix IPC (`bridge.sock` / Android Binder) and local DNS queries when explicitly configured.
- **Explicit on-demand downloads only**: External HTTPS requests to `github.com/EasyTier/EasyTier/releases` occur solely when a desktop host application explicitly calls `etcores.EnsureInstalled` or `etcores.Install`, and every archive is verified against its pinned SHA-256 digest before extraction.
- **Zero secret leakage**: `mygo-netbridge/v1` never transmits `network_secret`, raw TOML configurations, `tailscaled.state`, private keys, or reversible `NetKey` bytes.

## Documentation

- **Guides**: [Documentation Home](doc/en-us/README.md) · [User Guide](doc/en-us/user-guide.md) · [App Integration Guide](doc/en-us/app-integration.md) · [Platform Notes](doc/en-us/platform-notes.md)
- **Developer Reference**: [Architecture](doc/en-us/architecture.md) · [Package & Function Index](doc/en-us/functions/INDEX.md) · [Development](doc/en-us/development.md) · [Dependencies & Notices](doc/en-us/third-party.md) · [Translation Guide](doc/en-us/translation-guide.md) · [Version History](doc/en-us/version-history.md)
- **中文文档**: [文档首页](doc/zh-cn/README.md) · [用户指南](doc/zh-cn/user-guide.md) · [应用接入指南](doc/zh-cn/app-integration.md) · [架构设计](doc/zh-cn/architecture.md) · [各平台实现说明](doc/zh-cn/platform-notes.md)

## License

`MyGo-Network` is licensed under the [MIT License](LICENSE). Direct dependencies (`MyGo-Helper` under MIT and `golang.org/x/sys` under BSD-3-Clause) and process-level IPC boundaries with external GPL-3.0 / LGPL-3.0 components are documented in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md).
