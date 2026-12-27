# 版本历史

## 0.4.0（2026-12-27）

- 应用注册服务或申请保活租约时，可以只唤醒指定的网络。组网助手通告 `wake.scoped` 时可使用 `RegisterServiceSessionForNetwork` 或 `AcquireLeaseForNetwork`。请求无效或助手不支持时会返回错误，避免唤醒其他网络。旧客户端沿用原有行为。
- 已核对 Go `1.27.5`、MyGo-Helper `v0.1.2`、`golang.org/x/sys` `v0.51.0` 和 EasyTier `v2.7.2`，版本均未变化。

## 0.3.2（2026-12-26）

- 融合网卡更换本机地址后，端点发现仍会排除该网卡。优先使用 App 组网助手报告的 DNS 服务器，避免继续查询固定的备用地址。
- 已核对 Go `1.27.5`、MyGo-Helper `v0.1.2`、`golang.org/x/sys` `v0.51.0` 和 EasyTier `v2.7.2`，版本均未变化。

## 0.3.1（2026-12-26）

- 远端地址先合并、排序再限制数量。优先保留手动地址，剩余名额尽量覆盖不同网络，包括地址重叠的网络。被裁掉的指定网络路径不会重新变成直连候选。
- 已核对 Go `1.27.5`、MyGo-Helper `v0.1.2`、`golang.org/x/sys` `v0.51.0` 和 EasyTier `v2.7.2`，版本未变。

## 0.3.0（2026-12-26）

- 新增 `orchestrator`，管理网络归属、实例换代、活动流和停机。桥接协议支持逐网路径、指定网络的 SOCKS5 回执、被动能力更新和按端口提供原生回环转交证据。
- 分离被动端点读取、诊断与名称恢复。并发解析共享有界任务，系统调用返回后才释放槽位。发现层处理显式撤回、覆盖网变化和双栈局域网记录。
- 保留完整的 v1 设备标识，拒绝使用不完整的安装指纹。Android 宿主可直接导出 Kotlin 源码。绑定前后复核当前签名与安装归属，请求取消后回收迟到的文件描述符。
- MyGo-Helper 升至 `v0.1.2`。已核对 Go `1.27.5`、`golang.org/x/sys` `v0.51.0` 和 EasyTier `v2.7.2`，版本未变。

## 0.2.1（2026-12-25）

- **零自定义端口局域网 mDNS / DNS-SD 服务发现（`landisc`、`netaddr`）**：新增 `landisc` 包，基于共享 `SO_REUSEADDR` / `SO_REUSEPORT` `224.0.0.251:5353` UDP 套接字实现标准 RFC 6762 / RFC 6763 `_mygo._tcp.local.` 服务发现（在 Windows、macOS、Linux 与 Android 上与多款 MyGo 应用及系统 mDNS 服务和平共存，彻底消除自定义 UDP 广播端口占用）；内置零外部依赖的 DNS 报文编解码器（支持 `PTR`、`SRV`、`TXT`、`A`、RFC 1035 名称压缩指针解码及严格元数据清洗：`v=1`、`svc`、`app`、`nid`、`name`、`plat` 与最多 6 条 `<= 96` 字节的 `meta.<k>=<v>`）；通过 `netaddr`（`InterfaceSnapshots`、`IsOverlayOrTUNInterface`）仅在有效物理/局域网 IPv4 网卡上加入组播与应答（剔除代理 TUN、Fake-IP `198.18.0.0/15`、CGNAT/Tailscale `100.64.0.0/10`、融合哨兵、链路本地、Hyper-V/WSL/Docker/VMware 虚拟网桥与蜂窝网卡）；采用单播 + 组播双重应答与按 `raddr.IP` 网段择优的 `A` 记录选择；严格执行零轮询低功耗生命周期（仅广播活跃期打开被动 `:5353` 套接字，`StopResponder` / `SetSuspended(true)` / `Close` 时发送一次性 `TTL=0` 离线告别报文并彻底关闭套接字，按需查询通过临时 `:0` 套接字在默认 `450ms` 窗口内完成并更新 `120s` TTL 缓存）。
- **将通道 3 局域网发现直接集成进 `peerdisc`**：新增 `ChannelLAN`（`"lan"`、`LANNetworkID = "lan"`、`LANNetworkName = "LAN"`），为 `Config` 新增 `EnableLAN` / `LANService` / `LANConfig` / `FilterLANPeer` 及 `Input.LANPeers`，新增 `Engine.SetLocalAdvertisement` / `StopLocalAdvertisement` / `LANService` / `Close`（并在 `Engine.SetSuspended(true)` 时自动关闭 `:5353` 监听套接字）；O(N) 纯内存 `BuildSnapshot` 将通道 3 局域网节点与通道 1（`ChannelBridge`）、通道 2（`ChannelStandalone`）合并去重并输出至 `Snapshot.ByNetwork["lan"]`；`Refresh` 与 `ResolveNodeID` 并行触发 `<450ms` `landisc` 局域网查询，即使在零 `EasyTier MyGo` 且零内置 EasyTier 的设备上也能将同局域网 `4x4` `NodeID` 快速解析至 `<lan_ip>:<dynamic_port>`。
- 2026-12-25 检查：Go 1.27.5 / `MyGo-Helper` v0.1.0 / `golang.org/x/sys` v0.51.0 / EasyTier `etcores` 锁定版本 v2.7.2。

## 0.2.0（2026-12-25）

- **角色感知零轮询 `bridge.Manager` 与协议扩展**（`bridge`、`arbitrator`）：为 `PeerRecord` 新增 `Hostname` 与 `Platform` 字段，为 `ResolveQuery` 新增 `Refresh` 按需刷新标识及可选服务端接口 `RefreshResolver`；在 `OpListenAccept` 响应前增加客户端断开 EOF 监听，避免后台挂起或崩溃客户端在服务端遗留监听等待；新增 `DataplaneNeedsInboundForward`（覆盖 `DataplaneAndroidUserspace`、Android 分应用 VPN 排除 `DataplaneAndroidVPN && !CallerRouted` 以及声明 `"listen.accept"`/`"inbound_forward"` 能力的桌面 `DataplaneUserspaceSOCKS5` 助手）；新增 `bridge.Manager`，提供单流事件驱动 `OpWatch`、引用计数按需活动唤醒租约 `AcquireActivity`（计数归零即刻释放）、角色感知后台策略 `BackgroundPolicy`（客户端默认 `BackgroundSuspend`，退至后台经 `DefaultIdleGrace = 15s` 关闭全部连接并调用 `OnIdleSuspend`；服务端 `BackgroundPassiveInbound` 关闭 `OpWatch` 且不持有空闲 `AcquireLease`，仅以零定时器 `epoll_wait` 保持 `ServiceRegistration` 及数据面所需的 `ListenInbound`），并新增 `arbitrator.Arbitrator.ManagerHook` 与 `HasDebouncePending` 支撑一次性断连防抖联动。
- **统一通道 1 + 通道 2 `NodeID` 节点发现与动态操作系统端口**（`peerdisc`、`endpoints`）：新增 `endpoints.ListenDynamicTCP(host, preferredPort)`（优先绑定可选持久化或旧版端口，被占用时自动回退至操作系统分配空闲端口，彻底消除硬编码兄弟应用端口表），并新增领域中立的 `peerdisc` 包：提供 32 字节紧凑动态端口网格主机名编解码（`FormatMeshHostname` `<svc>-<16hex>-<4hexport>` 与兼容历史格式的 `ParseMeshHostname`）、O(N) 纯内存去重快照 `BuildSnapshot`（含按网络分组的 `ByNetwork`），以及严格按需触发的 `Refresh` 与 `ResolveNodeID` 探测（60 秒正缓存 / 45 秒负缓存、最大并发 3、单次 1.2 秒超时、自动经 `dialer` 选择 SOCKS5 或直连、零后台轮询定时器且 `Suspended` 时完全跳过探测）。
- **Android 极致省电桥接与身份共识优化**（`androidbridge`）：在 `MyGoIdentityProvider.kt` 的 `MyGoIdentityConsensus.resolve(context, force = false)` 中新增内存共识缓存与 10 分钟重协调冷却期（`MIN_RECONCILE_INTERVAL_MS` / `IdentityMinReconcileInterval`）；升级 `MyGoBridgeClient.kt`，提供 `attachLifecycle` / `detachLifecycle`、`setKeepAliveInBackground`、后台空闲 15 秒自动 `unbindService`（`DEFAULT_IDLE_UNBIND_DELAY_MS` / `DefaultIdleUnbindDelay`）、空闲挂起期间默认拒绝后台唤醒绑定（除非显式传入 `allowBackgroundWake = true`）以及带缓存的 `isHubInstalled` 快速检测；在 Go 侧补充 `BridgeIdleSuspender` 与 `IdleSuspendHook()` 以无缝对接 `bridge.Manager`。
- 2026-12-25 检查：Go 1.27.5 / `MyGo-Helper` v0.1.0 / `golang.org/x/sys` v0.51.0 / EasyTier `etcores` 锁定版本 v2.7.2。

## 0.1.4（2026-12-25）

- **完善融合哨兵、链路本地地址与本地化虚拟交换机过滤**（`netaddr`、`endpoints`）：扩展 `IsEasyTierSentinelIP` 与 `IsInvalidProxyOrReservedIP`，将 `100.100.100.1` 与完整 `fd4d:7947:6f00::/48` 融合 ULA 网段连同 `100.100.100.2`、`100.100.100.53`、`100.100.100.100`、`100.100.100.101`、`127.0.0.153`、`169.254.53.53` 一并拦截，补全带区域标识的 IPv6 链路本地地址（`fe80::1%zone`）识别；扩展 `IsLocalVirtualBridgeName` 以覆盖中英文 Windows Hyper-V 虚拟交换机（`vEthernet (默认交换机)`、`vEthernet (`、`vSwitch (`、`Hyper-V`、`默认交换机`）、WSL/Sandbox/Multipass/Lima/OrbStack/Colima/Parallels 以及 Windows 伪隧道/调试/蓝牙网卡（`ISATAP`、`Teredo`、`6to4`、`IP-HTTPS`、`WAN Miniport`、`kdnic`、`Bluetooth`）。
- **拒绝裸 DNS 区域后缀并自动清洗历史脏地址**（`netaddr`、`endpoints`）：新增 `IsBareOverlayZone` 并在 `cleanHostDomain`、`MergeBridgeStatus`、`ClassifyInterfaces`、`FilterRemoteEndpoints`、`NormalizeEndpoints`、`LookupPTRAt` 与 `endpoints.PeerEndpoints.Ranked` 中统一执行，彻底拒收并自动清除 `et.net`、`ts.net`、三段 `<tailnet>.ts.net`、`mygo.internal`、`local` 等裸区域后缀以及三段 `<net>.mygo.internal` 裸网络区 `NetworkStatus.ScopedDomain`。
- **自动融合桥接探测与统一 MyGo DNS 域名恢复**（`netaddr`）：`DetectLocalEndpoints` 在 `hubStatus == nil` 时自动发起 `250 ms` 快速 `bridge.NewDefaultClient().Status` 探测以自动发现融合模式下的覆盖网 IP 与域名；自动为无端口 DNS 地址（如 `"100.100.100.53"`）补全 `:53`；在 `probeLocalMeshDomains`、`EnrichEndpointsByLocalPTR` 与 `MergeBridgeStatus` 中直查 EasyTier MyGo 统一 DNS（`hubStatus.DNSAddr`、`100.100.100.53:53`、`127.0.0.153:53`）并结合正向 `A` 记录校验恢复 `*.ts.net`、`*.et.net` 与 `*.mygo.internal` 主机全限定域名（兼容仅上报裸区域后缀的旧版守护进程），并确保通用 `*.ts.net`/`*.et.net` 域名与 `SelfIPv4` 始终优先于 `*.mygo.internal` 广播，使未安装 EasyTier MyGo 的独立对端仍可通过通道 3 直连；将直查 DNS 单次超时提升至 `550 ms`，并补全 Windows 下 Tailscale 与 EasyTier CLI 探测路径（含 `%LOCALAPPDATA%` 与共享 `MyGo/cores` 目录）。
- 2026-12-25 检查：Go 1.27.5 / `MyGo-Helper` v0.1.0 / `golang.org/x/sys` v0.51.0 / EasyTier `etcores` 锁定版本 v2.7.2。

## 0.1.3（2026-12-25）

- **预置官方 Android 发布版 APK 签名证书白名单**（`androidbridge`）：在 Go 侧新增 `DefaultOfficialCertFingerprints()` 与 `NewOfficialCertAllowlist(...)`，并在 `androidbridge/android/MyGoCertAllowlist.kt` 中预置 `DEFAULT_OFFICIAL_SHA256`（`init { registerOfficialFingerprints(*DEFAULT_OFFICIAL_SHA256) }`），内置经核验的官方 MyGo Android 发布版 APK 当前有效 X.509 DER 证书 SHA-256 指纹。
- **双重兄弟发现与双向 Android `NodeID` 实时收敛**（`androidbridge/android/MyGoIdentityProvider.kt`、`androidbridge/androidbridge.go`）：联合使用 `queryIntentContentProviders` 与扫描导出 `*.mygo.netid` 权威名的 `getInstalledPackages(GET_PROVIDERS)` 兼容定制 OEM ROM；在 `ContentProvider.call` 中实现双向最早时间戳胜出收敛（附带 `caller_node_id`、`caller_created_at_ms` 与 5 分钟 `IdentityMaxFutureSkew` 未来时钟偏移上限），将胜出记录绑定至各应用自身的 `self_android_id` 原子落盘并触发可选的 `MyGoIdentityConsensus.onConverged` 回调，同时在跨进程 IPC 期间释放内部锁杜绝跨进程 Binder 死锁。
- **移除传递式 `androidbridge/mygo-plugin.json`**：删除空 `class` 传递式插件清单，修复导入 `MyGo-Network/androidbridge` 的 Android 应用在 `egoist/mygo` 插件扫描阶段报错的问题，并同步更新中英文双语文档（`README.md`、`user-guide.md`、`app-integration.md`、`architecture.md`、`platform-notes.md`、`functions/INDEX.md`）。
- 2026-12-25 检查：Go 1.27.5 / `MyGo-Helper` v0.1.0 / `golang.org/x/sys` v0.51.0 / EasyTier `etcores` 锁定版本 v2.7.2。

## 0.1.2（2026-12-25）

- **支持预计算 `PublicNetID` 仲裁以避免密钥跨 FFI 边界传递**（`arbitrator`）：在 `NetworkConfig` 中新增可选字段 `PublicNetID`，使独立进程或 FFI 核心（例如将 `network_secret` 密封保存在加密凭据库中的 Rust 引擎）可直接向 `Arbitrator.Evaluate` 传入不可逆的 `netkey.PublicID()` 摘要，无需将明文网络密钥传出 FFI 边界。
- 2026-12-25 检查：Go 1.27.5 / `MyGo-Helper` v0.1.0 / `golang.org/x/sys` v0.51.0 / EasyTier `etcores` 锁定版本 v2.7.2。

## 0.1.1（2026-12-25）

- **Android Kotlin Binder 模板兼容性修复**（`androidbridge/android/MyGoBridgeClient.kt`）：将 `MyGoBridgeBinder.onTransact` 对齐至 Android 五参数 `Os.socketpair(AF_UNIX, SOCK_STREAM, 0, fd0, fd1)` 签名（确保 `FileDescriptor` 无泄漏关闭）、显式 `Binder.getCallingUid()` 及 `Parcelable.PARCELABLE_WRITE_RETURN_VALUE`，保障消费端 Android Gradle 构建在各目标 SDK 下编译通过。
- **双语文档体系升级**（[README.md](README.md)、[user-guide.md](user-guide.md)、[app-integration.md](app-integration.md)、[architecture.md](architecture.md)、[development.md](development.md)、[platform-notes.md](platform-notes.md)、[third-party.md](third-party.md)、[translation-guide.md](translation-guide.md)、[functions/INDEX.md](functions/INDEX.md)）：将中英文文档全面对齐至 MyGo 仓库标准，新增独立使用指南（`user-guide.md`）并完善仓库根指南（`README.md`、`AGENTS.md`）。
- 2026-12-25 检查：Go 1.27.5 / `MyGo-Helper` v0.1.0 / `golang.org/x/sys` v0.51.0 / EasyTier `etcores` 锁定版本 v2.7.2。

## 0.1.0（2026-12-24）

- **确定性 `4x4` `NodeID` 与 Android 跨 APK 身份共识**（[architecture.md](architecture.md#节点身份与认证密钥双层分离)、[app-integration.md](app-integration.md#2-统一-4x4-nodeidandroid-跨-apk-身份共识与旧版-9-位-id-平滑迁移)）：新增 `nodeid`（`LocalNodeID`、`Format`、`Parse`、`Derive` 及区分 `KindNodeID`、`KindLegacyKyokaiID` 与 `KindAddress` 的 `ParseTarget`），覆盖 Windows（`MachineGuid` + 系统启动盘卷序列号）、Linux（`/etc/machine-id`）、macOS（`IOPlatformUUID` + APFS 数据卷 UUID）与 Android（基于 `androidbridge` `MyGoIdentityProvider` 的 `com.yuanzhe.mygo.action.IDENTITY_PROVIDER` 动态发现、绑定 `self_android_id` 的最早时间戳胜出共识及当前有效签名 `apkContentsSigners` 全量 SHA-256 白名单校验）。
- **App 组网助手进程间通信（`mygo-netbridge/v1`）**（[architecture.md](architecture.md#三通道传输协同)、[user-guide.md](user-guide.md#3-连接-app-组网助手bridge)）：新增 `bridge` 客户端与基于 `MyGo-Helper/localipc` 对端凭据鉴权的服务端，支持零密钥暴露的 `status`、`peers`、`resolve`、合并推送 `watch`、绑定连接生命周期的 `service.register` 服务登记与 `lease.acquire` 待机唤醒租约、流劫持 SOCKS5（`CONNECT` 与无端口长度前缀 RFC 1928 `UDP ASSOCIATE`），以及桌面 `AF_UNIX` 套接字与 Android Binder `Os.socketpair` 描述符上的无系统 VPN 用户态入站流投递（`listen.accept`、`forward`）。
- **重复组网去重仲裁与按需校验共享内核**（[app-integration.md](app-integration.md#4-避免重复建立-p2p-网络arbitrator--netkey与按需共享内核etcores)）：新增 `netkey`（`EasyTierKey`、`TailscaleKey`、不可逆公开标识 `PublicID`）、`arbitrator`（带 3 秒断连防抖与可选 `KeepLegacyHostBroadcast` 的 `DelegatedToHub` / `RunStandalone` 裁决），以及 `etcores`（按需下载官方锁定版 EasyTier `v2.7.2` 桌面压缩包、SHA-256 校验与用户级原子共享缓存）。
- **代理网卡净化、三层并行探测与覆盖网智能拨号**（[user-guide.md](user-guide.md#5-网卡地址净化三层并行竞速与覆盖网拨号netaddrendpointsdialer)）：新增 `netaddr`（剔除代理 TUN、Android 蜂窝运营商 CGNAT 网卡、`198.18.0.0/15` Fake-IP、虚拟机/容器网桥及融合/DNS 哨兵地址 `100.100.100.2`、`100.100.100.53`、`100.100.100.100`、`100.100.100.101`、`fd4d:7947:6f00::1`、`169.254.53.53`、`127.0.0.153`，支持直查 MagicDNS 与防回环自连清洗）、`endpoints`（`TierLocalManual > TierPeerManual > TierAuto` 三层排序与 `1500 ms` / `150 ms` 保护窗口并行 `ProbeParallel`）及 `dialer`（`ErrFakeIPBlocked`、MagicDNS 回退与透明 TCP/UDP 直连或 SOCKS5 拨号）。
- 2026-12-24 检查：Go 1.27.5 / `MyGo-Helper` v0.1.0 / `golang.org/x/sys` v0.51.0 / EasyTier `etcores` 锁定版本 v2.7.2。依赖图不包含任何图形界面或业务应用包。
