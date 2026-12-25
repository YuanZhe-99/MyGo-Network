# Version history

## v0.1.0

Initial headless Go module unifying MyGo device identity, App Network Assistant bridging, duplicate-network arbitration, on-demand EasyTier core caching, proxy-clean interface discovery, and 3-tier overlay dialing:
- Deterministic `4x4` `NodeID` (`nodeid`) across Windows (`MachineGuid` + boot volume serial), Linux (`machine-id`), macOS (`IOPlatformUUID` + data volume UUID), and Android (`MyGoIdentityProvider` `Earliest-Timestamp Wins` multi-APK consensus via `androidbridge`), plus single-box `ParseTarget` (`KindNodeID`, `KindLegacyKyokaiID`, `KindAddress`).
- `mygo-netbridge/v1` client and peer-credential-verified server (`bridge`) supporting status, peer discovery, `Resolve`, coalesced `Watch`, `ServiceRegistration`, standby wake leases, stream-hijacked SOCKS5 (`CONNECT` + portless stream-framed `UDP ASSOCIATE`), and Android non-VPN userspace inbound stream forwarding.
- Non-reversible network public IDs (`netkey`), 3-second debounced standalone-vs-assistant deduplication (`arbitrator`), and on-demand SHA-256-verified official EasyTier `v2.7.2` shared caching (`etcores`).
- Proxy TUN, `198.18.0.0/15` Fake-IP, virtual bridge, and EasyTier MyGo Fusion/DNS sentinel exclusion with direct MagicDNS lookup (`netaddr`), 3-tier grace-window RTT racing (`endpoints`), and overlay-aware TCP/UDP dialing (`dialer`).
- Checked Go 1.27.5 and `MyGo-Helper` v0.1.0. The dependency graph excludes UI and application packages.
