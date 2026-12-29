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
| `bridge` | 版本化按行 JSON 协议（`mygo-netbridge/v1`，含对端 `Hostname`/`Platform` 与按需 `ResolveQuery.Refresh`）、基于 `MyGo-Helper/localipc` 对端凭据鉴权的 `AF_UNIX` 服务端、面向 Android `Os.socketpair` 描述符的 `ServeConn` 入口、角色感知零轮询 `Manager`（`BackgroundSuspend` 与 `BackgroundPassiveInbound`）、引用计数活动唤醒租约、按网络唤醒（`wake.scoped`，配合 `service.register.scoped` 与 `lease.acquire.scoped`）、限定网络范围的 SOCKS5 回执确认，以及流劫持 SOCKS5 与入站虚拟流转发。 |
| `peerdisc` | 统一通道 1（App 组网助手）、通道 2（应用内置 `no_tun` EasyTier）与通道 3（`landisc` 局域网 mDNS）的 `NodeID` 节点发现、紧凑 32 字节动态端口网格主机名编解码（`FormatMeshHostname` `<svc>-<16hex>-<4hexport>` 及旧格式兼容）、按网络聚合的 `ByNetwork` 列表（含 `"lan"`），以及零后台定时器的按需缓存探测与解析。 |
| `landisc` | 按链路应答 DNS-SD、共享按需查询、区分 QU/QM、抑制已知答案并跟踪 A/AAAA 有效期。 |
| `netaddr` | 跨平台网卡分类，过滤代理 TUN、蜂窝 CGNAT、`198.18.0.0/15` Fake-IP 和虚拟网桥，直接向 MagicDNS 与助手 DNS 查询 `A`/`AAAA`/`PTR` 并清洗端点。融合网卡（`EasyTier MyGo`、`etmygo0`）即使换址也会按名称排除。原有哨兵地址和点对点 TUN 过滤仍然生效。 |
| `endpoints` | 零冲突动态 TCP 端口监听绑定（`ListenDynamicTCP`，优先尝试可选旧端口或已保存端口，被占用时自动回退至操作系统分配空闲端口）、三层候选地址优先级排序（`TierLocalManual` > `TierPeerManual` > `TierAuto`）、当前活跃地址亲和保持与保护窗口并行 RTT 探测（`ProbeParallel`）。 |
| `dialer` | TCP 与 UDP 拨号，支持组网专用 DNS、Fake-IP 过滤，以及 SOCKS5 `CONNECT` 和中继或流内分帧的 `UDP ASSOCIATE`。 |
| `arbitrator` | 按 `PublicNetID` 匹配 EasyTier 配置，选择首个满足业务角色要求的在线网络。网络标识或 TCP 入站需求改变时重置 3 秒断连防抖。支持旧版主机名兼容广播，并通过 `ManagerHook` 对接 `bridge.Manager`。 |
| `etcores` | 按需下载官方锁定版 EasyTier 桌面压缩包（`PinnedTag = "v2.7.2"`）、校验 SHA-256 摘要、有界安全解压，并通过 `MyGo-Helper/fsutil` 维护用户级原子共享内核缓存。 |
| `androidbridge` | 官方多证书当前有效签名白名单（`CertAllowlist`）、带 10 分钟冷却缓存的跨 APK 最早时间戳胜出 `NodeID` 共识（`MyGoIdentityProvider`）、生命周期感知的 `BridgeService` Binder `Os.socketpair` 客户端（`MyGoBridgeClient`）与 Android 11+ `ConnectivityManager` 网卡快照转换。 |
| `orchestrator` | 按网络应用带版本意图，委托时等待依赖流结束，拒绝迟到结果并独立跟踪 DNS 与路由变化。 |
| `internal/workcache` | 限制并行读取和共享缓存规模，无轮询。 |
| `tools/checkdocs` | 在本地验证与 CI 中自动检查 `doc/en-us` 与 `doc/zh-cn` 的文件集合、标题层级序列、表格总行数及围栏代码块逐字节一致性。 |

## 节点身份与认证密钥双层分离

`MyGo-Network` 将确定性设备寻址与密码学身份认证严格分离为互不推导的两层：

- **确定性 `4x4` `NodeID`（`nodeid`）**：64 位（`8` 字节 / `16` 位小写十六进制）设备节点标识，标准展示格式为四组四位十六进制字符（`e4a9 1c08 7b3d 2f10`），通过 `HMAC-SHA256("mygo/node-id/v1", platform || "\x00" || canonical_os_fingerprint)[:8]` 派生：
  - **Windows** 使用 MachineGuid 和系统启动卷序列号。任一输入缺失时返回 `ErrUnavailable`。
  - **Linux** 从 `/etc/machine-id` 或 `/var/lib/dbus/machine-id` 读取非零的 32 位十六进制机器标识。
  - **macOS** 同时要求 IOPlatformUUID 和 Data 卷 UUID。桌面卷标识沿用原有双输入派生规则。身份暂不可用时应保留已有的认证配对。
  - **Android**：通过 `androidbridge`（`MyGoIdentityProvider`，`${applicationId}.mygo.netid`，联合使用 `com.yuanzhe.mygo.action.IDENTITY_PROVIDER` Intent 解析与扫描 `*.mygo.netid` 权威名的 `PackageManager.GET_PROVIDERS` 双重发现机制）在手机上已安装的官方同系列 MyGo APK 之间执行双向**最早时间戳胜出**（`Earliest-Timestamp Wins`）共识（含 5 分钟未来时钟偏移上限与可选 `onConverged` 实时回调），调用方全部当前签名证书（`apkContentsSigners`）均须命中预置多证书 SHA-256 白名单，本地缓存于 `<filesDir>/mygo_node_id.json` 并强制绑定各自应用的 `self_android_id`，跨手机恢复备份时自动失效重算。
- **密码学认证私钥保持真随机生成**：消费端应用绝不由 `NodeID` 或硬件指纹派生任何私钥。每款应用各自维护独立的 CSPRNG 随机密钥（如 `Ed25519` + `ML-DSA-65` 双签名密钥、TLS 1.3 钉扎证书、Keystore ECDSA 密钥，或 `Easytier-MyGo` `<state>/computer.json` 中的 `Ed25519` 同机挑战签名密钥）。即便第三方获知机器的 `MachineGuid` 或 `NodeID`，也绝无可能伪造签名或劫持连接流量。

## 三通道传输协同

接入 `MyGo-Network` 的应用在统一拨号器下协同调度最多三条传输通道，既绝不重复建立相同虚拟网络，也无需维护硬编码的兄弟应用端口表：

1. **可选 App 组网助手（`bridge`）**。v1 协议通过经过身份验证的桌面套接字或 Android Binder 套接字对通信，不公开机密或管理操作。`Manager` 在前台和活跃会话间共享一条拓扑订阅，空闲宽限期结束后关闭订阅并清空对端列表。`BackgroundSuspend` 释放全部托管连接。已注册服务时，`BackgroundPassiveInbound` 保留注册，在助手支持时订阅能力变化，按协商结果接收入站 TCP 流，空闲时不持有唤醒租约。
2. **自建 EasyTier 去重仲裁与统一节点发现（`arbitrator`、`netkey`、`peerdisc`、`endpoints`、`etcores`）**：对等应用通过 `endpoints.ListenDynamicTCP` 绑定无冲突的操作系统动态 TCP 端口（优先尝试可选旧端口或持久化端口，被占用时自动回退 `:0`），同时在 `bridge.ServiceRegistration`、32 字节紧凑通道 2 网格主机名（`peerdisc.FormatMeshHostname` `<svc>-<16hex>-<4hexport>`）与通道 3 局域网 mDNS（`Engine.SetLocalAdvertisement`）中通告实际动态端口，并借助 `peerdisc.Engine` 统一聚合通道 1、通道 2 与通道 3（`ChannelLAN`）的节点快照（`Snapshot.Peers` 与 `Snapshot.ByNetwork`）及按需 `NodeID` 解析（`ResolveNodeID` 并行触发 `<450ms` `landisc` 局域网查询、`ResolveQuery{Refresh: true}` 与有界缓存探测，全程零后台轮询定时器）。`arbitrator.Arbitrator` 将本地计算的 `netkey.EasyTierKey(name, secret).PublicID()` 与 `bridge.Status.Networks` 比对（通过 `Arbitrator.ManagerHook` 联动），匹配的已连接网络满足入站要求且未启用旧版广播时返回 `DelegatedToHub` 暂停自建引擎，断连后经 3 秒防抖切换回 `RunStandalone`。桌面端仅在需要独立运行 `no_tun` 引擎时，才由 `etcores` 按需下载校验并原子缓存官方 EasyTier `v2.7.2` 核心（`etcores.SharedDir()`）。
3. **直连与局域网发现**。`landisc` 在合格链路上通过 IPv4 与 IPv6 通告 `_mygo._tcp.local.`。并发查询共享有界窗口。`netaddr.DetectLocalEndpoints` 使用缓存的网卡快照和传入的助手状态。未提供状态时不会主动连接助手。网卡变化使快照失效，对端或端口变化只影响地址投影。仅在显式诊断时用 `ProbeLocalEndpoints`，旧版裸区域恢复用 `RecoverBridgeNames`。回环来源不能证明对端身份。

## 三层地址选路与透明智能拨号

远端路径先按网络和地址合并，再应用 24 条上限。优先保留手动地址，剩余名额先分配给各网络的最佳候选，再按排序补齐。桥接公告以相同规则分配 16 个名额。带网络范围的活动地址超出上限后，不会被当作无范围的备用地址。

- **三层优先级竞速（`endpoints`）**：按 `TierLocalManual`（第一层：本机手动指定覆盖地址）、`TierPeerManual`（第二层：对端显式公布的公网/DDNS 地址）与 `TierAuto`（第三层：App 组网助手虚拟 IP 与作用域域名、自建组网 IP、经核验的局域网与 `.local` 地址）分级排序。`ProbeParallel` 并行发起连通性探测，跨层保留 `1500 ms` 优先等待窗口，同层内保留 `150 ms` 择优窗口，既确保高优先级低延迟路径稳定胜出，又不会因失效地址阻塞连接。
- **TCP 与 UDP 直连**。`DialContext` 和 `DialUDP` 对用户手填及自动发现的域名采用相同的 DNS 策略。裸组网域后缀不能作为目标。组网主机名优先使用 `HubDNSAddr`。未提供时，`*.ts.net` 和 `*.et.net` 分别使用各自的 MagicDNS，`*.mygo.internal` 则返回错误。查询失败或结果全部被过滤时终止解析。仅普通域名使用 `SystemLookupIP`。拨号器在选路前拒绝 Fake-IP 字面量。
- **TCP 与 UDP 代理**。SOCKS5 在 `CONNECT` 请求或每个 RFC 1928 UDP 数据报中携带原始域名，由代理解析。绑定地址和端口均为零时，在升级后的流内以 16 位大端长度分帧。代理升级失败即终止本次尝试。

## 跨模块基本准则

- **连接绑定的自动资源回收**：`bridge` 中的每一条 `service.register` 服务记录、`lease.acquire` 唤醒租约及 `listen.accept` 入站等待队列均严格归属于底层 `net.Conn` 连接，一旦收到套接字 `EOF` 或 Binder `linkToDeath` 即自动清理。
- **严格有界的协议与归档输入**：NDJSON 请求帧大小、单连接服务与元数据条目数、SOCKS5 UDP 分帧（`64 KiB`）以及 `etcores` 压缩包下载体积（上限 `200 MiB`，严格拒绝符号链接与路径穿越）均设有固定上限。
- **Android 仅信任当前有效全量签名**：`CertAllowlist` 仅核验当前生效的 `apkContentsSigners`（绝不采信已轮换淘汰的 `signingCertificateHistory`），且要求多签名 APK 的所有当前签名全部命中白名单后才放行 `MyGoIdentityProvider` 或 `BridgeService` 访问。
