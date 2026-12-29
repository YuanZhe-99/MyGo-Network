# 各平台实现说明

`MyGo-Network` 原生支持 **Windows**、**macOS**、**Linux** 与 **Android**。本文档汇总各操作系统的 `4x4` `NodeID` 指纹采集、`mygo-netbridge/v1` 本地 IPC 鉴权、网卡快照枚举、按需官方 EasyTier 内核缓存机制以及当前已知的平台边界。

## 平台支持总览

| 平台 | 支持架构 | `NodeID` 指纹输入来源 | `mygo-netbridge/v1` 传输与鉴权 | 网卡地址枚举机制 | `etcores` 共享缓存路径 |
|---|---|---|---|---|---|
| **Windows** | x64、ARM64 | `HKLM\...\Cryptography\MachineGuid` + 系统启动卷序列号（`GetVolumeInformationW`） | `AF_UNIX` 套接字 + Win32 DACL 与 `SIO_AF_UNIX_GETPEERPID` 中等及以上完整性校验 | `net.Interfaces()` + 代理/WSL/Hyper-V 过滤 | `%LOCALAPPDATA%\MyGo\cores\.etcores-<tag>\<os>-<arch>\` |
| **macOS** | Apple silicon（`arm64`）、Intel（`x64`） | `IOPlatformUUID`（`ioreg`）+ `/System/Volumes/Data` 数据卷 UUID（`diskutil`） | `AF_UNIX` 套接字 + 内核 `LOCAL_PEERCRED` UID/GID 校验 | `net.Interfaces()` + `utun`/代理/虚拟机过滤与可选的 `scutil` 诊断 | `~/Library/Application Support/MyGo/cores/.etcores-<tag>/<os>-<arch>/` |
| **Linux** | x64、ARM64 | `/etc/machine-id`（回退 `/var/lib/dbus/machine-id`） | `AF_UNIX` 套接字 + 内核 `SO_PEERCRED` 与 `SO_PEERGROUPS` 校验 | `net.Interfaces()` + 代理/Docker/Waydroid/`etmdns` 过滤 | `$XDG_DATA_HOME/mygo/cores/.etcores-<tag>/<os>-<arch>/`（`~/.local/share/mygo/cores/.etcores-<tag>/<os>-<arch>/`） |
| **Android** | ARM64（Android 10+ / API 29+） | 绑定 `ANDROID_ID` 的 `MyGoIdentityProvider` 最早时间戳胜出共识 | Binder `BridgeService` + `Os.socketpair(AF_UNIX, SOCK_STREAM)` + 当前有效签名 SHA-256 白名单 | `ConnectivityManager` 链路快照（`androidbridge.ToInterfaceSnapshots`） | 不适用（Android 应用在 APK `jniLibs` 中打包 `libeasytier_ffi.so`） |

## Windows

- **用户态与系统服务统一的 `NodeID`**：`nodeid.LocalNodeID` 以 `KEY_WOW64_64KEY` 读取注册表 `HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid`，并拼接 Windows 系统启动盘的 32 位十六进制卷序列号（`GetSystemWindowsDirectoryW` → `GetVolumeInformationW`）。普通桌面进程与 `LocalSystem` 服务计算出的 `NodeID` 完全一致，而克隆到新分区上的系统镜像会自动生成不同标识。
- **本地 IPC 鉴权安全**：`bridge.SystemSocketPath`（`%ProgramData%\EasyTier MyGo\run\bridge.sock`）与 `bridge.UserSocketPath`（`%LOCALAPPDATA%\EasyTier MyGo\run\bridge.sock`）均基于 `MyGo-Helper/localipc` 保护的 `AF_UNIX` 套接字。特权助手监听器允许非沙盒的中等及以上完整性级别本地令牌连接（`DefaultHelperPermissions`），自动拒绝低完整性、受限令牌及 AppContainer 进程。
- **有界系统 DNS 查询**：`netaddr.LookupSystemIP` 最多并发执行三个系统查询。取消等待或清除缓存后，已占用的槽位会保留到底层调用返回。Windows 回归测试用内核事件阻塞原生线程、测量线程 CPU 时间，再通过系统解析 `localhost` 验证恢复；该测试不修改 DNS 配置，也不测量外部服务器响应时间。
- **原子内核缓存**：`etcores` 在 `%LOCALAPPDATA%\MyGo\cores` 下使用临时目录解压官方 `.zip` 包，核验 SHA-256 摘要与必需二进制（`easytier-core.exe`、`easytier-cli.exe`）后原子重命名就位。

## macOS

- **系统升级不跳变的 `NodeID`**：`nodeid.LocalNodeID` 组合硬件 `IOPlatformUUID` 与 `/System/Volumes/Data` APFS 数据卷 UUID。常规 macOS OTA 更新保持两者不变，仅在抹盘重装或迁移至不同硬件时生成新 `NodeID`。
- **Unix 套接字路径长度与凭据核验**：`bridge` 通过内核 `LOCAL_PEERCRED`（`MyGo-Helper/localipc`）核验本地调用方。Darwin 内核限制 `AF_UNIX` `sun_path` 最大长度为 103 字节，默认系统与用户路径均远低于该上限，自定义测试路径亦应使用短临时目录。

## Linux

- **机器标识与纯静态编译**：`nodeid.LocalNodeID` 直接读取 `/etc/machine-id`（缺失时回退 `/var/lib/dbus/machine-id`），支持 `CGO_ENABLED=0` 纯静态编译。
- **套接字目录权限边界**：用户态套接字（`$XDG_RUNTIME_DIR/easytier-mygo/bridge.sock` 或状态目录回退路径）强制校验 `0700` 父目录权限；系统级助手（`/run/easytier-mygo/bridge.sock`）使用 root 持有的 `0755` 父目录配合 `SO_PEERCRED` / `SO_PEERGROUPS` 内核对端鉴权。

## Android

- **去中心化跨 APK `NodeID` 共识**：针对 Android 8.0+ 按签名密钥隔离 `Settings.Secure.ANDROID_ID` 的机制，Android 消费端在自有原生插件中合入 `androidbridge/android/*.kt` 参考模板（`MyGoIdentityProvider`，`${applicationId}.mygo.netid`，声明 `com.yuanzhe.mygo.action.IDENTITY_PROVIDER`）。同系列应用同时使用 `PackageManager.queryIntentContentProviders` 与扫描 `*.mygo.netid` 权威名的 `PackageManager.getInstalledPackages(GET_PROVIDERS)` 双重发现彼此（兼容定制 OEM ROM），严格校验对端**全部**当前有效签名（`apkContentsSigners`，绝不采信已轮换的旧证书历史 `signingCertificateHistory`）均在预置 `CertAllowlist`（`DEFAULT_OFFICIAL_SHA256`）内，并执行双向最早时间戳胜出收敛（附带 `caller_node_id` / `caller_created_at_ms` 参数与 5 分钟未来时钟偏移上限，本地 `NodeID` 变更时触发 `onConverged` 回调），绑定各自应用的 `self_android_id` 落盘至 `<filesDir>/mygo_node_id.json`。`MyGoIdentityConsensus.resolve(context, force = false)` 在内存中缓存收敛记录并施加 10 分钟冷却期（`MIN_RECONCILE_INTERVAL_MS`），避免 Binder 调用与 Activity 切换反复扫描 `PackageManager` 与 `ContentResolver`。
- **Binder 传输**。`MyGoBridgeBinder` 在分配描述符前拒绝单向请求。`MyGoBridgeClient` 串行处理绑定，限制待处理任务数量。调用超时后无法再取走迟到的描述符。已交付的描述符由接收方关闭。无端口 SOCKS5 UDP 复用升级后的套接字对。
- **初始可见性**。`attachLifecycle` 默认使用 `initiallyForeground = false`。仅在挂载时已有启动的 Activity 才设为真。回调报告后续状态变化。传入 `onForegroundChanged` 时，`autoIdleUnbind` 默认为假，由 Go 管理挂起与最终清理。未传入回调时，即使初始隐藏，Kotlin 也会安排空闲解绑（默认 15 秒，后台保活关闭）。挂起后可通过进入前台、调用 `wake()` 或显式指定 `allowBackgroundWake` 恢复绑定。
- **Android 11+ 网卡快照与蜂窝 CGNAT 剔除**：`MyGoNetworkSnapshot` 通过 `ConnectivityManager.getAllNetworks()` 与 `getLinkProperties()` 向 `netaddr.RegisterInterfaceProvider` 提供网卡信息以绕过 `NETLINK_ROUTE` 封锁，并显式标记 `TRANSPORT_CELLULAR` 及蜂窝网卡前缀（`rmnet`、`v4-rmnet`、`ccmni`、`pdp_ip`、`clat`、`wwan`），防止移动运营商 CGNAT（`100.64.0.0/10`）误触发虚拟网提示或向公网发出 `100.100.100.100:53` MagicDNS 查询。

## 自动化测试与验证覆盖

- **桌面原生矩阵（`.github/workflows/ci.yml` 的 `Test` 任务）**：以 `GOWORK=off` 在 `ubuntu-latest`、`windows-latest` 与 `macos-latest` 上运行 `gofmt -l .`、`go mod tidy -diff`、`go mod verify`、`go vet ./...`、启用与不启用 `-race` 的完整单元测试、`CGO_ENABLED=0` 测试、`go run ./tools/checkdocs`，以及拒绝 `github.com/egoist/mygo`、`github.com/YuanZhe-99/MyGo-UI` 与图形界面库的 `go list -deps ./...` 过滤检查。
- **Android Binder 仪器测试（`android-instrumentation` 任务）**：在 `ubuntu-24.04` 上启动 API 35 `google_apis` x86_64 模拟器，同时由 Gradle 基于生产 Kotlin 模板构建调试与测试 APK，运行 `dev.mygo.BridgeRegressionTest`，要求每个声明的 `@Test` 均通过且无跳过、失败或错误。
- **仅文档改动**：`Changes` 任务运行 `go run ./tools/checkdocs` 并跳过平台任务，`Result` 任务核对分类结果。
- **原生 macOS 与 Linux 宿主 Darwin 辅助检查（`.github/workflows/macos-under-linux.yml`）**：原生 `macos-latest` CI 实测真实 Darwin 接口。辅助 Linux 工作流以 `CGO_ENABLED=0` 为 `GOOS=darwin`（`arm64`、`amd64`）交叉编译全部代码包，链接 `./netaddr` 测试二进制，并使用已发布的最高 `owngoal-dev/xcodebuild-linux-action-arm64` 稳定版（排除草稿、预览与工具链标签）核验 Mach-O 架构。托管运行不使用 Apple SDK、客体系统或签名密钥；可选的客体冒烟测试（`TestClassifyInterfacesFiltering`）仅在经授权的一次性 Linux ARM64 实验节点上运行。详见 [development.md](development.md)。
- **本地交叉编译门禁**：`CGO_ENABLED=0` 下针对 `GOOS=android GOARCH=arm64`、`GOOS=linux GOARCH=amd64` 与 `GOOS=darwin GOARCH=arm64` 的 `go vet ./...` 属于文档规定的本地验证门禁。

## 已知限制

- **`etcores` 仅面向桌面端官方归档**：上游 EasyTier 桌面 `.zip` 发布包不含预编译的 Android 动态库，因此 `etcores` 仅支持 `windows`、`darwin` 与 `linux`（`amd64` 与 `arm64`）；Android 对等应用在构建期直接内置 `libeasytier_ffi.so`。
- **Unix `sun_path` 路径长度上限**：操作系统限制 `AF_UNIX` 套接字路径长度为 104–108 字节；在深层嵌套临时目录中传入自定义 `ListenOptions.Path` 时应使用短路径（如 `os.MkdirTemp("", "mgb")`）。
- **Windows ARM64 本机 `-race` 支持限制**：Go 官方竞态检测器（`-race`）目前暂不支持在原生 `windows/arm64` 宿主机直接运行，竞态测试需在 `linux/amd64`、`linux/arm64`、`darwin/arm64` 或 `windows/amd64` 环境（CI 每次均强制执行）下运行。
