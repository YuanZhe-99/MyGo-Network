# MyGo-Network 文档

`MyGo-Network`（`github.com/YuanZhe-99/MyGo-Network`）是面向 **Windows、macOS、Linux 与 Android** 的无界面跨平台基础网络模块，提供确定性 `4x4` `NodeID` 设备寻址、支持按网络唤醒的 `mygo-netbridge/v1` App 组网助手进程间通信、统一三通道节点发现、重复组网仲裁、按需校验缓存官方 EasyTier 内核、代理网卡净化发现及三层覆盖网拨号能力。

`doc/en-us/` 为英文权威源文档，`doc/zh-cn/` 为结构完整对应的简体中文镜像文档。

## 文档导航

| 分类 | 文档 | 面向读者 | 内容概览 |
|---|---|---|---|
| 集成与使用 | [user-guide.md](user-guide.md) | 开发者与接入方 | 模块安装、对等应用与纯客户端应用选型、`4x4` `NodeID` 使用、App 组网助手会话与按网络唤醒、去重仲裁与内核缓存、三层拨号、Android 插件接入与故障排查 |
| 集成与使用 | [app-integration.md](app-integration.md) | 应用开发者 | 端到端接入契约：传输通道协同、Android `MyGoIdentityProvider` 跨 APK 共识、旧版 9 位主机 ID 原地升级、统一网络设置界面，以及生命周期与路径归属 |
| 架构与平台 | [architecture.md](architecture.md) | 开发者 | 模块边界与 MIT/GPL 隔离、代码包职责、寻址与认证密钥分离、三通道传输协同、地址分级选路与跨模块不变量 |
| 架构与平台 | [platform-notes.md](platform-notes.md) | 开发者 | Windows、macOS、Linux 与 Android 的底层实现机制、CI 验证覆盖范围与当前平台限制 |
| 开发、CI 与发布 | [development.md](development.md) | 贡献者与维护者 | 工具链要求、保留缓存迭代测试与完整验证门禁、Android 桥接仪器测试、多仓库联调、CI、运行器路由、Linux 宿主 Darwin 检查及经核验的附注标签源码发布 |
| 开发、CI 与发布 | [translation-guide.md](translation-guide.md) | 贡献者 | `doc/en-us/` 与 `doc/zh-cn/` 的结构镜像规则、行文准则与中英术语对照表 |
| 参考与版本历史 | [functions/INDEX.md](functions/INDEX.md) | 开发者 | 单包单行整理的包职责与主要导出声明索引 |
| 参考与版本历史 | [third-party.md](third-party.md) | 用户与开发者 | 直接 Go 依赖、仅用于测试的 Android 工具链、MIT 与 BSD-3-Clause 署名，以及与外部 GPL-3.0 / LGPL-3.0 组件的进程级隔离 |
| 参考与版本历史 | [version-history.md](version-history.md) | 用户与开发者 | 按标签版本记录的发布说明与经核对的上游版本 |

## 当前锁定的上游版本

| 组件 | 版本 | 权威定义位置 |
|---|---|---|
| Go | 1.27.5 | `go.mod` |
| MyGo-Helper | v0.1.2 | `go.mod` |
| `golang.org/x/sys` | v0.51.0 | `go.mod` |
| EasyTier（桌面端按需下载固定版本） | v2.7.2 | `etcores/etcores.go`（`PinnedTag`） |
| Android Gradle Plugin（桥接仪器测试，仅测试） | 9.5.3 | `androidbridge/instrumentation/build.gradle.kts` |
| AndroidX Test Runner（桥接仪器测试，仅测试） | 1.7.0 | `androidbridge/instrumentation/build.gradle.kts` |
| Gradle / JDK（桥接仪器测试 CI） | 9.9.4 / 21 | `.github/workflows/ci.yml` |
| Android SDK（仪器测试编译与目标版本 / CI 模拟器） | API 36 / API 35 | `androidbridge/instrumentation/build.gradle.kts`、`.github/workflows/ci.yml` |
