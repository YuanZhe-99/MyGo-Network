# MyGo-Network 文档

`MyGo-Network`（`github.com/YuanZhe-99/MyGo-Network`）是面向 **Windows、macOS、Linux 与 Android** 的无界面跨平台基础网络模块，提供确定性 `4x4` `NodeID` 设备寻址、`mygo-netbridge/v1` App 组网助手进程间通信、重复组网去重仲裁、按需校验缓存官方 EasyTier 内核、代理网卡净化发现及三层覆盖网智能拨号原语。

`doc/en-us/` 为英文权威源文档，`doc/zh-cn/` 为结构完整对应的简体中文镜像文档。

## 使用指南与开发参考

| 文档 | 面向读者 | 内容概览 |
|---|---|---|
| [user-guide.md](user-guide.md) | 开发者与接入方 | 模块安装、对等应用与纯客户端应用选型、`4x4` `NodeID` 使用、连接 App 组网助手、按需内核缓存、三层智能拨号、Android 插件接入与故障排查 |
| [app-integration.md](app-integration.md) | 应用开发者 | 完整分层接入规范：三通道传输协同、Android `MyGoIdentityProvider` 跨 APK 共识、旧版 9 位主机 ID 原地自动升级与统一网络设置界面契约 |
| [architecture.md](architecture.md) | 开发者 | 模块边界与 MIT/GPL 隔离、代码包职责划分、寻址与认证密钥双层分离、`mygo-netbridge/v1` 协议、网卡过滤与无端口流式 SOCKS5 UDP 分帧不变量 |
| [platform-notes.md](platform-notes.md) | 开发者 | Windows、macOS、Linux 与 Android 各操作系统的底层实现机制、自动化测试覆盖范围与当前已知限制 |
| [development.md](development.md) | 贡献者 | 工具链要求、完整本地验证门禁、跨平台与 Android 编译检查，以及本地多模块 `go.work` 联调工作流 |
| [third-party.md](third-party.md) | 用户与开发者 | 直接 Go 依赖项、MIT 与 BSD-3-Clause 版权归属，以及与外部 GPL-3.0 / LGPL-3.0 程序的跨进程许可边界 |
| [translation-guide.md](translation-guide.md) | 贡献者 | `doc/en-us/` 与 `doc/zh-cn/` 的结构对等规范、行文准则与中英术语对照表 |
| [version-history.md](version-history.md) | 用户与开发者 | 历次标签发布说明及锁定的上游版本记录 |
| [functions/INDEX.md](functions/INDEX.md) | 开发者 | 按包组织的职责速查表与核心入口类型、函数索引 |

## 当前锁定的上游版本

| 组件 | 版本 | 权威定义位置 |
|---|---|---|
| Go | 1.27.5 | `go.mod` |
| MyGo-Helper | v0.1.2 | `go.mod` |
| `golang.org/x/sys` | v0.51.0 | `go.mod` |
| EasyTier（桌面端按需下载固定版本） | v2.7.2 | `etcores/etcores.go`（`PinnedTag`） |
