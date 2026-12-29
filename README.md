# MyGo-Network

**MyGo-Network** (`github.com/YuanZhe-99/MyGo-Network`) is a headless cross-platform networking foundation module for **Windows, macOS, Linux, and Android**, written in Go with Android Kotlin bridge templates and released under the MIT License.

It gives MyGo desktop and mobile applications one deterministic `4x4` **Node ID**, a zero-secret local IPC client and server for **EasyTier MyGo**'s **App Network Assistant** (`mygo-netbridge/v1`) with per-network scoped wake, unified three-channel peer discovery (assistant, standalone EasyTier, and LAN mDNS), duplicate-network arbitration with on-demand SHA-256-verified EasyTier core caching, proxy-clean endpoint discovery, and a Fake-IP-proof three-tier TCP/UDP dialer. It contains no UI code and keeps daemon state machines, OS VPN ownership, and user interfaces in consuming applications.

**[English Documentation](doc/en-us/README.md)** · **[中文文档](doc/zh-cn/README.md)** · **[User Guide](doc/en-us/user-guide.md)** · **[用户指南](doc/zh-cn/user-guide.md)** · **[App Integration](doc/en-us/app-integration.md)** · **[应用接入指南](doc/zh-cn/app-integration.md)** · **[Changelog](doc/en-us/version-history.md)**

---

## Supported Platforms

| Platform | Architectures | Key OS Mechanisms | Notes |
|---|---|---|---|
| **Windows** | x64, ARM64 | `MachineGuid` + boot volume serial `NodeID`; Win32 `AF_UNIX` DACL & token integrity IPC; `%LOCALAPPDATA%\MyGo\cores` | Identical `NodeID` across desktop user processes and `LocalSystem` services |
| **macOS** | Apple silicon (`arm64`), Intel (`x64`) | `IOPlatformUUID` + APFS data volume UUID `NodeID`; `LOCAL_PEERCRED` Unix IPC; `~/Library/Application Support/MyGo/cores` | Preserves `NodeID` across macOS upgrades while separating erased or cloned volumes |
| **Linux** | x64, ARM64 | `/etc/machine-id` `NodeID`; `SO_PEERCRED` + `SO_PEERGROUPS` Unix IPC; `$XDG_DATA_HOME/mygo/cores` | Pure static `CGO_ENABLED=0` support |
| **Android** | ARM64 (Android 10+ / API 29+) | `MyGoIdentityProvider` `Earliest-Timestamp Wins` consensus; Binder `Os.socketpair` dual-dataplane IPC; `ConnectivityManager` link snapshots | Multi-APK `NodeID` consensus without changing APK signing keys; coexists with third-party VPN and proxy apps |

## Package Structure & Core Capabilities

| Package | Scope |
|---|---|
| `nodeid` | `4x4` 64-bit `NodeID` derivation, formatting, Android provider hook, and `ParseTarget` single-input classification |
| `netkey` | `mygo-same-net` membership keys and non-reversible `PublicID()` arbitration digests |
| `bridge` | `mygo-netbridge/v1` NDJSON IPC client and peer-credential-checked server, per-network capabilities, scoped SOCKS5 and scoped wake, role-aware `Manager`, SOCKS5 and inbound streams |
| `peerdisc` | Unified Channel 1 (assistant), Channel 2 (standalone `no_tun` EasyTier), and Channel 3 (`landisc` LAN mDNS) peer discovery, dynamic-port mesh hostnames, on-demand cached resolution |
| `landisc` | Zero-custom-port RFC 6762 / RFC 6763 LAN mDNS / DNS-SD (`_mygo._tcp.local.`) responder and on-demand querier over shared `SO_REUSEADDR`/`SO_REUSEPORT` sockets |
| `netaddr` | Proxy TUN, cellular CGNAT, Fake-IP, virtual bridge, and Fusion adapter/sentinel filtering, passive endpoint snapshots, MagicDNS lookup |
| `endpoints` | Dynamic and stored TCP listeners, network-aware capacity limits, three-tier ranking, and grace-window parallel probing |
| `dialer` | Fake-IP-blocking, overlay-DNS-aware TCP (`DialContext`) and UDP (`DialUDP`) direct or SOCKS5 dialer |
| `arbitrator` | Per-network standalone-vs-assistant EasyTier delegation with inbound TCP requirements and a 3-second disconnect debounce |
| `orchestrator` | Versioned per-network ownership of standalone instances and dependent streams |
| `etcores` | On-demand SHA-256-verified official EasyTier (`v2.7.2`) desktop archive downloader and leased shared cache |
| `androidbridge` | Android active-signer allowlist, `MyGoIdentityProvider` consensus, `BridgeService` `socketpair`, link snapshots, offline Kotlin template export |

`internal/workcache` (bounded shared work) and `tools/checkdocs` (bilingual documentation mirror check) support the public packages. See the [Package & Function Index](doc/en-us/functions/INDEX.md) for exported entry points.

### Highlights

- **Stable identity with key separation**: `nodeid.LocalNodeID()` derives a canonical 64-bit address (`e4a9 1c08 7b3d 2f10`) from OS installation fingerprints that survives reinstalls and user-vs-helper run mode changes. Applications keep their own CSPRNG authentication keys; `NodeID` is never used to derive secrets.
- **Zero-secret assistant bridging**: `bridge` connects over `bridge.sock` (desktop) or Binder `Os.socketpair` (Android), strictly separate from the assistant's administrative socket, and never exposes `network_secret`, raw configuration, or reversible key bytes. Services and activity leases can be limited to waking one network when the assistant advertises `wake.scoped`.
- **Power-aware lifecycle**: `bridge.Manager` shares one watch across foreground use and active sessions, suspends client-role apps after a 15-second idle grace (`BackgroundSuspend`), and keeps server-role registrations reachable without idle wake leases (`BackgroundPassiveInbound`).
- **Duplicate-network arbitration and shared cores**: `arbitrator` compares non-reversible `PublicNetID` digests with the assistant's networks, delegating duplicates and running standalone only when needed; `etcores` downloads and verifies pinned EasyTier archives only on explicit request into a shared per-user cache.
- **Proxy-clean, Fake-IP-safe dialing**: `netaddr` filters proxy TUNs, cellular CGNAT links, `198.18.0.0/15` Fake-IPs, virtual bridges, Fusion adapters and sentinel addresses, and bare overlay DNS zones; `endpoints` ranks `TierLocalManual > TierPeerManual > TierAuto` with a `1500 ms` cross-tier and `150 ms` intra-tier grace window; `dialer` resolves overlay names only through dedicated resolvers and routes TCP/UDP directly or through SOCKS5.

## Installation, Import & Compatibility

Requires **Go 1.27.5+**:

```sh
go get github.com/YuanZhe-99/MyGo-Network@v0.4.0
```

- **Dependencies**: `github.com/YuanZhe-99/MyGo-Helper` `v0.1.2` (filesystem and peer-credential primitives) and `golang.org/x/sys` `v0.51.0`. The dependency graph excludes `github.com/egoist/mygo`, `MyGo-UI`, and every GUI or application package.
- **Pure-Go builds**: Every package compiles with `CGO_ENABLED=0` for Windows, macOS, Linux, and Android.
- **Android hosts**: Embed the `androidbridge/android/*.kt` templates (or export them with `androidbridge.KotlinSources`) into your own Android native plugin (`minSdk 29`, `targetSdk 36`).
- **Optional assistant**: All features work without EasyTier MyGo installed; an installed App Network Assistant upgrades connectivity without re-pairing or changing `NodeID`s.

## Minimal Example

Compute this device's `NodeID`, attach to an App Network Assistant if one is running, and dial an overlay or direct endpoint safely:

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
	cfg := dialer.Config{Bridge: client}
	if st, err := client.Status(ctx); err == nil {
		cfg.HubDNSAddr = st.DNSAddr
		if dialer.RequiresProxy(st) {
			cfg.OpenProxyConn = client.OpenSOCKS5
		}
	}
	return dialer.New(cfg).DialContext(ctx, "tcp", addr)
}
```

For service registration, scoped wake, arbitration, discovery, and Android wiring, see the **[User Guide](doc/en-us/user-guide.md)** ([中文用户指南](doc/zh-cn/user-guide.md)) and the **[App Integration Guide](doc/en-us/app-integration.md)** ([应用接入指南](doc/zh-cn/app-integration.md)).

## Network Access, Security & Boundaries

- **Zero background network traffic**: Importing or initializing `MyGo-Network` makes no external connections. Local discovery uses loopback/Unix IPC (`bridge.sock` / Android Binder), LAN mDNS only while advertising or querying, and dedicated DNS queries only when configured.
- **Explicit on-demand downloads only**: HTTPS requests to `github.com/EasyTier/EasyTier/releases` occur solely when a desktop host calls `etcores.EnsureInstalled` or `etcores.Install`, and every archive is verified against its pinned SHA-256 digest before atomic installation.
- **Zero secret leakage**: `mygo-netbridge/v1` never transmits `network_secret`, raw TOML configurations, `tailscaled.state`, private keys, or reversible `NetKey` bytes, and carries no administrative route, DNS, exit-node, or certificate mutations.
- **Loopback is not identity**: Userspace overlays deliver inbound connections from `127.0.0.1`; never treat a loopback source as same-host proof, and authenticate peers cryptographically.
- **Headless boundary**: No package imports `MyGo-UI`, `github.com/egoist/mygo`, a GUI toolkit, or consuming applications.

## Development & Verification

Run from the module root with `GOWORK=off`:

```sh
gofmt -l .
go mod tidy -diff
go vet ./...
go test ./...
go test -race ./...
CGO_ENABLED=0 go test ./...
GOOS=android GOARCH=arm64 CGO_ENABLED=0 go vet ./...
go run ./tools/checkdocs
go list -deps ./...
```

CI runs the native test matrix on Linux, Windows, and macOS, Android Binder instrumentation on an API 35 emulator, and auxiliary SDK-free Darwin compilation and Mach-O verification on Linux; releases publish only from verified annotated `vX.Y.Z` tags. See [Development](doc/en-us/development.md) for the full gate, Android instrumentation, CI, and release workflows.

## Documentation

- **English (`doc/en-us/`)**: [Documentation Home](doc/en-us/README.md) · [User Guide](doc/en-us/user-guide.md) · [App Integration Guide](doc/en-us/app-integration.md) · [Architecture](doc/en-us/architecture.md) · [Platform Notes](doc/en-us/platform-notes.md) · [Package & Function Index](doc/en-us/functions/INDEX.md) · [Development](doc/en-us/development.md) · [Dependencies & Notices](doc/en-us/third-party.md) · [Translation Guide](doc/en-us/translation-guide.md) · [Version History](doc/en-us/version-history.md)
- **简体中文 (`doc/zh-cn/`)**: [文档首页](doc/zh-cn/README.md) · [用户指南](doc/zh-cn/user-guide.md) · [应用接入指南](doc/zh-cn/app-integration.md) · [架构设计](doc/zh-cn/architecture.md) · [各平台实现说明](doc/zh-cn/platform-notes.md) · [包与函数索引](doc/zh-cn/functions/INDEX.md) · [开发指南](doc/zh-cn/development.md) · [第三方依赖](doc/zh-cn/third-party.md) · [翻译指南](doc/zh-cn/translation-guide.md) · [版本历史](doc/zh-cn/version-history.md)

## License

`MyGo-Network` is licensed under the [MIT License](LICENSE). Direct dependencies (`MyGo-Helper` under MIT and `golang.org/x/sys` under BSD-3-Clause) and the process-level IPC boundaries with external GPL-3.0 (`Easytier-MyGo`) and LGPL-3.0 (official EasyTier binaries) components are documented in [THIRD_PARTY_NOTICES.md](THIRD_PARTY_NOTICES.md) and [doc/en-us/third-party.md](doc/en-us/third-party.md).
