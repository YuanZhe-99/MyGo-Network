# Translation guide

## 1. Scope

`doc/en-us/` is the authoritative English documentation tree and `doc/zh-cn/` is its complete Simplified Chinese mirror. `MyGo-Network` is a headless library and carries no user-interface ARB catalogs of its own; consuming applications supply localized UI strings in their own repositories.

## 2. Structural parity

Every language directory under `doc/` must contain the exact same Markdown files, with the exact same heading level sequence, table row count, and byte-identical fenced code blocks. `go run ./tools/checkdocs` enforces this automatically in CI and local verification.

## 3. Never translated

Go package, type, function, and constant identifiers (`NodeID`, `PublicNetID`, `DelegatedToHub`, `KindLegacyKyokaiID`), wire protocol literals (`mygo-netbridge/v1`, `android_userspace`, `userspace_socks5`), socket names (`bridge.sock`, `ctl.sock`), Android intent actions (`com.yuanzhe.mygo.action.IDENTITY_PROVIDER`), file paths, CLI commands, and version numbers always stay in their original form.

## 4. Style

Write clear, natural technical prose aimed at external developers rather than word-for-word literal translations. Chinese prose uses standard full-width punctuation, inserting spaces around inline Latin words or numbers where it improves readability.

## 5. Glossary

| English | 简体中文 |
|---|---|
| Node ID (`4x4` `NodeID`) | 节点 ID（`4x4` `NodeID`） |
| OS installation fingerprint | 操作系统安装指纹 |
| key separation (addressing vs. authentication) | 寻址与认证密钥分离 |
| App Network Assistant | App 组网助手 |
| scoped wake | 按网络唤醒 |
| sibling app / supported MyGo app | 同系列应用 / 支持该功能的 MyGo 应用 |
| peer-to-peer (P2P) app | 对等（P2P）应用 |
| client-only app | 纯客户端应用 |
| earliest-timestamp wins | 最早时间戳胜出 |
| active APK signers (`apkContentsSigners`) | 当前有效 APK 签名证书（`apkContentsSigners`） |
| duplicate-network arbitration | 重复组网仲裁 |
| non-reversible public network ID (`PublicNetID`) | 不可逆公开网络标识（`PublicNetID`） |
| delegated to hub (`DelegatedToHub`) | 由组网助手托管（`DelegatedToHub`） |
| run standalone (`RunStandalone`) | 独立运行（`RunStandalone`） |
| Independent mode / Fusion mode | 独立模式 / 融合模式 |
| run mode (No privileges / Follow GUI / Background service) | 运行方式（免授权 / 随界面 / 后台服务） |
| privileged helper | 特权助手 |
| same computer | 同一台电脑 |
| exit node | 出口节点 |
| peer credentials | 对端凭据 |
| on-demand standby | 按需待机 |
| disconnect debounce | 断连防抖 |
| on-demand core cache (`etcores`) | 按需共享内核缓存（`etcores`） |
| non-VPN userspace hub mode (`android_userspace`) | 无系统 VPN 用户态协同模式（`android_userspace`） |
| wake lease (`lease.acquire`) | 唤醒租约（`lease.acquire`） |
| inbound virtual stream forwarding (`listen.accept`) | 入站虚拟流转发（`listen.accept`） |
| portless stream-framed UDP (`UDP ASSOCIATE`) | 无端口流内分帧 UDP（`UDP ASSOCIATE`） |
| proxy TUN exclusion | 代理虚拟网卡剔除 |
| cellular carrier CGNAT exclusion | 蜂窝运营商 CGNAT 网卡剔除 |
| Fusion sentinel address | 融合占位哨兵地址 |
| Fake-IP blocking (`ErrFakeIPBlocked`) | Fake-IP 拦截（`ErrFakeIPBlocked`） |
| dedicated overlay DNS | 组网专用 DNS |
| per-network capabilities | 逐网能力 |
| network-scoped SOCKS5 | 限定网络范围的 SOCKS5 |
| initial visibility | 初始可见性 |
| in-place promotion (legacy 9-digit ID) | 原地自动升级（旧版 9 位兼容 ID） |
| three-tier endpoint selection | 三层地址选路 |
| cross-tier / intra-tier grace window | 跨层 / 同层优先等待窗口 |
| background suspend policy (`BackgroundSuspend`) | 后台空闲挂起策略（`BackgroundSuspend`） |
| passive inbound policy (`BackgroundPassiveInbound`) | 后台被动监听策略（`BackgroundPassiveInbound`） |
| on-demand activity lease (`AcquireActivity`) | 按需活动唤醒租约（`AcquireActivity`） |
| dynamic OS-allocated TCP port (`ListenDynamicTCP`) | 操作系统动态分配 TCP 端口（`ListenDynamicTCP`） |
| mesh hostname encoding (`FormatMeshHostname`) | 网格主机名动态端口编码（`FormatMeshHostname`） |
| unified peer discovery (`peerdisc`) | 统一节点发现与解析（`peerdisc`） |
| LAN mDNS / DNS-SD service discovery (`landisc`) | 局域网 mDNS / DNS-SD 服务发现（`landisc`） |
| Channel 3 LAN discovery (`ChannelLAN`) | 通道 3 局域网发现（`ChannelLAN`） |
| mDNS goodbye packet (`TTL=0`) | mDNS 离线告别报文（`TTL=0`） |
| annotated tag | 附注标签 |
| Function Explanation Layer | 函数说明层 |

## 6. Review checklist

- `go run ./tools/checkdocs` passes (identical file list, heading level sequence, table row counts, and byte-identical fenced code blocks).
- Glossary terms are applied consistently and read naturally in Chinese.
- Internal document and section links point to the corresponding files and headings inside `doc/zh-cn/`.
