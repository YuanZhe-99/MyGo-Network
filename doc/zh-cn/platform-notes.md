# 各平台实现说明

`MyGo-Network` 原生支持 **Windows**、**macOS**、**Linux** 与 **Android**。本文档汇总各操作系统的 `4x4` `NodeID` 指纹采集、`mygo-netbridge/v1` 本地 IPC 鉴权、网卡快照枚举、按需官方 EasyTier 内核缓存机制以及当前已知的平台边界。

## 平台支持总览

| 平台 | 支持架构 | `NodeID` 指纹输入来源 | `mygo-netbridge/v1` 传输与鉴权 | 网卡地址枚举机制 | `etcores` 共享缓存路径 |
|---|---|---|---|---|---|
| **Windows** | x64、ARM64 | `HKLM\...\Cryptography\MachineGuid` + 系统启动卷序列号（`GetVolumeInformationW`） | `AF_UNIX` 套接字 + Win32 DACL 与 `SIO_AF_UNIX_GETPEERPID` 中等及以上完整性校验 | `net.Interfaces()` + 代理/WSL/Hyper-V 过滤 | `%LOCALAPPDATA%\MyGo\cores\<tag>\` |
| **macOS** | Apple silicon（`arm64`）、Intel（`x64`） | `IOPlatformUUID`（`ioreg`）+ `/System/Volumes/Data` 数据卷 UUID（`diskutil`） | `AF_UNIX` 套接字 + 内核 `LOCAL_PEERCRED` UID/GID 校验 | `net.Interfaces()` + `utun`/代理/虚拟机过滤与 `scutil` `.local` 核验 | `~/Library/Application Support/MyGo/cores/<tag>/` |
| **Linux** | x64、ARM64 | `/etc/machine-id`（回退 `/var/lib/dbus/machine-id`） | `AF_UNIX` 套接字 + 内核 `SO_PEERCRED` 与 `SO_PEERGROUPS` 校验 | `net.Interfaces()` + 代理/Docker/Waydroid/`etmdns` 过滤 | `$XDG_DATA_HOME/mygo/cores/<tag>/`（`~/.local/share/mygo/cores/<tag>/`） |
| **Android** | ARM64（Android 10+ / API 29+） | 绑定 `ANDROID_ID` 的 `MyGoIdentityProvider` 最早时间戳胜出共识 | Binder `BridgeService` + `Os.socketpair(AF_UNIX, SOCK_STREAM)` + 当前有效签名 SHA-256 白名单 | `ConnectivityManager` 链路快照（`androidbridge.ToInterfaceSnapshots`） | 不适用（Android 应用在 APK `jniLibs` 中打包 `libeasytier_ffi.so`） |

## Windows

- **用户态与系统服务统一的 `NodeID`**：`nodeid.LocalNodeID` 以 `KEY_WOW64_64KEY` 读取注册表 `HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid`，并拼接 Windows 系统启动盘的 32 位十六进制卷序列号（`GetSystemWindowsDirectoryW` → `GetVolumeInformationW`）。普通桌面进程与 `LocalSystem` 服务计算出的 `NodeID` 完全一致，而克隆到新分区上的系统镜像会自动生成不同标识。
- **本地 IPC 鉴权安全**：`bridge.SystemSocketPath`（`%ProgramData%\EasyTier MyGo\run\bridge.sock`）与 `bridge.UserSocketPath`（`%LOCALAPPDATA%\EasyTier MyGo\run\bridge.sock`）均基于 `MyGo-Helper/localipc` 保护的 `AF_UNIX` 套接字。特权助手监听器允许非沙盒的中等及以上完整性级别本地令牌连接（`DefaultHelperPermissions`），自动拒绝低完整性、受限令牌及 AppContainer 进程。
- **原子内核缓存**：`etcores` 在 `%LOCALAPPDATA%\MyGo\cores` 下使用临时目录解压官方 `.zip` 包，核验 SHA-256 摘要与必需二进制（`easytier-core.exe`、`easytier-cli.exe`）后原子重命名就位。

## macOS

- **系统升级不跳变的 `NodeID`**：`nodeid.LocalNodeID` 组合硬件 `IOPlatformUUID` 与 `/System/Volumes/Data` APFS 数据卷 UUID。常规 macOS OTA 更新保持两者不变，仅在抹盘重装或迁移至不同硬件时生成新 `NodeID`。
- **Unix 套接字路径长度与凭据核验**：`bridge` 通过内核 `LOCAL_PEERCRED`（`MyGo-Helper/localipc`）核验本地调用方。Darwin 内核限制 `AF_UNIX` `sun_path` 最大长度为 103 字节，默认系统与用户路径均远低于该上限，自定义测试路径亦应使用短临时目录。

## Linux

- **机器标识与纯静态编译**：`nodeid.LocalNodeID` 直接读取 `/etc/machine-id`（缺失时回退 `/var/lib/dbus/machine-id`），支持 `CGO_ENABLED=0` 纯静态编译。
- **套接字目录权限边界**：用户态套接字（`$XDG_RUNTIME_DIR/easytier-mygo/bridge.sock` 或状态目录回退路径）强制校验 `0700` 父目录权限；系统级助手（`/run/easytier-mygo/bridge.sock`）使用 root 持有的 `0755` 父目录配合 `SO_PEERCRED` / `SO_PEERGROUPS` 内核对端鉴权。

## Android

- **去中心化跨 APK `NodeID` 共识**：针对 Android 8.0+ 按签名密钥隔离 `Settings.Secure.ANDROID_ID` 的机制，Android 消费端在自有原生插件中合入 `androidbridge/android/*.kt` 参考模板（`MyGoIdentityProvider`，`${applicationId}.mygo.netid`，声明 `com.yuanzhe.mygo.action.IDENTITY_PROVIDER`）。同系列应用同时使用 `PackageManager.queryIntentContentProviders` 与扫描 `*.mygo.netid` 权威名的 `PackageManager.getInstalledPackages(GET_PROVIDERS)` 双重发现彼此（兼容定制 OEM ROM），严格校验对端**全部**当前有效签名（`apkContentsSigners`，绝不采信已轮换的旧证书历史 `signingCertificateHistory`）均在预置 `CertAllowlist`（`DEFAULT_OFFICIAL_SHA256`）内，并执行双向最早时间戳胜出收敛（附带 `caller_node_id` / `caller_created_at_ms` 参数与 5 分钟未来时钟偏移上限，本地 `NodeID` 变更时触发 `onConverged` 回调），绑定各自应用的 `self_android_id` 落盘至 `<filesDir>/mygo_node_id.json`。`MyGoIdentityConsensus.resolve(context, force = false)` 在内存中缓存收敛记录并施加 10 分钟冷却期（`MIN_RECONCILE_INTERVAL_MS`），避免 Binder 调用与 Activity 切换反复扫描 `PackageManager` 与 `ContentResolver`。
- **无端口生命周期感知 Binder 桥接**：`MyGoBridgeClient` 与 `MyGoBridgeBinder` 拦截单向 `FLAG_ONEWAY`（`reply == null`）异常调用，串行化重绑并清理失效 `ServiceConnection`，提供不触发 `BIND_AUTO_CREATE` 的缓存式 `isHubInstalled` 快速检测，并通过 `Os.socketpair(AF_UNIX, SOCK_STREAM)` 与 `net.FileConn` 建立纯内存流通道。在通过 `attachLifecycle(app)` 接入且 `keepAliveInBackground = false` 时，退至后台满 15 秒（`DEFAULT_IDLE_UNBIND_DELAY_MS`）即自动调用 `close()`（`unbindService`），空闲挂起期间默认拒绝后台唤醒绑定（除非显式传入 `allowBackgroundWake = true`），从而让 `Easytier-MyGo` 顺利进入 `StateStandby` 并允许 Android 12+ 缓存应用冻结器以 0% CPU 冻结闲置应用。全程不在手机上开启任何 `127.0.0.1` TCP 或 UDP 端口；在无系统 VPN 用户态协同模式（`DataplaneAndroidUserspace`）下，SOCKS5 `UDP ASSOCIATE` 直接在劫持的 `socketpair` 流内传输带长度前缀的 RFC 1928 数据报。
- **Android 11+ 网卡快照与蜂窝 CGNAT 剔除**：`MyGoNetworkSnapshot` 通过 `ConnectivityManager.getAllNetworks()` 与 `getLinkProperties()` 向 `netaddr.RegisterInterfaceProvider` 提供网卡信息以绕过 `NETLINK_ROUTE` 封锁，并显式标记 `TRANSPORT_CELLULAR` 及蜂窝网卡前缀（`rmnet`、`v4-rmnet`、`ccmni`、`pdp_ip`、`clat`、`wwan`），防止移动运营商 CGNAT（`100.64.0.0/10`）误触发虚拟网提示或向公网发出 `100.100.100.100:53` MagicDNS 查询。

## 自动化测试与验证覆盖

GitHub Actions 持续集成（`.github/workflows/ci.yml`）在每次推送与打标签时均在 `ubuntu-latest`、`macos-latest` 与 `windows-latest` 三端运行：
- `gofmt -l .`、`go mod tidy -diff`、`go vet ./...` 与 `go run ./tools/checkdocs` 双语结构检查；
- Linux、macOS 与 Windows 全量 `-race` 竞态检测单元测试，以及 `CGO_ENABLED=0 go test ./...` 纯静态测试；
- `GOOS=android GOARCH=arm64`（`CGO_ENABLED=0`）交叉编译静态检查，以及零 GUI 依赖图校验（拒绝引入 `egoist/mygo` 与 `MyGo-UI`）。

## 已知限制

- **`etcores` 仅面向桌面端官方归档**：上游 EasyTier 桌面 `.zip` 发布包不含预编译的 Android 动态库，因此 `etcores` 仅支持 `windows`、`darwin` 与 `linux`（`amd64` 与 `arm64`）；Android 对等应用在构建期直接内置 `libeasytier_ffi.so`。
- **Unix `sun_path` 路径长度上限**：操作系统限制 `AF_UNIX` 套接字路径长度为 104–108 字节；在深层嵌套临时目录中传入自定义 `ListenOptions.Path` 时应使用短路径（如 `os.MkdirTemp("", "mgb")`）。
- **Windows ARM64 本机 `-race` 支持限制**：Go 官方竞态检测器（`-race`）目前暂不支持在原生 `windows/arm64` 宿主机直接运行，竞态测试需在 `linux/amd64`、`linux/arm64`、`darwin/arm64` 或 `windows/amd64` 环境（CI 每次均强制执行）下运行。
