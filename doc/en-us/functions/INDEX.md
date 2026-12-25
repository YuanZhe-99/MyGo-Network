# Package index

Strictly one row per package: its responsibility and primary entry declarations.

| Package | Purpose |
|---|---|
| `tools/checkdocs` | Verify file parity, heading levels, table row counts, and byte-identical fenced code blocks across `doc/en-us` and `doc/zh-cn` · `main`, `read` |
| `nodeid` | Deterministic 64-bit `4x4` `NodeID` derivation, formatting, Android provider hook, and unified connection target classification · `NodeID`, `NodeID.Format`, `Parse`, `FormatHex`, `Derive`, `LocalNodeID`, `RegisterAndroidProvider`, `Target`, `ParseTarget` |
| `netkey` | Network membership key derivation (`mygo-same-net`) and non-reversible public identifier for duplicate-network arbitration · `NetKey`, `NetKey.PublicID`, `EasyTierKey`, `TailscaleKey` |
| `bridge` | `mygo-netbridge/v1` App Network Assistant NDJSON IPC client, peer-credential-checked server, SOCKS5 stream hijack, wake leases, and inbound virtual stream forwarding · `Protocol`, `Dataplane`, `Status`, `PeerRecord`, `ResolveQuery`, `ServiceRegistration`, `Handler`, `Listen`, `NewServer`, `Server.ServeConn`, `Client`, `NewDefaultClient`, `RegisterPlatformDialer` |
| `netaddr` | Proxy TUN, cellular CGNAT, `198.18.0.0/15` Fake-IP, virtual bridge, and Fusion sentinel exclusion, direct MagicDNS queries, and endpoint sanitization · `InterfaceSnapshot`, `AdvertisedEndpoint`, `Endpoint`, `IsFakeIP`, `IsCellularInterfaceName`, `IsEasyTierSentinelIP`, `IsInvalidProxyOrReservedIP`, `ClassifyInterfaces`, `DetectLocalEndpoints`, `MergeBridgeStatus`, `LookupPTRAt`, `LookupHostAt`, `EnrichEndpointsByLocalPTR`, `FilterRemoteEndpoints`, `RegisterInterfaceProvider` |
| `endpoints` | Three-tier endpoint ranking (`TierLocalManual`, `TierPeerManual`, `TierAuto`) and concurrent grace-window RTT probing · `Candidate`, `PeerEndpoints`, `PeerEndpoints.Ranked`, `ProbeOptions`, `ProbeOutcome`, `ProbeParallel` |
| `dialer` | Overlay-aware TCP and UDP dialer with Fake-IP blocking, direct MagicDNS fallback, and transparent SOCKS5 `CONNECT` + stream/UDP `UDP ASSOCIATE` · `Config`, `Dialer`, `New`, `Dialer.DialContext`, `Dialer.DialUDP`, `ProxyConnOpener`, `SOCKS5UDPConn`, `DialSOCKS5TCP`, `DialSOCKS5UDP` |
| `arbitrator` | Debounced deduplication between standalone app EasyTier instances and an active EasyTier MyGo App Network Assistant · `Arbitrator`, `New`, `Arbitrator.Evaluate`, `NetworkConfig`, `Decision`, `Evaluation`, `DefaultDisconnectDebounce` |
| `etcores` | On-demand official EasyTier `v2.7.2` archive downloader, SHA-256 verifier, and shared per-user core cache · `PinnedTag`, `Asset`, `InstalledCore`, `Options`, `SharedDir`, `PinnedAsset`, `Installed`, `FindInstalled`, `EnsureInstalled`, `Install`, `Remove` |
| `androidbridge` | Official MyGo multi-certificate SHA-256 allowlist, `MyGoIdentityProvider` `Earliest-Timestamp Wins` consensus, `BridgeService` Binder `Os.socketpair` bridge, and `ConnectivityManager` link snapshots · `IdentityProviderAction`, `CertAllowlist`, `NewCertAllowlist`, `IdentityRecord`, `ResolveIdentity`, `ConnFromFD`, `LinkSnapshot`, `ToInterfaceSnapshots`, `NativeProvider`, `RegisterNativeProvider` |
