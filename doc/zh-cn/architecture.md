# 架构说明

`MyGo-Network` 为运行在 Windows、macOS、Linux 与 Android 上的 MyGo 桌面及移动应用提供统一的无界面点对点（P2P）与虚拟覆盖网（Overlay）基础原语。本模块绝不依赖任何图形界面库、`MyGo-UI` 或具体业务应用仓库；底层安全文件操作、本地套接字对端凭据校验与清单签名保留在 `MyGo-Helper` 中，守护进程生命周期、系统级 VPN 接管与界面视图由各消费端应用各自负责。

## 模块边界与开源许可隔离

| 组件 | 许可证 | 核心职责与架构边界 |
|---|---|---|
| `MyGo-Helper` | MIT | 基于 `os.Root` 的原子文件操作（`fsutil`）、本地套接字对端凭据鉴权（`localipc`）及清单签名校验（`bundlesig`），不含任何组网协议或业务产品概念。 |
| `MyGo-Network` | MIT | 确定性 `4x4` `NodeID` 寻址、不可逆 `NetKey` 公开网络标识、`mygo-netbridge/v1` 进程间通信客户端与服务端、自建与助手组网去重仲裁、按需校验缓存官方 EasyTier 内核、代理网卡剔除、三层地址选路及透明 SOCKS5/直连拨号。 |
| `Easytier-MyGo` | GPL-3.0 | 可选安装的多引擎 EasyTier 与 Tailscale 客户端，兼任 **App 组网助手**；仅通过跨进程 `mygo-netbridge/v1` 本地 IPC（桌面 `AF_UNIX` 套接字或 Android Binder `Os.socketpair`）与 `MyGo-Network` 消费端通信。 |
| 同系列 MyGo 应用 | 应用自有 | 对等（P2P）MyGo 应用集成完整三层网络栈；纯客户端型 MyGo 应用仅接入净化直连地址与可选 App 组网助手桥接，不内置独立 P2P 组网引擎。 |

## 节点身份与认证密钥双层分离

`MyGo-Network` 将确定性设备寻址与密码学身份认证严格分离为互不推导的两层：

- **确定性 `4x4` `NodeID`（`nodeid`）**：64 位（`8` 字节 / `16` 位小写十六进制）设备节点标识，标准展示格式为四组四位十六进制字符（`e4a9 1c08 7b3d 2f10`），通过 `HMAC-SHA256("mygo/node-id/v1", platform || "\x00" || canonical_os_fingerprint)[:8]` 派生：
  - **Windows**：`lower(trim(HKLM\SOFTWARE\Microsoft\Cryptography\MachineGuid)) + "\x00" + lower(systemBootVolumeSerialHex)`（仅在系统启动盘卷序列号不可读时回退为单 `MachineGuid`）。普通桌面用户进程与 `LocalSystem` 系统服务计算结果 100% 一致，同时彻底区分格式化到不同启动卷上的克隆系统镜像。
  - **Linux（`!android`）**：读取 `lower(trim(/etc/machine-id))`（回退 `/var/lib/dbus/machine-id`）。
  - **macOS**：拼接 `lower(trim(IOPlatformUUID)) + "\x00" + lower(trim(dataVolumeUUID))`（读取 `/System/Volumes/Data` APFS 数据卷 UUID，不可用时回退 `IOPlatformUUID`）。
  - **Android**：通过 `androidbridge`（`MyGoIdentityProvider`，`${applicationId}.mygo.netid`，基于 Intent 动作 `com.yuanzhe.mygo.action.IDENTITY_PROVIDER` 动态发现）在手机上已安装的官方同系列 MyGo APK 之间执行**最早时间戳胜出**（`Earliest-Timestamp Wins`）共识，调用方全部当前签名证书（`apkContentsSigners`）均须命中多证书 SHA-256 白名单，本地缓存于 `<filesDir>/mygo_node_id.json` 并强制绑定 `self_android_id`，跨手机恢复备份时自动失效重算。
- **密码学认证私钥保持真随机生成**：消费端应用绝不由 `NodeID` 或硬件指纹派生任何私钥。每款应用各自维护独立的 CSPRNG 随机密钥（如 `Ed25519` + `ML-DSA-65` 双签名密钥、TLS 1.3 钉扎证书、Keystore ECDSA 密钥，或 `Easytier-MyGo` `<state>/computer.json` 中的 `Ed25519` 同机挑战签名密钥）。即便第三方获知机器的 `MachineGuid` 或 `NodeID`，也绝无可能伪造签名或劫持连接流量。

## 三通道传输协同

接入 `MyGo-Network` 的应用在统一拨号器下协同调度最多三条传输通道，且绝不重复建立相同虚拟网络：

1. **可选 App 组网助手桥接（`bridge`）**：通过 `mygo-netbridge/v1` 协议（按行分隔 JSON 控制流及流劫持 SOCKS5/转发数据通道）连接本机已安装的 `Easytier-MyGo`——桌面端连接 `bridge.sock`（通过 `MyGo-Helper/localipc` 对当前桌面操作者鉴权，无论守护进程运行在用户态还是特权助手均直接可用），Android 端连接 `BridgeService` Binder `Os.socketpair` 文件描述符。桥接通道严格遵循零密钥暴露原则（`network_secret`、原文 TOML、`tailscaled.state`、私钥与原始 `NetKey` HMAC 密钥绝不跨越套接字），且禁止修改路由、DNS、证书或出口节点。
2. **自建 EasyTier 去重仲裁与按需内核缓存（`arbitrator`、`netkey`、`etcores`）**：对等应用将本地计算的 `netkey.EasyTierKey(name, secret).PublicID()`（`"mygo-netkey-pub\x00"` 域下的 32 位十六进制不可逆摘要）与 `bridge.Status.Networks` 比对。当 App 组网助手已连接同一网络时，`arbitrator.Arbitrator` 返回 `DelegatedToHub` 以自动挂起应用内置的 `no_tun` 引擎；若助手断开该网或退出，经 3 秒防抖（`DefaultDisconnectDebounce`）后平滑切换回 `RunStandalone`。桌面端仅在真正需要独立运行 `no_tun` 引擎时，才由 `etcores` 按需下载并校验 SHA-256 摘要，将官方 EasyTier `v2.7.2` 核心原子落盘至用户级共享缓存目录（`etcores.SharedDir()`）。
3. **代理网卡净化与直连发现（`netaddr`）**：过滤操作系统网卡快照（桌面端直接枚举，Android 11+ 由 `ConnectivityManager` 提供），自动剔除各类代理虚拟网卡（Clash、Mihomo、Sing-box、Surge、Hiddify、V2Ray、Xray、Karing、FlClash，以及 `/30`–`/32` 和 `172.19.0.0/16` `/28+` 微型隧道网段）、移动蜂窝运营商 CGNAT 网卡（`rmnet`、`ccmni`、`pdp_ip`、`clat`、`wwan`）、`198.18.0.0/15` Fake-IP、本地虚拟机与容器网桥（Docker、WSL、Hyper-V、VMware、VirtualBox、Waydroid），以及 EasyTier MyGo 融合与 DNS 占位哨兵地址（`100.100.100.2`、`100.100.100.53`、`100.100.100.100`、`100.100.100.101`、`fd4d:7947:6f00::1`、`169.254.53.53`、`127.0.0.153`）。同时通过直查 `100.100.100.100:53`、`100.100.100.101:53`、助手 DNS 及反向核验 `.local` mDNS 补齐真实局域网与外部 Tailscale/EasyTier 域名，且绝不将套接字 `127.0.0.1` 来源地址当作同机证明。

## 三层地址选路与透明智能拨号

- **三层优先级竞速（`endpoints`）**：按 `TierLocalManual`（第一层：本机手动指定覆盖地址）、`TierPeerManual`（第二层：对端显式公布的公网/DDNS 地址）与 `TierAuto`（第三层：App 组网助手虚拟 IP 与作用域域名、自建组网 IP、经核验的局域网与 `.local` 地址）分级排序。`ProbeParallel` 并行发起连通性探测，跨层保留 `1500 ms` 优先等待窗口，同层内保留 `150 ms` 择优窗口，既确保高优先级低延迟路径稳定胜出，又不会因失效地址阻塞连接。
- **透明 TCP 与 UDP 拨号（`dialer`）**：主动拦截 `198.18.0.0/15` Fake-IP 劫持结果（`ErrFakeIPBlocked`），在系统 DNS 被代理污染时直接向助手 DNS 或设备本地 MagicDNS 解析 `*.mygo.internal`、`*.ts.net` 与 `*.et.net`，并根据当前数据面形态自动选择内核 TUN 直连（`tun` / `android_vpn`）或透明 SOCKS5 `CONNECT` 与 `UDP ASSOCIATE` 穿透（`userspace_socks5` / `android_userspace`）。在无端口号的纯字节流传输通道（桌面 Unix 套接字或 Android `Os.socketpair` 上的 `bridge.proxy.socks5`）中，`UDP ASSOCIATE` 自动切换为带长度前缀的流内 RFC 1928 UDP 帧封装，全程无需在宿主机开启任何 `127.0.0.1` TCP 或 UDP 监听端口。
