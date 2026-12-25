# MyGo-Network

Unified headless node identity, App Network Assistant IPC (`mygo-netbridge/v1`), duplicate-network arbitration, proxy-clean endpoint discovery, and overlay-aware dialing for MyGo applications. 面向 MyGo 应用的无界面统一节点身份、App 组网助手桥接协议（`mygo-netbridge/v1`）、重复组网仲裁、代理网卡剔除与智能拨号基础库。

```sh
go get github.com/YuanZhe-99/MyGo-Network@v0.1.0
```

Read [Architecture](doc/en-us/architecture.md) for module boundaries and invariants, and [App Integration Guide](doc/en-us/app-integration.md) to integrate a MyGo application. 请先阅读[架构说明](doc/zh-cn/architecture.md)了解模块边界与安全不变量，并按[其他 MyGo App 接入指南](doc/zh-cn/app-integration.md)接入业务应用。

## Module Boundaries / 模块边界

- **`MyGo-Helper`** (`MIT`): Headless filesystem safety (`os.Root`), local socket peer-credential verification (`localipc`), and signed service update primitives (`bundlesig`). 无界面文件安全操作、本机套接字凭据鉴权与签名更新原语。
- **`MyGo-Network`** (`MIT`, this repository): Deterministic `4x4` `NodeID` addressing + Android cross-APK identity consensus (`nodeid`, `androidbridge`), non-reversible network identity (`netkey`), `mygo-netbridge/v1` client/server IPC (`bridge`), standalone-vs-assistant deduplication (`arbitrator`), on-demand SHA-256-verified EasyTier core caching (`etcores`), proxy-TUN/Fake-IP/Fusion-sentinel filtering + MagicDNS lookup (`netaddr`), and 3-tier RTT racing + transparent SOCKS5 TCP/UDP dialing (`endpoints`, `dialer`). 统一 `4x4` 节点 ID 与 Android 跨 APK 身份共识、`mygo-netbridge/v1` 组网助手协议、防重复建网仲裁、按需校验下载 EasyTier 内核、代理 TUN / Fake-IP / 融合哨兵剔除与三层竞速拨号。
- **`Easytier-MyGo`** (`GPL-3.0`, optional external hub): Multi-engine EasyTier & Tailscale client and optional **App Network Assistant** (**App 组网助手**) communicating with `MyGo-Network` apps strictly over `mygo-netbridge/v1` IPC (Unix socket on desktop, Binder `Os.socketpair` on Android) without linking GPL code into MIT/proprietary consumers. 多引擎组网客户端与可选 **App 组网助手**，仅通过 `mygo-netbridge/v1` 进程间通信向兄弟应用共享组网与双数据面代理。

`github.com/YuanZhe-99/MyGo-Network` · [MIT](LICENSE) · [English](doc/en-us/README.md) · [简体中文](doc/zh-cn/README.md) · [Integration / 接入指南](doc/en-us/app-integration.md) · [Package Index](doc/en-us/functions/INDEX.md) · [Notices](THIRD_PARTY_NOTICES.md)
