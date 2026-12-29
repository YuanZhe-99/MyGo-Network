# 翻译指南

## 1. 适用范围

`doc/en-us/` 为英文权威源文档，`doc/zh-cn/` 为完整对应的简体中文镜像文档。`MyGo-Network` 是无界面基础库，自身不包含界面多语言 ARB 词条目录；各消费端应用在各自仓库中维护用户界面文案。

## 2. 结构对等要求

`doc/` 下的每个语言目录必须包含完全相同的 Markdown 文件集合，且每个文件的标题层级序列、表格总行数完全一致，所有围栏代码块（` ``` `）逐字节完全一致。`go run ./tools/checkdocs` 会在本地验证与 CI 中自动强制检查。

## 3. 保持原文不翻译的内容

Go 包名、类型、函数与常量标识符（`NodeID`、`PublicNetID`、`DelegatedToHub`、`KindLegacyKyokaiID`）、协议字面量（`mygo-netbridge/v1`、`android_userspace`、`userspace_socks5`）、套接字文件名（`bridge.sock`、`ctl.sock`）、Android Intent 动作名（`com.yuanzhe.mygo.action.IDENTITY_PROVIDER`）、文件路径、命令行指令与版本号一律保持原文。

## 4. 行文风格

面向外部开发者使用自然、清晰、严谨的中文技术表达，避免生硬的逐词欧化直译。中文正文使用标准全角标点，在中文与拉丁字母或数字之间按有助于阅读的惯例保留空格。

## 5. 术语表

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

## 6. 审校清单

- `go run ./tools/checkdocs` 通过（两边文件列表、标题层级序列、表格总行数与围栏代码块完全一致）。
- 术语对照表在全文中统一使用，且中文表达通顺自然。
- 内部文档与章节锚点链接均指向 `doc/zh-cn/` 下的对应文件与标题。
