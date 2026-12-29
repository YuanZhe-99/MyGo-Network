# Platform notes

`MyGo-Network` supports **Windows**, **macOS**, **Linux**, and **Android**. This document summarizes how each operating system derives deterministic `4x4` `NodeID`s, authenticates local `mygo-netbridge/v1` IPC connections, enumerates network interfaces, caches on-demand EasyTier cores, and handles platform-specific constraints.

## Platform overview

| Platform | Architectures | `NodeID` Fingerprint Input | `mygo-netbridge/v1` Transport & Auth | Interface Discovery | `etcores` Shared Cache |
|---|---|---|---|---|---|
| **Windows** | x64, ARM64 | `HKLM\...\Cryptography\MachineGuid` + boot volume serial (`GetVolumeInformationW`) | `AF_UNIX` socket + Win32 DACL & `SIO_AF_UNIX_GETPEERPID` Medium+ integrity check | `net.Interfaces()` + proxy/WSL/Hyper-V filter | `%LOCALAPPDATA%\MyGo\cores\.etcores-<tag>\<os>-<arch>\` |
| **macOS** | Apple silicon (`arm64`), Intel (`x64`) | `IOPlatformUUID` (`ioreg`) + `/System/Volumes/Data` volume UUID (`diskutil`) | `AF_UNIX` socket + kernel `LOCAL_PEERCRED` UID/GID verification | `net.Interfaces()` + `utun`/proxy/VM filter & optional `scutil` diagnostic | `~/Library/Application Support/MyGo/cores/.etcores-<tag>/<os>-<arch>/` |
| **Linux** | x64, ARM64 | `/etc/machine-id` (fallback `/var/lib/dbus/machine-id`) | `AF_UNIX` socket + kernel `SO_PEERCRED` & `SO_PEERGROUPS` check | `net.Interfaces()` + proxy/Docker/Waydroid/`etmdns` filter | `$XDG_DATA_HOME/mygo/cores/.etcores-<tag>/<os>-<arch>/` (`~/.local/share/mygo/cores/.etcores-<tag>/<os>-<arch>/`) |
| **Android** | ARM64 (Android 10+ / API 29+) | `MyGoIdentityProvider` `Earliest-Timestamp Wins` consensus bound to `ANDROID_ID` | Binder `BridgeService` + `Os.socketpair(AF_UNIX, SOCK_STREAM)` + active-signer SHA-256 allowlist | `ConnectivityManager` link snapshots (`androidbridge.ToInterfaceSnapshots`) | N/A (Android apps bundle `libeasytier_ffi.so` in APK `jniLibs`) |

## Windows

`netaddr.LookupSystemIP` permits three concurrent system lookups. Canceling a waiter or invalidating cached answers leaves each occupied slot reserved until its underlying call returns. The Windows regression uses kernel events to hold native threads, measures thread CPU time, and then checks recovery with a system lookup of `localhost`. It does not change DNS configuration or measure an external server's response time.

- **Unified User & Service `NodeID`**: `nodeid.LocalNodeID` reads `HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid` with `KEY_WOW64_64KEY` and combines it with the 32-bit hexadecimal volume serial number of the Windows boot volume (`GetSystemWindowsDirectoryW` → `GetVolumeInformationW`). Both unprivileged desktop applications and `LocalSystem` services compute the exact same `NodeID`, while cloned disk images formatted onto a new system volume receive distinct IDs.
- **Local IPC security**: `bridge.SystemSocketPath` (`%ProgramData%\EasyTier MyGo\run\bridge.sock`) and `bridge.UserSocketPath` (`%LOCALAPPDATA%\EasyTier MyGo\run\bridge.sock`) use `AF_UNIX` sockets secured via `MyGo-Helper/localipc`. Helper listeners allow non-sandboxed Medium-or-higher integrity local tokens (`DefaultHelperPermissions`) while rejecting Low/Untrusted integrity, Restricted, and AppContainer tokens.
- **Atomic core caching**: `etcores` extracts official `.zip` archives into a temporary directory under `%LOCALAPPDATA%\MyGo\cores`, verifies SHA-256 digests and required executables (`easytier-core.exe`, `easytier-cli.exe`), and commits the version folder atomically.

## macOS

- **Upgrade-safe `NodeID`**: `nodeid.LocalNodeID` combines the hardware `IOPlatformUUID` with the APFS `/System/Volumes/Data` UUID. Standard macOS OTA updates preserve both values, whereas erasing the data volume or restoring onto different hardware produces a new `NodeID`.
- **Unix socket path length & peer checks**: `bridge` authenticates local callers via kernel `LOCAL_PEERCRED` (`MyGo-Helper/localipc`). Custom test or runtime socket paths on macOS must stay within Darwin's 103-byte `sun_path` limit (`/var/run/easytier-mygo/bridge.sock` and `~/Library/Application Support/EasyTier MyGo/run/bridge.sock` stay well below this bound).

## Linux

- **Machine identity & static builds**: `nodeid.LocalNodeID` reads `/etc/machine-id` (falling back to `/var/lib/dbus/machine-id`) with zero CGO dependencies (`CGO_ENABLED=0`).
- **Socket directory permissions**: `bridge.Listen` enforces `0700` parent directory permissions for user-mode sockets (`$XDG_RUNTIME_DIR/easytier-mygo/bridge.sock` or fallback state path) and `0755` root-owned parent directories with `0666` peer-credential-checked sockets for system helpers (`/run/easytier-mygo/bridge.sock`), verified via `SO_PEERCRED` and `SO_PEERGROUPS`.

## Android

- **Decentralized multi-APK `NodeID` consensus**: Because Android 8.0+ scopes `Settings.Secure.ANDROID_ID` per APK signing key, Android consumers embed the `androidbridge/android/*.kt` reference templates (`MyGoIdentityProvider`, `${applicationId}.mygo.netid`, advertising `com.yuanzhe.mygo.action.IDENTITY_PROVIDER`). Sibling apps discover installed providers via both `PackageManager.queryIntentContentProviders` and `PackageManager.getInstalledPackages(GET_PROVIDERS)` scanning `*.mygo.netid` authorities (for OEM ROM compatibility), verify that **all** active `apkContentsSigners` match the pre-populated `CertAllowlist` (`DEFAULT_OFFICIAL_SHA256`, ignoring rotated-away `signingCertificateHistory`), and perform bidirectional `Earliest-Timestamp Wins` convergence (passing `caller_node_id` / `caller_created_at_ms` extras with a 5-minute future clock-skew cap and invoking `onConverged` when the local `NodeID` changes) persisted in `<filesDir>/mygo_node_id.json` bound to each app's own `self_android_id`. `MyGoIdentityConsensus.resolve(context, force = false)` caches the converged record in memory with a 10-minute cooldown (`MIN_RECONCILE_INTERVAL_MS`) so Binder calls and Activity transitions avoid repeated `PackageManager` and `ContentResolver` queries.
- **Binder transport**. `MyGoBridgeBinder` rejects one-way requests before allocating descriptors. `MyGoBridgeClient` serializes binding and bounds pending work. A timed-out caller cannot claim a late descriptor. The recipient closes each delivered descriptor. Portless SOCKS5 UDP uses the upgraded socket pair.
- **Initial visibility**. `attachLifecycle` defaults to `initiallyForeground = false`. Set it to true only when attaching with an already started activity. The callback reports later transitions. With `onForegroundChanged`, `autoIdleUnbind` defaults to false so Go controls suspension and final cleanup. Without a callback, Kotlin schedules idle unbind even on a hidden start (default 15 seconds, background keep-alive off). Once suspended, foreground entry, `wake()` or explicit `allowBackgroundWake` permits binding again.
- **Android 11+ interface & cellular CGNAT handling**: `MyGoNetworkSnapshot` queries `ConnectivityManager.getAllNetworks()` and `getLinkProperties()` to populate `netaddr.RegisterInterfaceProvider` without restricted `NETLINK_ROUTE` sockets, explicitly flagging `TRANSPORT_CELLULAR` and cellular interface prefixes (`rmnet`, `v4-rmnet`, `ccmni`, `pdp_ip`, `clat`, `wwan`) so mobile carrier CGNAT (`100.64.0.0/10`) never triggers false overlay hints or outbound `100.100.100.100:53` MagicDNS queries.

## Verification coverage

GitHub Actions CI (`.github/workflows/ci.yml`) runs on main pushes, pull requests and version tags across `ubuntu-latest`, `macos-latest`, and `windows-latest`:
- `gofmt -l .`, `go mod tidy -diff`, `go vet ./...`, and `go run ./tools/checkdocs`.
- Full unit test suites with `-race` enabled across Linux, macOS, and Windows, plus `CGO_ENABLED=0 go test ./...`.
- Cross-compilation `go vet` checks for `GOOS=android GOARCH=arm64` (`CGO_ENABLED=0`) and zero-GUI dependency graph verification (`go list -deps ./...` rejecting `egoist/mygo` and `MyGo-UI`).

## Known limitations

- **Desktop-only `etcores` downloads**: Upstream EasyTier does not publish prebuilt Android shared libraries in its desktop `.zip` release assets; `etcores` targets `windows`, `darwin`, and `linux` (`amd64` and `arm64`), while Android P2P applications bundle `libeasytier_ffi.so` at build time.
- **Unix `sun_path` length cap**: Operating systems cap `AF_UNIX` socket paths at 104–108 bytes; callers supplying custom `ListenOptions.Path` values in deeply nested temporary directories should use short runtime paths (such as `os.MkdirTemp("", "mgb")`).
- **Windows ARM64 local `-race`**: Go's thread sanitizer (`-race`) does not currently support native `windows/arm64` hosts; run race-detector checks on `linux/amd64`, `linux/arm64`, `darwin/arm64`, or `windows/amd64` (all enforced in CI).
