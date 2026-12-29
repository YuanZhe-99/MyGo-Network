# Architecture

`MyGo-Network` provides headless peer-to-peer and overlay networking primitives shared across MyGo desktop and mobile applications on Windows, macOS, Linux, and Android. It never imports a GUI toolkit, `MyGo-UI`, or application business logic. Low-level filesystem safety, peer-credential verification, and bundle signing stay in `MyGo-Helper`; daemon state machines, OS VPN services, and user interfaces stay in consuming applications.

## Module boundaries and licensing

| Component | License | Role and Boundary |
|---|---|---|
| `MyGo-Helper` | MIT | `os.Root` atomic file operations (`fsutil`), local socket peer credentials (`localipc`), and manifest signatures (`bundlesig`). Contains zero networking or product domain concepts. |
| `MyGo-Network` | MIT | Deterministic `4x4` `NodeID` addressing, non-reversible `NetKey` public IDs, `mygo-netbridge/v1` IPC client/server, standalone-vs-assistant arbitration, on-demand EasyTier core cache, proxy-clean interface discovery, 3-tier endpoint ranking, and SOCKS5/direct dialing. |
| `Easytier-MyGo` | GPL-3.0 | Optional multi-engine EasyTier and Tailscale client acting as the **App Network Assistant**. Communicates with `MyGo-Network` consumers strictly across process boundaries over `mygo-netbridge/v1` IPC (`AF_UNIX` socket or Android Binder `Os.socketpair`). |
| Sibling MyGo Apps | App-owned | Peer-to-peer MyGo apps embed the full 3-layer stack; client-only MyGo apps embed direct addressing plus optional App Network Assistant bridging without a standalone P2P engine. |

## Packages

| Package | Responsibility |
|---|---|
| `nodeid` | Deterministic 64-bit `4x4` `NodeID` derivation from OS installation fingerprints, text formatting/parsing, Android provider registration, and `ParseTarget` single-input classification (`KindNodeID`, `KindLegacyKyokaiID`, `KindAddress`). |
| `netkey` | Domain-separated network membership key derivation (`mygo-same-net` for EasyTier `(name, secret)` and Tailscale `tailnet`) plus non-reversible `PublicID()` (`mygo-netkey-pub\x00`) digests. |
| `bridge` | Versioned newline-delimited JSON protocol (`mygo-netbridge/v1`, carrying peer `Hostname`/`Platform` and on-demand `ResolveQuery.Refresh`), peer-credential-verified `AF_UNIX` server (`MyGo-Helper/localipc`), pre-authenticated `ServeConn` entry point for Android `Os.socketpair` FDs, role-aware zero-polling `Manager` (`BackgroundSuspend` vs. `BackgroundPassiveInbound`), reference-counted activity wake leases, per-network scoped wake (`wake.scoped` with `service.register.scoped` and `lease.acquire.scoped`), network-scoped SOCKS5 acknowledgments, and stream-hijacked SOCKS5 / inbound forwarding. |
| `peerdisc` | Unified Channel 1 (App Network Assistant), Channel 2 (standalone `no_tun` EasyTier), and Channel 3 (`landisc` LAN mDNS) `NodeID` peer discovery, compact 32-byte dynamic-port mesh hostname encoding/parsing (`FormatMeshHostname` `<svc>-<16hex>-<4hexport>` and legacy formats), per-network `ByNetwork` grouping (including `"lan"`), and strictly on-demand cached probing/resolution with zero background tickers. |
| `landisc` | Per-link DNS-SD responder, shared on-demand queries, QU/QM reply selection, known-answer suppression and A/AAAA expiry. |
| `netaddr` | Cross-platform interface classification, proxy TUN / cellular CGNAT / `198.18.0.0/15` Fake-IP / VM bridge filtering, direct MagicDNS & Hub DNS `A`/`AAAA`/`PTR` queries and endpoint sanitization. Excludes named Fusion adapters (`EasyTier MyGo`, `etmygo0`) even when they change addresses. Existing sentinel filters and point-to-point TUN checks remain active. |
| `endpoints` | Conflict-free dynamic TCP port binding (`ListenDynamicTCP`, trying an optional preferred/legacy port before falling back to an OS-allocated ephemeral port), three-tier endpoint ranking (`TierLocalManual` > `TierPeerManual` > `TierAuto`), active-endpoint affinity, and parallel grace-window RTT probing (`ProbeParallel`). |
| `dialer` | TCP and UDP dialing with dedicated overlay DNS, Fake-IP filtering and SOCKS5 `CONNECT` or `UDP ASSOCIATE` over a relay or framed stream. |
| `arbitrator` | Matches EasyTier configurations by `PublicNetID` and selects the first connected network that supports the requested role. Changing the network identity or TCP listener requirement resets the 3-second disconnect debounce. Supports legacy host broadcasts and `bridge.Manager` integration via `ManagerHook`. |
| `etcores` | On-demand official EasyTier desktop archive downloader (`PinnedTag = "v2.7.2"`), SHA-256 checksum verifier, bounded ZIP extractor, and atomic shared per-user binary cache (`MyGo-Helper/fsutil`). |
| `androidbridge` | Multi-certificate SHA-256 active-signer allowlist (`CertAllowlist`), cooldown-cached `Earliest-Timestamp Wins` cross-APK `NodeID` consensus (`MyGoIdentityProvider`, 10-minute reconciliation cooldown), lifecycle-aware `BridgeService` Binder `Os.socketpair` client (`MyGoBridgeClient`), and Android 11+ `ConnectivityManager` link snapshots. |
| `orchestrator` | Applies versioned per-network intent, drains dependent streams on delegation, rejects late results and tracks independent DNS and route changes. |
| `internal/workcache` | Bounds concurrent reads and shared cached results without polling. |
| `tools/checkdocs` | CI and local verifier enforcing identical file lists, heading levels, table row counts, and byte-identical fenced code blocks across `doc/en-us` and `doc/zh-cn`. |

## Identity and key separation

`MyGo-Network` enforces a strict two-layer separation between deterministic device addressing and cryptographic authentication:

- **Deterministic `4x4` `NodeID` (`nodeid`)**: A 64-bit (`8`-byte / `16`-lowercase-hex) identifier formatted in four groups of four hex digits (`e4a9 1c08 7b3d 2f10`) and derived via `HMAC-SHA256("mygo/node-id/v1", platform || "\x00" || canonical_os_fingerprint)[:8]`:
  - **Windows** uses MachineGuid and the system boot volume serial. A missing component returns `ErrUnavailable`.
  - **Linux** reads a nonzero 32-digit hexadecimal machine ID from `/etc/machine-id` or `/var/lib/dbus/machine-id`.
  - **macOS** requires IOPlatformUUID and the Data volume UUID. Both desktop volume algorithms retain the original two-component derivation. Keep existing authenticated pairings when identification is temporarily unavailable.
  - **Android**: Resolved through `androidbridge` (`MyGoIdentityProvider`, `${applicationId}.mygo.netid`, using dual sibling discovery via `com.yuanzhe.mygo.action.IDENTITY_PROVIDER` intent resolution plus `PackageManager.GET_PROVIDERS` scanning for `*.mygo.netid` authorities) using bidirectional **Earliest-Timestamp Wins** consensus (with a 5-minute future clock-skew guard and optional `onConverged` listener) across installed official MyGo sibling APKs where all active `apkContentsSigners` match the pre-populated SHA-256 certificate allowlist, persisted in `<filesDir>/mygo_node_id.json` bound to each app's own `self_android_id` so cross-device backup restores invalidate automatically.
- **Cryptographic authentication keys remain random**: Consuming applications never derive private keys from `NodeID` or OS hardware identifiers. Each application authenticates peers with its own CSPRNG key material (`Ed25519` + `ML-DSA-65`, TLS 1.3 pinned certificates, ECDSA keystore keys, or `Easytier-MyGo`'s `<state>/computer.json` `Ed25519` challenge-response key). Knowing a machine's `MachineGuid` or `NodeID` never grants traffic-hijacking or impersonation capability.

## Three-channel transport coordination

Applications built on `MyGo-Network` combine up to three transport channels under one dialer without creating duplicate overlay meshes or maintaining hardcoded sibling app port tables:

1. **Optional App Network Assistant (`bridge`)**. The v1 protocol uses authenticated desktop sockets or Android Binder socket pairs. It exposes no secrets or administrative operations. `Manager` shares one topology watch across foreground use and active sessions. After the idle grace period it drops the watch and peer list. `BackgroundSuspend` releases all managed connections. With a registered service, `BackgroundPassiveInbound` keeps registration, watches capabilities when supported and accepts negotiated TCP streams without an idle wake lease.
2. **Deduplicated standalone EasyTier & unified peer discovery (`arbitrator`, `netkey`, `peerdisc`, `endpoints`, `etcores`)**: Peer-to-peer apps bind conflict-free OS-allocated TCP ports via `endpoints.ListenDynamicTCP` (preferring an optional legacy or saved port and falling back to `:0`), publish the actual dynamic port in `bridge.ServiceRegistration`, compact 32-byte Channel 2 hostnames via `peerdisc.FormatMeshHostname` (`<svc>-<16hex>-<4hexport>`), and Channel 3 LAN mDNS via `Engine.SetLocalAdvertisement`, and use `peerdisc.Engine` to unify Channel 1, Channel 2, and Channel 3 (`ChannelLAN`) peer discovery (`Snapshot.Peers` + `Snapshot.ByNetwork`) and on-demand `NodeID` resolution (`ResolveNodeID` running parallel `<450ms` `landisc` LAN queries alongside `ResolveQuery{Refresh: true}` and bounded cached probing, zero background tickers). `arbitrator.Arbitrator` compares `netkey.EasyTierKey(name, secret).PublicID()` against `bridge.Status.Networks` (integrated via `Arbitrator.ManagerHook`), returning `DelegatedToHub` for a connected match that meets inbound requirements with legacy broadcast disabled and promoting back to `RunStandalone` after a 3-second disconnect debounce. On desktop, `etcores` downloads and SHA-256-verifies pinned official EasyTier archives (`v2.7.2`) strictly on demand into a shared per-user cache (`etcores.SharedDir()`).
3. **Direct and LAN discovery**. `landisc` advertises `_mygo._tcp.local.` on eligible links over IPv4 and IPv6. Concurrent queries share a bounded window. `netaddr.DetectLocalEndpoints` reads a cached interface view and the supplied status. A missing status never opens a bridge. Interface changes invalidate the view. Peer churn and port changes only change the projection. Use `ProbeLocalEndpoints` for explicit diagnostics and `RecoverBridgeNames` for legacy bare zones. Never infer a peer identity from a loopback source.

## Three-tier endpoint ranking and overlay-aware dialing

Remote paths are merged by network and address before the 24-path limit applies. Manual addresses take priority. Remaining slots cover the best candidate from each network and then additional ranked paths. Bridge advertisements use the same allocation policy with 16 slots. An active scoped address that falls outside the limit cannot become an unscoped fallback.

- **Tiered selection (`endpoints`)**: Ranks peer candidates across `TierLocalManual` (Tier 1, local user override), `TierPeerManual` (Tier 2, peer-published WAN/DDNS endpoint), and `TierAuto` (Tier 3, App Network Assistant overlay IPs/scoped domains, standalone mesh IPs, verified LAN/mDNS). `ProbeParallel` races candidates concurrently with a `1500 ms` cross-tier grace window and a `150 ms` intra-tier grace window so lower-latency higher-priority paths win deterministically without stalling on dead addresses.
- **Direct TCP and UDP**. `DialContext` and `DialUDP` apply the same DNS policy to user-entered and discovered names. Bare overlay zones are invalid destinations. For overlay hosts, use `HubDNSAddr` when available. Otherwise `*.ts.net` and `*.et.net` use their respective MagicDNS resolvers and `*.mygo.internal` fails. A failed or fully filtered answer ends the lookup. Only ordinary names use `SystemLookupIP`. Fake-IP literals are rejected before route selection.
- **Proxied TCP and UDP**. SOCKS5 carries the original name in `CONNECT` or in each RFC 1928 UDP datagram. The proxy resolves it. A zero bound address and port select in-band framing with a big-endian 16-bit length on the upgraded stream. A failed proxy upgrade ends the attempt.

## Cross-cutting rules

- **Connection-bound session cleanup**: Every `service.register` entry, `lease.acquire` standby wake lease, and `listen.accept` waiter in `bridge` is owned by its underlying `net.Conn` and automatically removed on socket `EOF` or Binder `linkToDeath`.
- **Bounded wire and archive inputs**: NDJSON bridge frames, service/metadata counts, SOCKS5 UDP frames (`64 KiB`), and `etcores` archive downloads (`200 MiB`, rejecting symlinks and path traversal) enforce fixed memory and size caps.
- **Active-signer-only Android trust**: `CertAllowlist` validates solely active `apkContentsSigners` (never rotated-away `signingCertificateHistory`) and requires *all* signers on a multi-signed APK to match before granting `MyGoIdentityProvider` or `BridgeService` access.
