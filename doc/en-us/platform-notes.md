# Platform notes

## Windows

- `nodeid.LocalNodeID` combines `HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid` with the system boot volume serial number (`GetVolumeInformationW`), producing an identical `4x4` `NodeID` in unprivileged desktop apps and `LocalSystem` services while separating cloned disk images.
- `bridge.SystemSocketPath` and `bridge.UserSocketPath` use `AF_UNIX` sockets protected by `MyGo-Helper/localipc` Win32 DACLs and token integrity checks (`SIO_AF_UNIX_GETPEERPID`).
- `etcores` stores verified `easytier-core.exe` and `easytier-cli.exe` archives under `%LOCALAPPDATA%\MyGo\cores\<tag>\` using atomic renames.

## macOS

- `nodeid.LocalNodeID` combines `IOPlatformUUID` with the APFS `/System/Volumes/Data` volume UUID so OS upgrades preserve the `NodeID` while full disk erases generate a fresh ID.
- `bridge` authenticates local Unix-socket peers via kernel `LOCAL_PEERCRED`.
- `etcores` caches verified binaries under `~/Library/Application Support/MyGo/cores/<tag>/`.

## Linux

- `nodeid.LocalNodeID` reads `/etc/machine-id` (with fallback to `/var/lib/dbus/machine-id`).
- `bridge` verifies local peers via kernel `SO_PEERCRED` and `SO_PEERGROUPS` (`MyGo-Helper/localipc`).
- `etcores` caches verified binaries under `$XDG_DATA_HOME/mygo/cores/<tag>/` (or `~/.local/share/mygo/cores/<tag>/`).

## Android

- `androidbridge` resolves `NodeID` across official MyGo sibling APKs via `MyGoIdentityProvider` (`${applicationId}.mygo.netid`) using `PackageManager.GET_SIGNING_CERTIFICATES` SHA-256 allowlist verification and `Earliest-Timestamp Wins` consensus bound to `self_android_id` (excluding `<filesDir>/mygo_node_id.json` from cloud backup).
- `BridgeService` exchanges `Os.socketpair(AF_UNIX, SOCK_STREAM)` descriptors over Android Binder (`net.FileConn`), supporting both `VpnService` `tun0` (`android_vpn`) and non-VPN userspace SOCKS5 TCP/UDP + inbound stream forwarding (`android_userspace`) with zero localhost TCP ports.
- `ConnectivityManager` link snapshots feed `netaddr.RegisterInterfaceProvider` on Android 11+ (`targetSdk 36`) where direct `NETLINK_ROUTE` interface enumeration is restricted.
