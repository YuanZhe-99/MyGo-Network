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
| `bridge` | Versioned newline-delimited JSON protocol (`mygo-netbridge/v1`), peer-credential-verified `AF_UNIX` server (`MyGo-Helper/localipc`), pre-authenticated `ServeConn` entry point for Android `Os.socketpair` FDs, session-scoped service & wake-lease tracking, and stream-hijacked SOCKS5 / inbound forwarding. |
| `netaddr` | Cross-platform network interface classification, proxy TUN / cellular CGNAT / `198.18.0.0/15` Fake-IP / VM bridge / Fusion sentinel filtering, direct MagicDNS & Hub DNS `A`/`AAAA`/`PTR` queries, and loopback-safe remote endpoint sanitization. |
| `endpoints` | Three-tier endpoint ranking (`TierLocalManual` > `TierPeerManual` > `TierAuto`), active-endpoint affinity, and parallel grace-window RTT probing (`ProbeParallel`). |
| `dialer` | Overlay-aware TCP (`DialContext`) and UDP (`DialUDP`) dialer blocking `198.18.0.0/15` Fake-IPs, falling back to direct MagicDNS/Hub DNS resolution, and tunneling transparently over standard or portless stream-framed SOCKS5 (`CONNECT` and `UDP ASSOCIATE`). |
| `arbitrator` | Stateful per-network deduplication comparing app-configured EasyTier networks against live `bridge.Status` `PublicNetID`s with a 3-second hub-disconnect debounce and optional legacy host-broadcast preservation. |
| `etcores` | On-demand official EasyTier desktop archive downloader (`PinnedTag = "v2.7.2"`), SHA-256 checksum verifier, bounded ZIP extractor, and atomic shared per-user binary cache (`MyGo-Helper/fsutil`). |
| `androidbridge` | Multi-certificate SHA-256 active-signer allowlist (`CertAllowlist`), `Earliest-Timestamp Wins` cross-APK `NodeID` consensus (`MyGoIdentityProvider`), `BridgeService` Binder `Os.socketpair` transport, and Android 11+ `ConnectivityManager` link snapshots. |
| `tools/checkdocs` | CI and local verifier enforcing identical file lists, heading levels, table row counts, and byte-identical fenced code blocks across `doc/en-us` and `doc/zh-cn`. |

## Identity and key separation

`MyGo-Network` enforces a strict two-layer separation between deterministic device addressing and cryptographic authentication:

- **Deterministic `4x4` `NodeID` (`nodeid`)**: A 64-bit (`8`-byte / `16`-lowercase-hex) identifier formatted in four groups of four hex digits (`e4a9 1c08 7b3d 2f10`) and derived via `HMAC-SHA256("mygo/node-id/v1", platform || "\x00" || canonical_os_fingerprint)[:8]`:
  - **Windows**: `lower(trim(HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid)) + "\x00" + lower(systemBootVolumeSerialHex)` (falling back to `MachineGuid` only if the system volume query is unavailable). Produces the exact same `NodeID` in unprivileged user processes and `LocalSystem` services while distinguishing cloned OS images formatted onto different boot volumes.
  - **Linux (`!android`)**: `lower(trim(/etc/machine-id))` (falling back to `/var/lib/dbus/machine-id`).
  - **macOS**: `lower(trim(IOPlatformUUID)) + "\x00" + lower(trim(dataVolumeUUID))` from `/System/Volumes/Data` (falling back to `IOPlatformUUID`).
  - **Android**: Resolved through `androidbridge` (`MyGoIdentityProvider`, `${applicationId}.mygo.netid`, using dual sibling discovery via `com.yuanzhe.mygo.action.IDENTITY_PROVIDER` intent resolution plus `PackageManager.GET_PROVIDERS` scanning for `*.mygo.netid` authorities) using bidirectional **Earliest-Timestamp Wins** consensus (with a 5-minute future clock-skew guard and optional `onConverged` listener) across installed official MyGo sibling APKs where all active `apkContentsSigners` match the pre-populated SHA-256 certificate allowlist, persisted in `<filesDir>/mygo_node_id.json` bound to each app's own `self_android_id` so cross-device backup restores invalidate automatically.
- **Cryptographic authentication keys remain random**: Consuming applications never derive private keys from `NodeID` or OS hardware identifiers. Each application authenticates peers with its own CSPRNG key material (`Ed25519` + `ML-DSA-65`, TLS 1.3 pinned certificates, ECDSA keystore keys, or `Easytier-MyGo`'s `<state>/computer.json` `Ed25519` challenge-response key). Knowing a machine's `MachineGuid` or `NodeID` never grants traffic-hijacking or impersonation capability.

## Three-channel transport coordination

Applications built on `MyGo-Network` combine up to three transport channels under one dialer without creating duplicate overlay meshes:

1. **Optional App Network Assistant (`bridge`)**: Speaks `mygo-netbridge/v1` (newline-delimited JSON plus stream-hijacked SOCKS5/forwarding channels) to an installed `Easytier-MyGo` instance over `bridge.sock` on desktop (secured via `MyGo-Helper/localipc` for the active desktop user in both user-daemon and privileged-helper modes) or `BridgeService` Binder `Os.socketpair` descriptors on Android. The bridge exposes zero secrets (`network_secret`, raw TOML configs, `tailscaled.state`, private keys, and raw `NetKey` HMAC bytes never cross the socket) and grants no administrative mutation over routes, DNS, certificates, or exit nodes.
2. **Deduplicated standalone EasyTier (`arbitrator`, `netkey`, `etcores`)**: Peer-to-peer apps compare `netkey.EasyTierKey(name, secret).PublicID()` (a non-reversible 32-hex digest under `"mygo-netkey-pub\x00"`) against `bridge.Status.Networks`. When the App Network Assistant already runs that network, `arbitrator.Arbitrator` returns `DelegatedToHub` so the app suspends its embedded `no_tun` engine; if the assistant disconnects, a 3-second debounce (`DefaultDisconnectDebounce`) smoothly promotes the app back to `RunStandalone`. On desktop, `etcores` downloads and SHA-256-verifies pinned official EasyTier archives (`v2.7.2`) strictly on demand into a shared per-user cache (`etcores.SharedDir()`).
3. **Proxy-clean direct discovery (`netaddr`)**: Filters OS network interfaces (supplied directly on desktop or via `ConnectivityManager` snapshots on Android 11+) to discard proxy TUN adapters (Clash, Mihomo, Sing-box, Surge, Hiddify, V2Ray, Xray, Karing, FlClash, tiny `/30`–`/32` and `172.19.0.0/16` `/28+` tunnels), mobile cellular carrier CGNAT adapters (`rmnet`, `ccmni`, `pdp_ip`, `clat`, `wwan`), `198.18.0.0/15` Fake-IPs, link-local addresses (`169.254.0.0/16`, `fe80::/10`), local VM/container bridges and localized Windows Hyper-V/pseudo adapters (Docker, WSL, Hyper-V `vEthernet (` / `vSwitch (`, Sandbox, Multipass, Lima, OrbStack, Colima, Parallels, VMware, VirtualBox, Waydroid, ISATAP, Teredo, 6to4, IP-HTTPS, WAN Miniport, kdnic, Bluetooth), EasyTier MyGo Fusion/DNS sentinel addresses (`100.100.100.1`, `100.100.100.2`, `100.100.100.53`, `100.100.100.100`, `100.100.100.101`, `fd4d:7947:6f00::/48`, `169.254.53.53`, `127.0.0.153`), and bare overlay DNS zone suffixes (`et.net`, `ts.net`, `<tailnet>.ts.net`, `mygo.internal`). Auto-probes `bridge.Status` when omitted in `DetectLocalEndpoints`, enriches real LAN and overlay interfaces via direct queries to `100.100.100.100:53`, `100.100.100.101:53`, EasyTier MyGo unified DNS (`100.100.100.53:53`, `127.0.0.153:53`, `hubStatus.DNSAddr`), and verified `.local` mDNS, and never treats a `127.0.0.1` remote socket source address as proof of same-host identity.

## Three-tier endpoint ranking and overlay-aware dialing

- **Tiered selection (`endpoints`)**: Ranks peer candidates across `TierLocalManual` (Tier 1, local user override), `TierPeerManual` (Tier 2, peer-published WAN/DDNS endpoint), and `TierAuto` (Tier 3, App Network Assistant overlay IPs/scoped domains, standalone mesh IPs, verified LAN/mDNS). `ProbeParallel` races candidates concurrently with a `1500 ms` cross-tier grace window and a `150 ms` intra-tier grace window so lower-latency higher-priority paths win deterministically without stalling on dead addresses.
- **Transparent TCP and UDP dialing (`dialer`)**: Blocks `198.18.0.0/15` Fake-IP resolution poisoning (`ErrFakeIPBlocked`), resolves `*.mygo.internal`, `*.ts.net`, and `*.et.net` directly against Hub DNS or device-local MagicDNS when system DNS is hijacked, and dials overlay destinations either directly over kernel TUN (`tun` / `android_vpn`) or through SOCKS5 `CONNECT` and `UDP ASSOCIATE` (`userspace_socks5` / `android_userspace`). Over portless stream transports (`bridge.proxy.socks5` on Unix sockets or Android `Os.socketpair` FDs), replying `BND.ADDR = 0.0.0.0, BND.PORT = 0` switches `UDP ASSOCIATE` seamlessly to `uint16-be` length-prefixed RFC 1928 UDP frames in-band without opening any `127.0.0.1` TCP or UDP port.

## Cross-cutting rules

- **Connection-bound session cleanup**: Every `service.register` entry, `lease.acquire` standby wake lease, and `listen.accept` waiter in `bridge` is owned by its underlying `net.Conn` and automatically removed on socket `EOF` or Binder `linkToDeath`.
- **Bounded wire and archive inputs**: NDJSON bridge frames, service/metadata counts, SOCKS5 UDP frames (`64 KiB`), and `etcores` archive downloads (`200 MiB`, rejecting symlinks and path traversal) enforce fixed memory and size caps.
- **Active-signer-only Android trust**: `CertAllowlist` validates solely active `apkContentsSigners` (never rotated-away `signingCertificateHistory`) and requires *all* signers on a multi-signed APK to match before granting `MyGoIdentityProvider` or `BridgeService` access.
