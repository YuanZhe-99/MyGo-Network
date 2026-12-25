# 架构设计

`MyGo-Network` 为运行在 Windows、macOS、Linux 与 Android 上的 MyGo 桌面及移动应用提供统一的无界面点对点（P2P）与虚拟覆盖网（Overlay）基础原语。本模块绝不依赖任何图形界面库、`MyGo-UI` 或具体业务应用逻辑；底层安全文件操作、本地套接字对端凭据校验与清单签名保留在 `MyGo-Helper` 中，守护进程状态机、操作系统级 VPN 服务与用户界面由各消费端应用各自负责。

## 模块边界与开源许可隔离

| 组件 | 许可证 | 核心职责与架构边界 |
|---|---|---|
| `MyGo-Helper` | MIT | 基于 `os.Root` 的原子文件操作（`fsutil`）、本地套接字对端凭据鉴权（`localipc`）及清单签名校验（`bundlesig`），不含任何组网协议或业务产品概念。 |
| `MyGo-Network` | MIT | 确定性 `4x4` `NodeID` 寻址、不可逆 `NetKey` 公开网络标识、`mygo-netbridge/v1` 进程间通信客户端与服务端、自建与助手组网去重仲裁、按需校验缓存官方 EasyTier 内核、代理网卡剔除、三层地址选路及透明 SOCKS5/直连拨号。 |
| `Easytier-MyGo` | GPL-3.0 | 可选安装的多引擎 EasyTier 与 Tailscale 客户端，兼任 **App 组网助手**；仅通过跨进程 `mygo-netbridge/v1` 本地 IPC（桌面 `AF_UNIX` 套接字或 Android Binder `Os.socketpair`）与 `MyGo-Network` 消费端通信。 |
| 同系列 MyGo 应用 | 应用自有 | 对等（P2P）MyGo 应用集成完整三层网络栈；纯客户端型 MyGo 应用仅接入净化直连地址与可选 App 组网助手桥接，不内置独立 P2P 组网引擎。 |

## 代码包职责

| 包路径 | 职责说明 |
|---|---|
| `nodeid` | 基于操作系统安装指纹的确定性 64 位 `4x4` `NodeID` 派生、文本格式化与解析、Android 提供方注册钩子，以及单输入框 `ParseTarget` 目标分类（`KindNodeID`、`KindLegacyKyokaiID`、`KindAddress`）。 |
| `netkey` | 带域分隔符的网络成员密钥派生（`mygo-same-net`：覆盖 EasyTier `(name, secret)` 与 Tailscale `tailnet`）及不可逆公开摘要 `PublicID()`（`mygo-netkey-pub\x00`）。 |
| `bridge` | 版本化按行 JSON 协议（`mygo-netbridge/v1`，含对端 `Hostname`/`Platform` 与按需 `ResolveQuery.Refresh`）、基于 `MyGo-Helper/localipc` 对端凭据鉴权的 `AF_UNIX` 服务端、面向 Android `Os.socketpair` 描述符的 `ServeConn` 入口、角色感知零轮询 `Manager`（`BackgroundSuspend` 与 `BackgroundPassiveInbound`）、引用计数活动唤醒租约，以及流劫持 SOCKS5 与入站虚拟流转发。 |
| `peerdisc` | 统一通道 1（App 组网助手）、通道 2（应用内置 `no_tun` EasyTier）与通道 3（`landisc` 局域网 mDNS）的 `NodeID` 节点发现、紧凑 32 字节动态端口网格主机名编解码（`FormatMeshHostname` `<svc>-<16hex>-<4hexport>` 及旧格式兼容）、按网络聚合的 `ByNetwork` 列表（含 `"lan"`），以及零后台定时器的按需缓存探测与解析。 |
| `landisc` | 基于共享 `SO_REUSEADDR`/`SO_REUSEPORT` `224.0.0.251:5353` 套接字的标准 RFC 6762 / RFC 6763 局域网 mDNS / DNS-SD（`_mygo._tcp.local.`）服务发现，内置零外部依赖 DNS 报文编解码、`netaddr` 代理净化局域网网卡过滤、单播+组播双重应答、零轮询临时端口按需查询，以及挂起时发送 `TTL=0` 离线告别报文并彻底释放套接字。 |
| `netaddr` | 跨平台网卡快照分类，代理 TUN、蜂窝运营商 CGNAT、`198.18.0.0/15` Fake-IP、虚拟机/容器网桥及融合哨兵地址剔除，MagicDNS 与助手 DNS 直接 `A`/`AAAA`/`PTR` 查询，以及防回环陷阱的远端地址清洗。 |
| `endpoints` | 零冲突动态 TCP 端口监听绑定（`ListenDynamicTCP`，优先尝试可选旧端口或已保存端口，被占用时自动回退至操作系统分配空闲端口）、三层候选地址优先级排序（`TierLocalManual` > `TierPeerManual` > `TierAuto`）、当前活跃地址亲和保持与保护窗口并行 RTT 探测（`ProbeParallel`）。 |
| `dialer` | 支持 `198.18.0.0/15` Fake-IP 拦截、MagicDNS/助手 DNS 直查回退，以及跨标准或无端口流内分帧 SOCKS5（`CONNECT` 与 `UDP ASSOCIATE`）透明穿透的 TCP（`DialContext`）与 UDP（`DialUDP`）拨号器。 |
| `arbitrator` | 有状态单网络去重仲裁器：将应用内配置的 EasyTier 网络与实时 `bridge.Status` 中的 `PublicNetID` 比对，支持 3 秒断连防抖、可选的旧版主机名兼容广播保持，以及通过 `ManagerHook` 直接对接 `bridge.Manager`。 |
| `etcores` | 按需下载官方锁定版 EasyTier 桌面压缩包（`PinnedTag = "v2.7.2"`）、校验 SHA-256 摘要、有界安全解压，并通过 `MyGo-Helper/fsutil` 维护用户级原子共享内核缓存。 |
| `androidbridge` | 官方多证书当前有效签名白名单（`CertAllowlist`）、带 10 分钟冷却缓存的跨 APK 最早时间戳胜出 `NodeID` 共识（`MyGoIdentityProvider`）、生命周期感知的 `BridgeService` Binder `Os.socketpair` 客户端（`MyGoBridgeClient`，支持 15 秒空闲自动解绑）与 Android 11+ `ConnectivityManager` 网卡快照转换。 |
| `tools/checkdocs` | 在本地验证与 CI 中自动检查 `doc/en-us` 与 `doc/zh-cn` 的文件集合、标题层级序列、表格总行数及围栏代码块逐字节一致性。 |

## 节点身份与认证密钥双层分离

`MyGo-Network` 将确定性设备寻址与密码学身份认证严格分离为互不推导的两层：

- **确定性 `4x4` `NodeID`（`nodeid`）**：64 位（`8` 字节 / `16` 位小写十六进制）设备节点标识，标准展示格式为四组四位十六进制字符（`e4a9 1c08 7b3d 2f10`），通过 `HMAC-SHA256("mygo/node-id/v1", platform || "\x00" || canonical_os_fingerprint)[:8]` 派生：
  - **Windows**：`lower(trim(HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid)) + "\x00" + lower(systemBootVolumeSerialHex)`（仅在系统启动盘卷序列号不可读时回退为单 `MachineGuid`）。普通桌面用户进程与 `LocalSystem` 系统服务计算结果 100% 一致，同时彻底区分格式化到不同启动卷上的克隆系统镜像。
  - **Linux（`!android`）**：读取 `lower(trim(/etc/machine-id))`（回退 `/var/lib/dbus/machine-id`）。
  - **macOS**：拼接 `lower(trim(IOPlatformUUID)) + "\x00" + lower(trim(dataVolumeUUID))`（读取 `/System/Volumes/Data` APFS 数据卷 UUID，不可用时回退 `IOPlatformUUID`）。
  - **Android**：通过 `androidbridge`（`MyGoIdentityProvider`，`${applicationId}.mygo.netid`，联合使用 `com.yuanzhe.mygo.action.IDENTITY_PROVIDER` Intent 解析与扫描 `*.mygo.netid` 权威名的 `PackageManager.GET_PROVIDERS` 双重发现机制）在手机上已安装的官方同系列 MyGo APK 之间执行双向**最早时间戳胜出**（`Earliest-Timestamp Wins`）共识（含 5 分钟未来时钟偏移上限与可选 `onConverged` 实时回调），调用方全部当前签名证书（`apkContentsSigners`）均须命中预置多证书 SHA-256 白名单，本地缓存于 `<filesDir>/mygo_node_id.json` 并强制绑定各自应用的 `self_android_id`，跨手机恢复备份时自动失效重算。
- **密码学认证私钥保持真随机生成**：消费端应用绝不由 `NodeID` 或硬件指纹派生任何私钥。每款应用各自维护独立的 CSPRNG 随机密钥（如 `Ed25519` + `ML-DSA-65` 双签名密钥、TLS 1.3 钉扎证书、Keystore ECDSA 密钥，或 `Easytier-MyGo` `<state>/computer.json` 中的 `Ed25519` 同机挑战签名密钥）。即便第三方获知机器的 `MachineGuid` 或 `NodeID`，也绝无可能伪造签名或劫持连接流量。

## 三通道传输协同

接入 `MyGo-Network` 的应用在统一拨号器下协同调度最多三条传输通道，既绝不重复建立相同虚拟网络，也无需维护硬编码的兄弟应用端口表：

1. **可选 App 组网助手桥接（`bridge`）**：通过 `mygo-netbridge/v1` 协议（按行分隔 JSON 控制流及流劫持 SOCKS5/转发数据通道）连接本机已安装的 `Easytier-MyGo`——桌面端连接 `bridge.sock`（通过 `MyGo-Helper/localipc` 对当前桌面操作者鉴权，无论守护进程运行在用户态还是特权助手均直接可用），Android 端连接 `BridgeService` Binder `Os.socketpair` 文件描述符。`bridge.Manager` 以单条事件驱动的 `OpWatch` 流与角色感知后台策略协同管理连接（纯客户端默认 `BackgroundSuspend`，退至后台 15 秒无活跃任务即彻底释放连接并解绑；服务端角色启用 `BackgroundPassiveInbound`，退至后台后关闭 `OpWatch` 且不持有空闲 `AcquireLease`，仅以零定时器 `epoll_wait` 保留 `ServiceRegistration` 与用户态所需的 `ListenInbound`），并严格仅在 `AcquireActivity` 引用计数大于 0 期间向助手申请唤醒保活租约。桥接通道严格遵循零密钥暴露原则（`network_secret`、原文 TOML、`tailscaled.state`、私钥与原始 `NetKey` HMAC 密钥绝不跨越套接字），且禁止修改路由、DNS、证书或出口节点。
2. **自建 EasyTier 去重仲裁与统一节点发现（`arbitrator`、`netkey`、`peerdisc`、`endpoints`、`etcores`）**：对等应用通过 `endpoints.ListenDynamicTCP` 绑定无冲突的操作系统动态 TCP 端口（优先尝试可选旧端口或持久化端口，被占用时自动回退 `:0`），同时在 `bridge.ServiceRegistration`、32 字节紧凑通道 2 网格主机名（`peerdisc.FormatMeshHostname` `<svc>-<16hex>-<4hexport>`）与通道 3 局域网 mDNS（`Engine.SetLocalAdvertisement`）中通告实际动态端口，并借助 `peerdisc.Engine` 统一聚合通道 1、通道 2 与通道 3（`ChannelLAN`）的节点快照（`Snapshot.Peers` 与 `Snapshot.ByNetwork`）及按需 `NodeID` 解析（`ResolveNodeID` 并行触发 `<450ms` `landisc` 局域网查询、`ResolveQuery{Refresh: true}` 与有界缓存探测，全程零后台轮询定时器）。`arbitrator.Arbitrator` 将本地计算的 `netkey.EasyTierKey(name, secret).PublicID()` 与 `bridge.Status.Networks` 比对（通过 `Arbitrator.ManagerHook` 联动），命中时返回 `DelegatedToHub` 暂停自建引擎，断连后经 3 秒防抖切换回 `RunStandalone`。桌面端仅在需要独立运行 `no_tun` 引擎时，才由 `etcores` 按需下载校验并原子缓存官方 EasyTier `v2.7.2` 核心（`etcores.SharedDir()`）。
3. **代理网卡净化与局域网 mDNS 直连发现（`netaddr`、`landisc`）**：`landisc` 通过共享 `SO_REUSEADDR`/`SO_REUSEPORT` `224.0.0.251:5353` 套接字实现零自定义端口占用的 RFC 6762 / RFC 6763 `_mygo._tcp.local.` 局域网 mDNS / DNS-SD 服务发现，使采用动态端口的 MyGo 应用在同一 Wi-Fi/局域网下无需任何固定 UDP 广播端口即可彼此发现；其被动 `:5353` 监听套接字仅在广播活跃期（`!Suspended`）打开，调用 `StopResponder` 或 `SetSuspended(true)` 时发送一次性 `TTL=0` 离线告别报文并彻底关闭套接字，而查询仅使用按需临时 `:0` 套接字且全程零后台定时器。`netaddr` 过滤操作系统网卡快照（桌面端直接枚举，Android 11+ 由 `ConnectivityManager` 提供），自动剔除各类代理虚拟网卡（Clash、Mihomo、Sing-box、Surge、Hiddify、V2Ray、Xray、Karing、FlClash，以及 `/30`–`/32` 和 `172.19.0.0/16` `/28+` 微型隧道网段）、移动蜂窝运营商 CGNAT 网卡（`rmnet`、`ccmni`、`pdp_ip`、`clat`、`wwan`）、`198.18.0.0/15` Fake-IP、链路本地地址（`169.254.0.0/16`、`fe80::/10`）、本地虚拟机/容器网桥及本地化 Windows Hyper-V 与伪网卡（Docker、WSL、Hyper-V `vEthernet (` / `vSwitch (`、Sandbox、Multipass、Lima、OrbStack、Colima、Parallels、VMware、VirtualBox、Waydroid、ISATAP、Teredo、6to4、IP-HTTPS、WAN Miniport、kdnic、Bluetooth）、EasyTier MyGo 融合与 DNS 占位哨兵地址（`100.100.100.1`、`100.100.100.2`、`100.100.100.53`、`100.100.100.100`、`100.100.100.101`、`fd4d:7947:6f00::/48`、`169.254.53.53`、`127.0.0.153`），以及裸覆盖网 DNS 区域后缀（`et.net`、`ts.net`、`<tailnet>.ts.net`、`mygo.internal`）。`DetectLocalEndpoints` 在未传入 `hubStatus` 时自动探测 `bridge.Status`，并通过直查 `100.100.100.100:53`、`100.100.100.101:53`、EasyTier MyGo 统一 DNS（`100.100.100.53:53`、`127.0.0.153:53`、`hubStatus.DNSAddr`）及反向核验 `.local` mDNS 补齐真实局域网与覆盖网域名，且绝不将套接字 `127.0.0.1` 来源地址当作同机证明。

## 三层地址选路与透明智能拨号

- **三层优先级竞速（`endpoints`）**：按 `TierLocalManual`（第一层：本机手动指定覆盖地址）、`TierPeerManual`（第二层：对端显式公布的公网/DDNS 地址）与 `TierAuto`（第三层：App 组网助手虚拟 IP 与作用域域名、自建组网 IP、经核验的局域网与 `.local` 地址）分级排序。`ProbeParallel` 并行发起连通性探测，跨层保留 `1500 ms` 优先等待窗口，同层内保留 `150 ms` 择优窗口，既确保高优先级低延迟路径稳定胜出，又不会因失效地址阻塞连接。
- **透明 TCP 与 UDP 拨号（`dialer`）**：主动拦截 `198.18.0.0/15` Fake-IP 劫持结果（`ErrFakeIPBlocked`），在系统 DNS 被代理污染时直接向助手 DNS 或设备本地 MagicDNS 解析 `*.mygo.internal`、`*.ts.net` 与 `*.et.net`，并根据当前数据面形态自动选择内核 TUN 直连（`tun` / `android_vpn`）或透明 SOCKS5 `CONNECT` 与 `UDP ASSOCIATE` 穿透（`userspace_socks5` / `android_userspace`）。在无端口号的纯字节流传输通道（桌面 Unix 套接字或 Android `Os.socketpair` 上的 `bridge.proxy.socks5`）中，返回 `BND.ADDR = 0.0.0.0, BND.PORT = 0` 即自动启用 `uint16-be` 长度前缀的流内 RFC 1928 UDP 帧封装，全程无需在宿主机开启任何 `127.0.0.1` TCP 或 UDP 监听端口。

## 跨模块基本准则

- **连接绑定的自动资源回收**：`bridge` 中的每一条 `service.register` 服务记录、`lease.acquire` 待机唤醒租约及 `listen.accept` 入站等待队列均严格归属于底层 `net.Conn` 连接，一旦收到套接字 `EOF` 或 Binder `linkToDeath` 即自动清理。
- **严格有界的协议与归档输入**：NDJSON 请求帧大小、单连接服务与元数据条目数、SOCKS5 UDP 分帧（`64 KiB`）以及 `etcores` 压缩包下载体积（上限 `200 MiB`，严格拒绝符号链接与路径穿越）均设有固定上限。
- **Android 仅信任当前有效全量签名**：`CertAllowlist` 仅核验当前生效的 `apkContentsSigners`（绝不采信已轮换淘汰的 `signingCertificateHistory`），且要求多签名 APK 的所有当前签名全部命中白名单后才放行 `MyGoIdentityProvider` 或 `BridgeService` 访问。
