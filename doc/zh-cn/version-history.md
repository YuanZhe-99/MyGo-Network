# 版本历史

## v0.1.0

首个无界面 Go 基础网络模块版本，统一 MyGo 设备节点身份、App 组网助手桥接、重复组网去重仲裁、按需官方 EasyTier 内核缓存、代理网卡净化发现与三层覆盖网智能拨号：
- 跨 Windows（`MachineGuid` + 系统启动卷序列号）、Linux（`machine-id`）、macOS（`IOPlatformUUID` + 数据卷 UUID）与 Android（基于 `androidbridge` `MyGoIdentityProvider` 的跨 APK 最早时间戳胜出共识）的确定性 `4x4` `NodeID`（`nodeid`），以及单输入框连接目标分类器 `ParseTarget`（`KindNodeID`、`KindLegacyKyokaiID`、`KindAddress`）。
- `mygo-netbridge/v1` 客户端与对端凭据鉴权服务端（`bridge`），支持状态查询、节点发现、`Resolve`、合并推送 `Watch`、本机服务注册 `ServiceRegistration`、待机唤醒保活租约、流劫持 SOCKS5（`CONNECT` + 无端口流内分帧 `UDP ASSOCIATE`）及 Android 无系统 VPN 用户态入站流转发。
- 不可逆网络公开标识（`netkey`）、带 3 秒断连防抖的自建与助手去重仲裁器（`arbitrator`），以及按需 SHA-256 校验的官方 EasyTier `v2.7.2` 用户级共享缓存（`etcores`）。
- 代理 TUN、`198.18.0.0/15` Fake-IP、虚拟网桥及 EasyTier MyGo 融合/DNS 哨兵地址剔除与 MagicDNS 直查（`netaddr`）、三层保护窗口并行 RTT 竞速（`endpoints`）及透明 TCP/UDP 智能拨号器（`dialer`）。
- 核验 Go 1.27.5 与 `MyGo-Helper` v0.1.0，依赖图不含任何图形界面或业务应用包。
